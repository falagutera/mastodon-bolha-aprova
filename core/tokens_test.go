package core

import (
	"context"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	gapi "gitlab.gutocarvalho.net/open/base/goweb/api"
)

// A token reads; it acts (votes, decides, comments) only when requests:act was ticked on
// /api-docs. Every token used to act, whatever the docs said (Strix vuln-0003).
func TestAPITokenScopes(t *testing.T) {
	w := newWorld(t)
	id := uniq()
	w.bolha.add(id, "lia", "lia@example.org", "photographer")
	b := w.login("p1")
	read, act := b.readToken(), b.apiToken()
	if st, _ := api(t, w, read, http.MethodGet, "/api/v1/queue", nil); st != http.StatusOK {
		t.Fatalf("read token reads: %d", st)
	}
	if st, out := api(t, w, read, http.MethodPost, "/api/v1/requests/bolha-us/"+id+"/comment", map[string]string{"body": "from a read token"}); st != http.StatusForbidden || out["error"] != "forbidden" {
		t.Errorf("read token comments: %d %v", st, out)
	}
	if st, _ := api(t, w, read, http.MethodPost, "/api/v1/requests/bolha-us/"+id+"/review", map[string]string{"verdict": "reject", "body": "spam"}); st != http.StatusForbidden {
		t.Errorf("read token votes: %d", st)
	}
	if st, out := api(t, w, act, http.MethodPost, "/api/v1/requests/bolha-us/"+id+"/comment", map[string]string{"body": "from an act token"}); st != http.StatusOK || out["result"] != "commented" {
		t.Fatalf("act token comments: %d %v", st, out)
	}
	var cid string
	w.srv.db.pool.QueryRow(context.Background(), `SELECT id::text FROM comments WHERE request_id = $1 ORDER BY id DESC LIMIT 1`, id).Scan(&cid)
	if st, _ := api(t, w, read, http.MethodPatch, "/api/v1/requests/bolha-us/"+id+"/comments/"+cid, map[string]string{"body": "edited"}); st != http.StatusForbidden {
		t.Errorf("read token edits: %d", st)
	}
	if st, _ := api(t, w, act, http.MethodPatch, "/api/v1/requests/bolha-us/"+id+"/comments/"+cid, map[string]string{"body": "edited"}); st != http.StatusOK {
		t.Errorf("act token edits: %d", st)
	}
	// Only the box the page offers.
	_, _, page := b.do(http.MethodPost, "/api-docs", url.Values{"csrf": {b.csrf}, "action": {"create"}, "name": {"x"}, "days": {"1"}, "scope": {"admin"}})
	if apiTokenRe.MatchString(page) || !strings.Contains(page, "Tick only the box listed.") {
		t.Error("an unknown scope made a token")
	}
	// The list shows what each token can do.
	_, _, page = b.do(http.MethodGet, "/api-docs", nil)
	if !strings.Contains(page, `name="scope" value="requests:act"`) {
		t.Error("no requests:act box on the form")
	}
	if !strings.Contains(page, shortID(act)+"… · requests:act</span>") || !strings.Contains(page, shortID(read)+"…</span>") {
		t.Error("the list does not show each token's scopes")
	}
}

func shortID(token string) string { return hashID(token)[:16] }

// Every API route other than GET needs requests:act, and the contract says so: a route added
// later can't forget it.
func TestEveryWriteRouteNeedsTheActScope(t *testing.T) {
	w := newWorld(t)
	id := uniq()
	w.bolha.add(id, "ivo", "ivo@example.org", "hi")
	read := w.login("p1").readToken()
	fill := strings.NewReplacer("{service}", "bolha-us", "{id}", id, "{action}", "comment", "{comment}", "1")
	writes := 0
	for _, rt := range w.srv.apiRouter.Routes() {
		if rt.Method == http.MethodGet {
			continue
		}
		writes++
		path := fill.Replace(rt.Path)
		if !strings.HasPrefix(path, "/api/") {
			path = "/api/v1" + path
		}
		if st, out := api(t, w, read, rt.Method, path, map[string]string{"body": "x"}); st != http.StatusForbidden || out["error"] != "forbidden" {
			t.Errorf("%s %s with a read token: %d %v", rt.Method, path, st, out)
		}
	}
	if writes < 2 {
		t.Fatalf("found %d write routes", writes)
	}
	docs, err := gapi.ReadDocs(openapiDoc)
	if err != nil {
		t.Fatal(err)
	}
	for _, op := range docs.Operations {
		if op.Method != http.MethodGet && op.Scope != scopeAct {
			t.Errorf("openapi.yaml: %s %s needs %q, not requests:act", op.Method, op.Path, op.Scope)
		}
		if op.Method == http.MethodGet && !op.Public && op.Scope != scopeRead {
			t.Errorf("openapi.yaml: %s %s needs %q, not read", op.Method, op.Path, op.Scope)
		}
	}
}

