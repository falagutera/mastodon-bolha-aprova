package core

import (
	"context"
	"net/http"
	"testing"
)

// Mastodon, GitLab and Lemmy read "0123" as account 123, while aprova keys a request's state
// (round, escalation, votes) by the id in the URL. An alias used to be a fresh request: a
// Protetor could approve an escalated sign-up through "0<id>". The modules refuse such ids.
func TestAliasIDCannotDecideAnEscalatedRequest(t *testing.T) {
	w := newWorld(t)
	id := uniq()
	w.bolha.add(id, "lia", "lia@example.org", "photographer")
	w.bolha.mu.Lock()
	w.bolha.accounts["0"+id] = w.bolha.accounts[id] // Rails: Account.find("0123") == Account.find("123")
	w.bolha.mu.Unlock()
	p1, p2 := w.login("p1").apiToken(), w.login("p2").apiToken()
	if st, out := api(t, w, p1, http.MethodPost, "/api/v1/requests/bolha-us/"+id+"/escalate", map[string]string{"body": "needs the senior team"}); st != http.StatusOK || out["result"] != "escalated" {
		t.Fatalf("escalate: %d %v", st, out)
	}
	if st, _ := api(t, w, p2, http.MethodPost, "/api/v1/requests/bolha-us/"+id+"/approve", map[string]string{"body": "x"}); st != http.StatusForbidden {
		t.Fatalf("a Protetor decided an escalated request: %d", st)
	}
	st, out := api(t, w, p2, http.MethodPost, "/api/v1/requests/bolha-us/0"+id+"/approve", map[string]string{"body": "x"})
	if st != http.StatusOK || out["result"] != "gone" {
		t.Errorf("approve through the alias: %d %v", st, out)
	}
	if by, _ := w.bolha.state(id); by != "" {
		t.Errorf("approved through the alias by %q", by)
	}
	if st, _ := api(t, w, p2, http.MethodGet, "/api/v1/requests/bolha-us/0"+id, nil); st != http.StatusNotFound {
		t.Errorf("the alias reads as a request: %d", st)
	}
	var n int
	w.srv.db.pool.QueryRow(context.Background(), `SELECT count(*) FROM requests WHERE request_id = $1`, "0"+id).Scan(&n)
	if n != 0 {
		t.Error("the alias got a state row of its own")
	}
}

// Whatever a module lets through, the core refuses an account whose id is not the one in the
// URL: the app answered for another request.
func TestCoreRefusesAnAccountUnderAnotherID(t *testing.T) {
	w := newWorld(t)
	id, alias := uniq(), uniq()
	w.bolha.add(id, "rui", "rui@example.org", "writer")
	w.bolha.mu.Lock()
	w.bolha.accounts[alias] = w.bolha.accounts[id] // a canonical-looking id the app resolves to another account
	w.bolha.mu.Unlock()
	sabia := w.login("sabia").apiToken()
	if st, _ := api(t, w, sabia, http.MethodGet, "/api/v1/requests/bolha-us/"+alias, nil); st != http.StatusNotFound {
		t.Errorf("read under another id: %d", st)
	}
	if st, out := api(t, w, sabia, http.MethodPost, "/api/v1/requests/bolha-us/"+alias+"/approve", map[string]string{}); st != http.StatusOK || out["result"] != "gone" {
		t.Errorf("approve under another id: %d %v", st, out)
	}
	if by, _ := w.bolha.state(id); by != "" {
		t.Errorf("approved under another id by %q", by)
	}
	b := w.login("sabia")
	b.post("/bulk-reject", map[string][]string{"service": {"bolha-us"}, "id": {alias}, "body": {"spam"}})
	if _, by := w.bolha.state(id); by != "" {
		t.Errorf("bulk-rejected under another id by %q", by)
	}
}
