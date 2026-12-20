package core

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func TestCleanText(t *testing.T) {
	for in, want := range map[string]string{
		"  plain  ":           "plain",
		"two\r\nlines\r\n":    "two\nlines",
		"old\rmac":            "old\nmac",
		"tab\there":           "tab\there",
		"emoji 🙂 and acentos": "emoji 🙂 and acentos",
	} {
		if got, bad := cleanText(in); bad != "" || got != want {
			t.Errorf("%q: %q %q", in, got, bad)
		}
	}
	for _, in := range []string{"nul\x00byte", "bell\x07", "esc\x1b[31m", "del\x7f", "\xff\xfe"} {
		if _, bad := cleanText(in); bad != "bad_text" {
			t.Errorf("%q: %q", in, bad)
		}
	}
	if _, bad := cleanText(strings.Repeat("a", maxText+1)); bad != "too_long" {
		t.Errorf("long: %q", bad)
	}
}

// Comments, reasons and answers refuse NUL and other control characters, on the pages and
// in the API; a textarea's CRLF newlines are fine.
func TestControlCharactersAreRefused(t *testing.T) {
	w := newWorld(t)
	id := uniq()
	w.bolha.add(id, "nia", "nia@example.org", "hi")
	b := w.login("p1")
	if _, loc := b.post("/r/bolha-us/"+id+"/comment", url.Values{"body": {"a\x00b"}}); !strings.Contains(loc, "error=bad_text") {
		t.Errorf("NUL in a comment: %s", loc)
	}
	if _, loc := b.post("/r/bolha-us/"+id+"/comment", url.Values{"body": {"first line\r\nsecond\tline"}}); !strings.Contains(loc, "done=commented") {
		t.Errorf("CRLF comment: %s", loc)
	}
	var body string
	w.srv.db.pool.QueryRow(context.Background(), `SELECT body FROM comments WHERE request_id = $1 ORDER BY id DESC LIMIT 1`, id).Scan(&body)
	if body != "first line\nsecond\tline" {
		t.Errorf("stored %q", body)
	}
	tok := b.apiToken()
	for _, text := range []string{"x\x00y", "bell\x07"} {
		if st, out := api(t, w, tok, http.MethodPost, "/api/v1/requests/bolha-us/"+id+"/comment", map[string]string{"body": text}); st != http.StatusBadRequest || out["error"] != "bad_text" {
			t.Errorf("%q through the API: %d %v", text, st, out)
		}
	}
	var n int
	w.srv.db.pool.QueryRow(context.Background(), `SELECT count(*) FROM comments WHERE request_id = $1`, id).Scan(&n)
	if n != 1 {
		t.Errorf("%d comments stored", n)
	}
}

// The question reaches the applicant only once its asked row, the comment and the waiting
// state are committed: an answer arriving at once finds its request.
func TestQuestionMailGoesAfterTheCommit(t *testing.T) {
	w := newWorld(t)
	id := uniq()
	w.bolha.add(id, "ari", "ari@example.org", "hi")
	var asked, waiting, comments int
	w.mail.onSend = func(m Message) {
		ctx := context.Background()
		w.srv.db.pool.QueryRow(ctx, `SELECT count(*) FROM asked WHERE message_id = $1`, m.MessageID).Scan(&asked)
		w.srv.db.pool.QueryRow(ctx, `SELECT count(*) FROM requests WHERE request_id = $1 AND awaiting_since IS NOT NULL`, id).Scan(&waiting)
		w.srv.db.pool.QueryRow(ctx, `SELECT count(*) FROM comments WHERE request_id = $1 AND kind = $2`, id, kindInfoQuestion).Scan(&comments)
	}
	if loc := w.login("p1").review("bolha-us", id, "info", "Which collective?"); !strings.Contains(loc, "done=asked") {
		t.Fatalf("info: %s", loc)
	}
	if len(w.mail.sent) != 1 {
		t.Fatalf("%d mails", len(w.mail.sent))
	}
	if asked != 1 || waiting != 1 || comments != 1 {
		t.Errorf("at send time: asked %d, waiting %d, question %d (all must be committed)", asked, waiting, comments)
	}
}

// The audit log says which actions came through an API token, and which one.
func TestAuditMarksAPIActions(t *testing.T) {
	w := newWorld(t)
	viaAPI, viaPage := uniq(), uniq()
	w.bolha.add(viaAPI, "api1", "api1@example.org", "hi")
	w.bolha.add(viaPage, "web1", "web1@example.org", "hi")
	b := w.login("p1")
	tok := b.apiToken()
	if st, _ := api(t, w, tok, http.MethodPost, "/api/v1/requests/bolha-us/"+viaAPI+"/escalate", map[string]string{"body": "seniors"}); st != http.StatusOK {
		t.Fatalf("escalate by API: %d", st)
	}
	b.post("/r/bolha-us/"+viaPage+"/escalate", url.Values{"body": {"seniors"}})
	via := func(id string) string {
		var v string
		w.srv.db.pool.QueryRow(context.Background(), `SELECT via FROM audit_log WHERE request_id = $1 AND action = 'escalate'`, id).Scan(&v)
		return v
	}
	if got := via(viaAPI); got != "api:"+shortID(tok) {
		t.Errorf("API action via %q", got)
	}
	if got := via(viaPage); got != "" {
		t.Errorf("panel action via %q", got)
	}
	_, out := api(t, w, tok, http.MethodGet, "/api/v1/audit", nil)
	if !strings.Contains(fmtAny(out), `"via":"api:`+shortID(tok)+`"`) {
		t.Error("the API's audit has no via")
	}
	if _, _, page := w.login("sabia").do(http.MethodGet, "/audit", nil); !strings.Contains(page, "api:"+shortID(tok)) {
		t.Error("the log page doesn't show the token")
	}
}