// schemaUpdates runs the UPDATE statements of schema.sql on sessions, as the app's role can:
// the migration of 0.25.0, which installs apply again on every upgrade.
func schemaUpdates(t *testing.T, w *world) {
	t.Helper()
	raw, err := os.ReadFile("../schema.sql")
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, stmt := range strings.Split(string(raw), ";") {
		var code []string
		for _, line := range strings.Split(stmt, "\n") {
			if !strings.HasPrefix(strings.TrimSpace(line), "--") {
				code = append(code, line)
			}
		}
		sql := strings.TrimSpace(strings.Join(code, "\n"))
		if strings.HasPrefix(sql, "UPDATE sessions") {
			if _, err := w.srv.db.pool.Exec(context.Background(), sql); err != nil {
				t.Fatalf("%s: %v", sql, err)
			}
			n++
		}
	}
	if n == 0 {
		t.Fatal("no UPDATE sessions in schema.sql")
	}
}

// Tokens made on the old /api-token page were stored as browser sessions ('web'): /api-docs
// didn't list them and they couldn't be revoked. schema.sql turns them into api tokens that
// read and act, as they did; browser sessions stay as they are, and read tokens stay read.
func TestOldTokensBecomeListedAndRevocable(t *testing.T) {
	w := newWorld(t)
	b := w.login("p1")
	fresh := b.readToken()
	var accountID, tokenHash string
	ctx := context.Background()
	w.srv.db.pool.QueryRow(ctx, `SELECT account_id, token_hash FROM sessions WHERE id_hash = $1`, hashID(fresh)).Scan(&accountID, &tokenHash)
	// A token as the 0.18.0 to 0.23.x page stored it: keyed by the prefixed value, kind 'web', no name.
	old := apiTokenPrefix + randomToken()
	if err := w.srv.db.createSession(ctx, w.srv.tokenBox, session{IDHash: hashID(old), Who: ident{ID: accountID}, Acct: "p1", Role: "Protetores",
		RoleChecked: time.Now(), Token: "token-p1", TokenHash: tokenHash, CSRF: randomToken(), Expires: time.Now().Add(20 * 24 * time.Hour)}); err != nil {
		t.Fatal(err)
	}
	// Before the migration a bearer token finds only api rows.
	if st, _ := api(t, w, old, http.MethodGet, "/api/v1/me", nil); st != http.StatusUnauthorized {
		t.Errorf("a web row authenticated the API: %d", st)
	}
	schemaUpdates(t, w)
	schemaUpdates(t, w) // applied again on a later upgrade: nothing more changes
	if st, _ := api(t, w, old, http.MethodGet, "/api/v1/me", nil); st != http.StatusOK {
		t.Errorf("the old token after the migration: %d", st)
	}
	id := uniq()
	w.bolha.add(id, "eva", "eva@example.org", "hi")
	if st, _ := api(t, w, old, http.MethodPost, "/api/v1/requests/bolha-us/"+id+"/comment", map[string]string{"body": "still acts"}); st != http.StatusOK {
		t.Errorf("the old token lost act: %d", st)
	}
	if st, _ := api(t, w, fresh, http.MethodPost, "/api/v1/requests/bolha-us/"+id+"/comment", map[string]string{"body": "x"}); st != http.StatusForbidden {
		t.Errorf("re-applying schema.sql gave a read token act: %d", st)
	}
	if status, _, _ := b.do(http.MethodGet, "/queue", nil); status != http.StatusOK {
		t.Error("the migration touched the browser session")
	}
	_, _, page := b.do(http.MethodGet, "/api-docs", nil)
	if !strings.Contains(page, "old token") || !strings.Contains(page, `value="`+shortID(old)+`"`) {
		t.Fatal("the old token is not listed")
	}
	b.do(http.MethodPost, "/api-docs", url.Values{"csrf": {b.csrf}, "action": {"revoke"}, "id": {shortID(old)}})
	if st, _ := api(t, w, old, http.MethodGet, "/api/v1/me", nil); st != http.StatusUnauthorized {
		t.Errorf("the old token works after revoke: %d", st)
	}
}

// A browser cookie only finds browser sessions: an api row whose hash matches the cookie is
// not a session.
func TestCookieFindsOnlyBrowserSessions(t *testing.T) {
	w := newWorld(t)
	b := w.login("p1")
	ctx := context.Background()
	var accountID, tokenHash string
	w.srv.db.pool.QueryRow(ctx, `SELECT account_id, token_hash FROM sessions LIMIT 1`).Scan(&accountID, &tokenHash)
	raw := randomToken()
	if err := w.srv.db.createSession(ctx, w.srv.tokenBox, session{IDHash: hashID(raw), Who: ident{ID: accountID}, Acct: "p1", Role: "Protetores",
		RoleChecked: time.Now(), Token: "token-p1", TokenHash: tokenHash, CSRF: randomToken(), Expires: time.Now().Add(time.Hour), Kind: kindAPI}); err != nil {
		t.Fatal(err)
	}
	c := &browser{t: t, w: w, cookie: sessionCookie + "=" + raw}
	if status, _, _ := c.do(http.MethodGet, "/queue", nil); status != http.StatusFound {
		t.Errorf("an api row opened a browser session: %d", status)
	}
	if status, _, _ := b.do(http.MethodGet, "/queue", nil); status != http.StatusOK {
		t.Errorf("browser session: %d", status)
	}
}
