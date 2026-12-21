package core

import (
	"context"
	"encoding/json"
	"fmt"
	gapi "gitlab.gutocarvalho.net/open/base/goweb/api"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestOnlyModerationRolesGetIn(t *testing.T) {
	w := newWorld(t)
	fig := w.login("fig")
	if fig.csrf != "" {
		t.Fatal("Figurinhas got in")
	}
	if !contains(w.bolha.revoked, "token-fig") {
		t.Error("refused token not revoked")
	}
	p1 := w.login("p1")
	w.gitlab.add("77", "gl-user", "gl@example.org")
	_, _, page := p1.do(http.MethodGet, "/queue", nil)
	if !strings.Contains(page, "bolha.us") || strings.Contains(page, "gl-user") {
		t.Error("Protetores must see bolha and not gcn")
	}
	if status, _, _ := p1.do(http.MethodGet, "/r/gitlab-gcn/77", nil); status != http.StatusNotFound {
		t.Errorf("gcn request for a Protetor: %d", status)
	}
	sabia := w.login("sabia")
	if _, _, page := sabia.do(http.MethodGet, "/queue", nil); !strings.Contains(page, "gl-user") {
		t.Error("Sábios must see gcn")
	}
}

func TestQuorumApprovesWithTheLastReviewersToken(t *testing.T) {
	w := newWorld(t)
	id := uniq()
	w.bolha.add(id, "ana", "ana@example.org", "I write about coops")
	p1, p2 := w.login("p1"), w.login("p2")
	p1.review("bolha-us", id, "approve", "looks fine")
	if by, _ := w.bolha.state(id); by != "" {
		t.Fatal("approved with one review")
	}
	if _, _, page := p2.do(http.MethodGet, "/r/bolha-us/"+id, nil); !strings.Contains(page, "Review and approve") {
		t.Error("the second reviewer isn't told their review approves")
	}
	if loc := p2.review("bolha-us", id, "approve", ""); !strings.Contains(loc, "done=approved") {
		t.Fatalf("second review: %s", loc)
	}
	if by, _ := w.bolha.state(id); by != "token-p2" {
		t.Errorf("approved with %q, want the last reviewer's own token", by)
	}
	var detail string
	w.srv.db.pool.QueryRow(context.Background(), `SELECT detail FROM audit_log WHERE request_id = $1 AND action = 'approve_quorum'`, id).Scan(&detail)
	if detail != "quorum: @p1 + @p2" {
		t.Errorf("audit: %q", detail)
	}
	// approve: true on the profile: the person gets aprova's approval e-mail.
	var got []Message
	for _, m := range w.mail.sent {
		if m.To == "ana@example.org" {
			got = append(got, m)
		}
	}
	if len(got) != 1 || !strings.Contains(got[0].Subject, "was approved") || !strings.Contains(got[0].Body, "https://bolha.example") {
		t.Errorf("approval e-mail: %+v", got)
	}
	var result string
	w.srv.db.pool.QueryRow(context.Background(), `SELECT result FROM audit_log WHERE request_id = $1 AND action = 'approve_mail'`, id).Scan(&result)
	if result != "ok" {
		t.Errorf("approve_mail audit: %q", result)
	}
}

func TestOneVotePerPerson(t *testing.T) {
	w := newWorld(t)
	id := uniq()
	w.bolha.add(id, "ana", "ana@example.org", "hello friends")
	p1 := w.login("p1")
	p1.review("bolha-us", id, "approve", "")
	p1.review("bolha-us", id, "approve", "")
	if by, _ := w.bolha.state(id); by != "" {
		t.Error("one person's two votes made a quorum")
	}
}

func TestRejectBlocksAndConflictEscalates(t *testing.T) {
	w := newWorld(t)
	id := uniq()
	w.bolha.add(id, "bob", "bob@example.org", "I like birds")
	p1, p2, sabia := w.login("p1"), w.login("p2"), w.login("sabia")
	p1.review("bolha-us", id, "approve", "")
	if loc := p2.review("bolha-us", id, "reject", ""); !strings.Contains(loc, "reason_required") {
		t.Errorf("reject without reason: %s", loc)
	}
	p2.review("bolha-us", id, "reject", "same text as a known spammer")
	if !w.escalated("bolha-us", id) {
		t.Fatal("conflict didn't escalate")
	}
	if len(w.hook.msgs) != 1 || !strings.Contains(w.hook.msgs[0], "bolha.us") || strings.Contains(w.hook.msgs[0], "bob@example.org") {
		t.Errorf("mattermost: %v", w.hook.msgs)
	}
	// Escalated: a Protetor can no longer decide.
	if status, _ := p1.post("/r/bolha-us/"+id+"/approve", url.Values{"body": {"trust me"}}); status != http.StatusForbidden {
		t.Errorf("Protetor deciding an escalated request: %d", status)
	}
	if loc := sabia.review("bolha-us", id, "approve", ""); strings.Contains(loc, "approved") {
		t.Error("blocked by a reject, but approved")
	}
	if _, loc := sabia.post("/r/bolha-us/"+id+"/approve", url.Values{}); !strings.Contains(loc, "note_required") {
		t.Errorf("approving past a reject without a note: %s", loc)
	}
	sabia.post("/r/bolha-us/"+id+"/approve", url.Values{"body": {"talked to them, legit"}})
	if by, _ := w.bolha.state(id); by != "token-sabia" {
		t.Errorf("approved by %q", by)
	}
}

func TestRejectSendsTheStandardMessageOnly(t *testing.T) {
	w := newWorld(t)
	id := uniq()
	w.bolha.add(id, "cris", "cris@example.org", "hi")
	p1 := w.login("p1")
	if _, loc := p1.post("/r/bolha-us/"+id+"/reject", url.Values{}); !strings.Contains(loc, "reason_required") {
		t.Errorf("no reason: %s", loc)
	}
	p1.post("/r/bolha-us/"+id+"/reject", url.Values{"body": {"spam ring 42"}})
	if _, by := w.bolha.state(id); by != "token-p1" {
		t.Fatalf("not rejected: %q", by)
	}
	if len(w.mail.sent) != 1 {
		t.Fatalf("%d mails", len(w.mail.sent))
	}
	m := w.mail.sent[0]
	if m.To != "cris@example.org" || m.ReplyTo != "cadastro@bolha.example" || strings.Contains(m.Body, "spam ring") ||
		!strings.Contains(m.Body, "can't accept your request") || !strings.Contains(m.Subject, "bolha.us") {
		t.Errorf("mail: %+v", m)
	}
	var reason string
	w.srv.db.pool.QueryRow(context.Background(), `SELECT body FROM comments WHERE request_id = $1 AND kind = 'reject_reason'`, id).Scan(&reason)
	if reason != "spam ring 42" {
		t.Errorf("internal reason: %q", reason)
	}
}

// The reject quorum is the approval quorum (2 on the bolha profile): the vote
// that completes it rejects with that moderator's own token, and the audit names
// who. No approval is cast, so there is no conflict and nothing escalates.
func TestRejectQuorumRejectsWithTheLastReviewersToken(t *testing.T) {
	w := newWorld(t)
	id := uniq()
	w.bolha.add(id, "dora", "dora@example.org", "same bio as a known spam ring")
	p1, p2 := w.login("p1"), w.login("p2")
	p1.review("bolha-us", id, "reject", "looks like a spam ring")
	if _, by := w.bolha.state(id); by != "" {
		t.Fatal("rejected after a single rejection")
	}
	if _, _, page := p2.do(http.MethodGet, "/r/bolha-us/"+id, nil); !strings.Contains(page, "Review and reject") {
		t.Error("the second reviewer isn't told their review rejects")
	}
	if loc := p2.review("bolha-us", id, "reject", "same bio as a known bot"); !strings.Contains(loc, "done=rejected") {
		t.Fatalf("second reject: %s", loc)
	}
	if _, by := w.bolha.state(id); by != "token-p2" {
		t.Errorf("rejected with %q, want the last reviewer's own token", by)
	}
	if w.escalated("bolha-us", id) {
		t.Error("a reject quorum should not escalate")
	}
	var detail string
	w.srv.db.pool.QueryRow(context.Background(), `SELECT detail FROM audit_log WHERE request_id = $1 AND action = 'reject_quorum'`, id).Scan(&detail)
	if detail != "reject quorum: @p1 + @p2" {
		t.Errorf("audit: %q", detail)
	}
}

// A reject quorum needs no contending approval: an approval in the mix is a
// conflict, and a conflict is decided by the on_conflict rule, never by an
// automatic rejection. Mirrors how one reject blocks an automatic approval.
func TestRejectQuorumYieldsToAConflict(t *testing.T) {
	p := &Profile{Approve: []string{"mod"}, Review: ReviewConfig{Quorum: 3}}
	r := func(id, v string) review { return review{Reviewer: ident{ID: id}, ReviewerRole: "mod", Verdict: v} }
	clean := []review{r("a", "reject"), r("b", "reject"), r("c", "reject")}
	if !p.count(false, clean, nil).ReadyReject() {
		t.Error("three clean rejections are not a reject quorum")
	}
	conflicted := []review{r("a", "reject"), r("b", "reject"), r("c", "reject"), r("d", "approve")}
	if p.count(false, conflicted, nil).ReadyReject() {
		t.Error("rejected automatically despite a contending approval")
	}
}

// Below the quorum a rejection decides nothing; it still blocks an automatic
// approval.
func TestOneRejectionIsNotAQuorum(t *testing.T) {
	w := newWorld(t)
	id := uniq()
	w.bolha.add(id, "eli", "eli@example.org", "hello")
	p1, p2 := w.login("p1"), w.login("p2")
	p1.review("bolha-us", id, "reject", "spam ring")
	if _, by := w.bolha.state(id); by != "" {
		t.Error("one rejection rejected on its own")
	}
	p2.review("bolha-us", id, "approve", "looks fine")
	if _, by := w.bolha.state(id); by != "" {
		t.Error("approved despite a reject in the round")
	}
}

// Both directions use the same quorum, so a profile's number is a majority
// for either side: with 2, two matching votes decide and a third can't change it.
func TestQuorumIsTheSameForBothDirections(t *testing.T) {
	r := func(id, v string) review { return review{Reviewer: ident{ID: id}, ReviewerRole: "mod", Verdict: v} }
	for _, q := range []int{1, 2, 3} {
		p := &Profile{Approve: []string{"mod"}, Review: ReviewConfig{Quorum: q}}
		var yes, no []review
		for i := range q {
			yes = append(yes, r(fmt.Sprint("a", i), "approve"))
			no = append(no, r(fmt.Sprint("r", i), "reject"))
		}
		if !p.count(false, yes, nil).Ready() || !p.count(false, no, nil).ReadyReject() {
			t.Errorf("quorum %d: %d matching votes don't decide", q, q)
		}
		if q > 1 && (p.count(false, yes[:q-1], nil).Ready() || p.count(false, no[:q-1], nil).ReadyReject()) {
			t.Errorf("quorum %d: decided with %d votes", q, q-1)
		}
	}
}

func TestFailedChecksKeepTheQuorumFromApproving(t *testing.T) {
	w := newWorld(t)
	a, b := uniq(), uniq()
	w.bolha.add(a, "dee", "dee@example.org", "visit https://casino.example")
	w.bolha.add(b, "eve", "eve@hidden-disposable.example", "hello there")
	p1, p2 := w.login("p1"), w.login("p2")
	for _, id := range []string{a, b} {
		p1.review("bolha-us", id, "approve", "")
		p2.review("bolha-us", id, "approve", "")
		if by, _ := w.bolha.state(id); by != "" {
			t.Errorf("%s approved despite a failed check", id)
		}
	}
	_, _, page := p1.do(http.MethodGet, "/r/bolha-us/"+b, nil)
	if !strings.Contains(page, "Disposable e-mail") {
		t.Error("MX on a disposable host not flagged")
	}
}

func TestAskingTheApplicantStartsANewRound(t *testing.T) {
	w := newWorld(t)
	id := uniq()
	w.bolha.add(id, "fay", "fay@example.org", "art")
	p1, p2 := w.login("p1"), w.login("p2")
	p1.review("bolha-us", id, "approve", "")
	if loc := p2.review("bolha-us", id, "info", ""); !strings.Contains(loc, "question_required") {
		t.Errorf("info without question: %s", loc)
	}
	p2.review("bolha-us", id, "info", "Which collective are you part of?")
	if len(w.mail.sent) != 1 || !strings.Contains(w.mail.sent[0].Body, "Which collective") || w.mail.sent[0].To != "fay@example.org" {
		t.Fatalf("info mail: %+v", w.mail.sent)
	}
	st, _ := w.srv.db.state(context.Background(), "bolha-us", id)
	if st.AwaitingSince == nil {
		t.Fatal("not waiting")
	}
	p2.post("/r/bolha-us/"+id+"/answer", url.Values{"body": {"The bike coop downtown."}})
	st, _ = w.srv.db.state(context.Background(), "bolha-us", id)
	if st.AwaitingSince != nil || st.Round != 2 {
		t.Fatalf("after answer: %+v", st)
	}
	// p1's earlier approval is from round 1 and no longer counts.
	p2.review("bolha-us", id, "approve", "")
	if by, _ := w.bolha.state(id); by != "" {
		t.Error("an old-round vote counted")
	}
	p1.review("bolha-us", id, "approve", "")
	if by, _ := w.bolha.state(id); by != "token-p1" {
		t.Errorf("round 2 quorum: %q", by)
	}
}

// The question goes out after the commit; when the e-mail fails, aprova doesn't wait for an
// answer (the unanswered deadline would reject someone who was never asked) and forgets it.
func TestMailFailureChangesNothing(t *testing.T) {
	w := newWorld(t)
	id := uniq()
	w.bolha.add(id, "gil", "gil@example.org", "music")
	w.mail.fail = true
	p1 := w.login("p1")
	if loc := p1.review("bolha-us", id, "info", "Tell us more?"); !strings.Contains(loc, "done=ask_failed") {
		t.Errorf("info with mail down: %s", loc)
	}
	st, _ := w.srv.db.state(context.Background(), "bolha-us", id)
	if st.AwaitingSince != nil {
		t.Error("marked waiting though the mail failed")
	}
	var asked, logged int
	w.srv.db.pool.QueryRow(context.Background(), `SELECT count(*) FROM asked WHERE request_id = $1`, id).Scan(&asked)
	w.srv.db.pool.QueryRow(context.Background(), `SELECT count(*) FROM audit_log WHERE request_id = $1 AND action = 'info_mail' AND result = 'failed'`, id).Scan(&logged)
	if asked != 0 || logged != 1 {
		t.Errorf("asked rows %d, failure logged %d", asked, logged)
	}
	// A second question that fails leaves the first one awaited, since when it was asked.
	w.mail.fail = false
	if loc := p1.review("bolha-us", id, "info", "Which collective?"); !strings.Contains(loc, "done=asked") {
		t.Fatalf("first question: %s", loc)
	}
	first, _ := w.srv.db.state(context.Background(), "bolha-us", id)
	w.mail.fail = true
	p2 := w.login("p2")
	if loc := p2.review("bolha-us", id, "info", "And your site?"); !strings.Contains(loc, "done=ask_failed") {
		t.Errorf("second question with mail down: %s", loc)
	}
	st, _ = w.srv.db.state(context.Background(), "bolha-us", id)
	if st.AwaitingSince == nil || first.AwaitingSince == nil || !st.AwaitingSince.Equal(*first.AwaitingSince) {
		t.Errorf("waiting since %v, want %v", st.AwaitingSince, first.AwaitingSince)
	}
	// No mail set up for the profile at all: refused before anything is written.
	w2 := newWorldWith(t, func(c string) string {
		return strings.Replace(c, `mail: { from: "aprova@bolha.example", reply_to: "cadastro@bolha.example", approve: true }`, `mail: {}`, 1)
	}, nil)
	id2 := uniq()
	w2.bolha.add(id2, "gil", "gil@example.org", "music")
	if loc := w2.login("p1").review("bolha-us", id2, "info", "Tell us more?"); !strings.Contains(loc, "error=mail") {
		t.Errorf("info with no mail: %s", loc)
	}
}

func TestServiceTokenAndGitLab(t *testing.T) {
	w := newWorld(t)
	j, g := uniq(), "9"+uniq()[:6]
	w.jorn.add(j, "hal", "hal@example.org", "journalist at a local paper")
	w.gitlab.add(g, "ivy", "ivy@example.org")
	sabia := w.login("sabia")
	sabia.post("/r/jornalismo/"+j+"/approve", url.Values{})
	if by, _ := w.jorn.state(j); by != "svc-jorn" {
		t.Errorf("jornalismo approved with %q, want the service token", by)
	}
	sabia.post("/r/gitlab-gcn/"+g+"/reject", url.Values{"body": {"unknown"}})
	if !w.gitlab.rejected[g] {
		t.Fatal("gitlab not rejected")
	}
	// jornalismo (approve: true) got the approval e-mail; the GitLab module
	// deletes the pending user (silent), so aprova's e-mail is the message.
	if len(w.mail.sent) != 2 || w.mail.sent[0].To != "hal@example.org" || !strings.Contains(w.mail.sent[0].Body, "was approved") ||
		w.mail.sent[1].To != "ivy@example.org" || !strings.Contains(w.mail.sent[1].Subject, "Your request to join") {
		t.Errorf("e-mails: %+v", w.mail.sent)
	}
}

func TestBulkReject(t *testing.T) {
	w := newWorld(t)
	a, b := uniq(), uniq()
	w.bolha.add(a, "bot1", "bot1@example.org", "XyZabcQwe")
	w.bolha.add(b, "bot2", "bot2@example.org", "AbcXyzQwe")
	p1, sabia := w.login("p1"), w.login("sabia")
	if status, _ := p1.post("/bulk-reject", url.Values{"service": {"bolha-us"}, "id": {a, b}, "body": {"bots"}}); status != http.StatusForbidden {
		t.Errorf("Protetor bulk: %d", status)
	}
	sabia.post("/bulk-reject", url.Values{"service": {"bolha-us"}, "id": {a, b}, "body": {"bot wave"}})
	_, ra := w.bolha.state(a)
	_, rb := w.bolha.state(b)
	if ra != "token-sabia" || rb != "token-sabia" || len(w.mail.sent) != 2 {
		t.Errorf("bulk: %q %q %d mails", ra, rb, len(w.mail.sent))
	}
}

func TestDecidedElsewhereIsGone(t *testing.T) {
	w := newWorld(t)
	id := uniq()
	w.bolha.add(id, "jo", "jo@example.org", "hi there")
	p1 := w.login("p1")
	p1.post("/r/bolha-us/"+id+"/comment", url.Values{"body": {"looking"}}) // aprova knows it now
	w.bolha.mu.Lock()
	delete(w.bolha.accounts, id) // decided directly on the instance
	w.bolha.mu.Unlock()
	if loc := p1.review("bolha-us", id, "approve", ""); !strings.Contains(loc, "done=gone") {
		t.Errorf("gone: %s", loc)
	}
	if d := w.decision("bolha-us", id); d != "gone" {
		t.Errorf("decision %q", d)
	}
}

func TestActionsNeedCSRFAndSameSite(t *testing.T) {
	w := newWorld(t)
	id := uniq()
	w.bolha.add(id, "kim", "kim@example.org", "hi there")
	p1 := w.login("p1")
	if status, _, _ := p1.do(http.MethodPost, "/r/bolha-us/"+id+"/reject", url.Values{"body": {"x"}}); status != http.StatusForbidden {
		t.Errorf("no csrf: %d", status)
	}
	req, _ := http.NewRequest(http.MethodPost, w.app.URL+"/r/bolha-us/"+id+"/reject", strings.NewReader(url.Values{"csrf": {p1.csrf}, "body": {"x"}}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Cookie", p1.cookie)
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	resp, _ := http.DefaultClient.Do(req)
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("cross-site: %d", resp.StatusCode)
	}
	if _, by := w.bolha.state(id); by != "" {
		t.Error("rejected anyway")
	}
}

func TestLosingTheRoleEndsTheSession(t *testing.T) {
	w := newWorld(t)
	p1 := w.login("p1")
	w.bolha.mu.Lock()
	w.bolha.roles["3"] = "Figurinhas"
	w.bolha.mu.Unlock()
	w.srv.db.pool.Exec(context.Background(), `UPDATE sessions SET role_checked = now() - interval '5 minutes'`)
	if status, loc, _ := p1.do(http.MethodGet, "/queue", nil); status != http.StatusFound || loc != "/" {
		t.Errorf("still in: %d %s", status, loc)
	}
}

func TestLogoutRevokesOnlyTheLastSession(t *testing.T) {
	w := newWorld(t)
	a, b := w.login("p1"), w.login("p1") // same token on the instance
	a.post("/logout", url.Values{})
	if contains(w.bolha.revoked, "token-p1") {
		t.Fatal("revoked a token another session uses")
	}
	if status, _, _ := b.do(http.MethodGet, "/queue", nil); status != http.StatusOK {
		t.Errorf("other session: %d", status)
	}
	b.post("/logout", url.Values{})
	if !contains(w.bolha.revoked, "token-p1") {
		t.Error("last session's token not revoked")
	}
}

func api(t *testing.T, w *world, token, method, path string, body any) (int, map[string]any) {
	t.Helper()
	var r *strings.Reader
	if body != nil {
		raw, _ := json.Marshal(body)
		r = strings.NewReader(string(raw))
	} else {
		r = strings.NewReader("")
	}
	req, _ := http.NewRequest(method, w.app.URL+path, r)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

var apiTokenRe = regexp.MustCompile(`aprova_[A-Za-z0-9_-]+`)

// apiToken makes a token that reads and acts (requests:act ticked); readToken one that only reads.
func (b *browser) apiToken() string { b.t.Helper(); return b.token(scopeAct) }

func (b *browser) readToken() string { b.t.Helper(); return b.token() }

func (b *browser) token(scopes ...string) string {
	b.t.Helper()
	_, _, page := b.do(http.MethodPost, "/api-docs", url.Values{"csrf": {b.csrf}, "action": {"create"}, "name": {"test"}, "days": {"1"}, "scope": scopes})
	tok := apiTokenRe.FindString(page)
	if tok == "" {
		b.t.Fatal("no API token on the page")
	}
	return tok
}

func TestAPIUsesTheSameRules(t *testing.T) {
	w := newWorld(t)
	id := uniq()
	w.bolha.add(id, "lia", "Lia@Example.org", "photographer")
	p1tok, p2tok := w.login("p1").apiToken(), w.login("p2").apiToken()
	if status, _ := api(t, w, "", http.MethodGet, "/api/v1/queue", nil); status != http.StatusUnauthorized {
		t.Errorf("no token: %d", status)
	}
	// A Mastodon token, from aprova's app or any other, is not an API token.
	for _, tok := range []string{"token-p1", "token-guto", "aprova_made-up"} {
		if status, _ := api(t, w, tok, http.MethodGet, "/api/v1/queue", nil); status != http.StatusUnauthorized {
			t.Errorf("%s: %d", tok, status)
		}
	}
	status, out := api(t, w, p1tok, http.MethodGet, "/api/v1/search?email=lia@example.org", nil)
	if status != http.StatusOK || len(out["requests"].([]any)) != 1 {
		t.Fatalf("search: %d %v", status, out)
	}
	if status, out := api(t, w, p1tok, http.MethodPost, "/api/v1/requests/bolha-us/"+id+"/reject", map[string]string{}); status != http.StatusUnprocessableEntity || out["error"] != "reason_required" {
		t.Errorf("reject without reason: %d %v", status, out)
	}
	api(t, w, p1tok, http.MethodPost, "/api/v1/requests/bolha-us/"+id+"/review", map[string]string{"verdict": "approve"})
	status, out = api(t, w, p2tok, http.MethodPost, "/api/v1/requests/bolha-us/"+id+"/review", map[string]string{"verdict": "approve"})
	if status != http.StatusOK || out["result"] != "approved" {
		t.Errorf("quorum by API: %d %v", status, out)
	}
	if by, _ := w.bolha.state(id); by != "token-p2" {
		t.Errorf("approved with %q", by)
	}
	if status, _ := api(t, w, p1tok, http.MethodGet, "/api/v1/requests/gitlab-gcn/1", nil); status != http.StatusNotFound {
		t.Errorf("gcn for a Protetor: %d", status)
	}
	// A browser session cookie alone never works on the API.
	b := w.login("p1")
	req, _ := http.NewRequest(http.MethodGet, w.app.URL+"/api/v1/queue", nil)
	req.Header.Set("Cookie", b.cookie)
	resp, _ := http.DefaultClient.Do(req)
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("cookie on the API: %d", resp.StatusCode)
	}
}

func TestDigestPostsOnlyChanges(t *testing.T) {
	w := newWorld(t)
	w.jorn.add(uniq(), "mo", "mo@example.org", "hi")
	w.bolha.add(uniq(), "nu", "nu@example.org", "hi") // auth moderator, no digest token: not counted
	w.srv.Digest(context.Background())
	w.srv.Digest(context.Background())
	if len(w.hook.msgs) != 1 || !strings.Contains(w.hook.msgs[0], "jornalismo.social 1") || strings.Contains(w.hook.msgs[0], "bolha.us") {
		t.Errorf("digest: %v", w.hook.msgs)
	}
	w.jorn.add(uniq(), "ox", "ox@example.org", "hi")
	w.srv.Digest(context.Background())
	if len(w.hook.msgs) != 2 || !strings.Contains(w.hook.msgs[1], "jornalismo.social 2") {
		t.Errorf("after a new one: %v", w.hook.msgs)
	}
}

func TestDescalateOnlyBySeniors(t *testing.T) {
	w := newWorld(t)
	id := uniq()
	w.bolha.add(id, "pat", "pat@example.org", "hello")
	p1, sabia := w.login("p1"), w.login("sabia")
	if _, loc := p1.post("/r/bolha-us/"+id+"/escalate", url.Values{}); !strings.Contains(loc, "why_required") {
		t.Errorf("escalate without why: %s", loc)
	}
	p1.post("/r/bolha-us/"+id+"/escalate", url.Values{"body": {"not sure"}})
	if status, _ := p1.post("/r/bolha-us/"+id+"/deescalate", url.Values{}); status != http.StatusForbidden {
		t.Errorf("Protetor de-escalating: %d", status)
	}
	sabia.post("/r/bolha-us/"+id+"/deescalate", url.Values{"body": {"fine"}})
	if w.escalated("bolha-us", id) {
		t.Error("still escalated")
	}
}

var _ = time.Now

// Once escalated, only the senior roles count toward the quorum, and only they decide.
func TestEscalatedQuorumCountsSeniorsOnly(t *testing.T) {
	w := newWorld(t)
	id := uniq()
	w.bolha.add(id, "quin", "quin@example.org", "I organize a reading club")
	p1, p2, sabia, guto := w.login("p1"), w.login("p2"), w.login("sabia"), w.login("guto")
	p1.post("/r/bolha-us/"+id+"/escalate", url.Values{"body": {"name matches an old ban"}})
	p1.review("bolha-us", id, "approve", "")
	p2.review("bolha-us", id, "approve", "")
	if by, _ := w.bolha.state(id); by != "" {
		t.Fatal("two Protetores approved an escalated request")
	}
	if status, _ := p2.post("/r/bolha-us/"+id+"/reject", url.Values{"body": {"no"}}); status != http.StatusForbidden {
		t.Errorf("Protetor rejecting an escalated request: %d", status)
	}
	sabia.review("bolha-us", id, "approve", "")
	if by, _ := w.bolha.state(id); by != "" {
		t.Fatal("one senior vote made the quorum")
	}
	guto.review("bolha-us", id, "approve", "")
	if by, _ := w.bolha.state(id); by != "token-guto" {
		t.Errorf("seniors' quorum: %q", by)
	}
}

// The module's credentials can read any account. aprova must only show what is
// a pending request, and must not take note of ids it never handled.
func TestNoDataAboutAccountsThatArentPending(t *testing.T) {
	w := newWorld(t)
	id := uniq()
	w.jorn.add(id, "admin", "secret-admin@jorn.example", "")
	w.jorn.mu.Lock()
	w.jorn.accounts[id].Approved = true // an account approved long ago, never seen by aprova
	w.jorn.mu.Unlock()
	p1 := w.login("p1")
	tok := p1.apiToken()
	p1.post("/r/jornalismo/"+id+"/comment", url.Values{"body": {"hi"}})
	api(t, w, tok, http.MethodPost, "/api/v1/requests/jornalismo/"+id+"/comment", map[string]string{"body": "hi"})
	status, out := api(t, w, tok, http.MethodGet, "/api/v1/requests/jornalismo/"+id, nil)
	if status != http.StatusNotFound || strings.Contains(fmtAny(out), "secret-admin") {
		t.Errorf("unknown account: %d %v", status, out)
	}
	var n int
	w.srv.db.pool.QueryRow(context.Background(), `SELECT count(*) FROM requests WHERE request_id = $1`, id).Scan(&n)
	if n != 0 {
		t.Error("a row was created for an id aprova never handled")
	}
	// A request aprova decided shows its history, never the account's data.
	d := uniq()
	w.jorn.add(d, "rae", "rae-private@jorn.example", "my reason")
	sabia := w.login("sabia")
	sabia.post("/r/jornalismo/"+d+"/approve", url.Values{})
	_, out = api(t, w, sabia.apiToken(), http.MethodGet, "/api/v1/requests/jornalismo/"+d, nil)
	if s := fmtAny(out); strings.Contains(s, "rae-private") || strings.Contains(s, "my reason") || out["decision"] != "approved" {
		t.Errorf("decided request: %v", out)
	}
}

func fmtAny(v any) string { raw, _ := json.Marshal(v); return string(raw) }

func TestAnswerNeedsAQuestion(t *testing.T) {
	w := newWorld(t)
	id := uniq()
	w.bolha.add(id, "sam", "sam@example.org", "hello")
	sabia, p1 := w.login("sabia"), w.login("p1")
	sabia.review("bolha-us", id, "reject", "known spammer")
	if _, loc := p1.post("/r/bolha-us/"+id+"/answer", url.Values{"body": {"fake answer"}}); !strings.Contains(loc, "not_waiting") {
		t.Errorf("answer with no question: %s", loc)
	}
	st, _ := w.srv.db.state(context.Background(), "bolha-us", id)
	if st.Round != 1 {
		t.Errorf("round moved to %d", st.Round)
	}
}

func TestWebhookURLStaysOutOfErrors(t *testing.T) {
	m := &mattermost{client: &http.Client{Timeout: time.Second}}
	err := m.post(context.Background(), "https://127.0.0.1:1/hooks/super-secret-id", "x")
	if err == nil || strings.Contains(err.Error(), "super-secret-id") {
		t.Errorf("error: %v", err)
	}
}

func (in *instance) sentDMs() []url.Values {
	in.mu.Lock()
	defer in.mu.Unlock()
	return append([]url.Values(nil), in.dms...)
}

func TestBotSendsDirectMessagesAndEachPersonCanTurnThemOff(t *testing.T) {
	w := newWorld(t)
	w.jorn.add(uniq(), "zed", "zed@example.org", "hi")
	w.srv.Digest(context.Background())
	dms := w.bolha.sentDMs()
	if len(dms) != 2 {
		t.Fatalf("%d digest DMs: %v", len(dms), dms)
	}
	for _, d := range dms {
		if d.Get("visibility") != "direct" || d.Get("token") != "bot-token" || strings.Contains(d.Get("status"), "zed@example.org") || d.Get("key") == "" {
			t.Errorf("dm: %v", d)
		}
	}
	if !strings.HasPrefix(dms[0].Get("status"), "@p1 ") && !strings.HasPrefix(dms[1].Get("status"), "@p1 ") {
		t.Error("no DM to p1")
	}
	// p2 turns them off in the panel; the next digest goes to p1 only.
	p2 := w.login("p2")
	if _, _, page := p2.do(http.MethodGet, "/queue", nil); !strings.Contains(page, "Turn off") {
		t.Fatal("no switch for a recipient")
	}
	p2.post("/prefs", url.Values{"dm": {"off"}})
	w.jorn.add(uniq(), "zoe", "zoe@example.org", "hi")
	w.srv.Digest(context.Background())
	dms = w.bolha.sentDMs()[2:]
	if len(dms) != 1 || !strings.HasPrefix(dms[0].Get("status"), "@p1 ") {
		t.Errorf("after p2 turned off: %v", dms)
	}
	// Someone who isn't a recipient sees no switch.
	if _, _, page := w.login("guto").do(http.MethodGet, "/queue", nil); strings.Contains(page, "Turn off") || strings.Contains(page, "Turn on") {
		t.Error("switch shown to a non-recipient")
	}
	// Escalations go to the escalation recipients.
	id := uniq()
	w.bolha.add(id, "ash", "ash@example.org", "hello")
	before := len(w.bolha.sentDMs())
	w.login("p1").post("/r/bolha-us/"+id+"/escalate", url.Values{"body": {"unsure"}})
	esc := w.bolha.sentDMs()[before:]
	if len(esc) != 1 || !strings.HasPrefix(esc[0].Get("status"), "@sabia ") || !strings.Contains(esc[0].Get("status"), "/r/bolha-us/"+id) {
		t.Errorf("escalation DM: %v", esc)
	}
}

// The bot is refused when its configuration is unclear.
func TestBotConfiguration(t *testing.T) {
	for name, dm := range map[string]string{
		"no token":               `{ token_env: T_NONE, recipients: [p1] }`,
		"no recipients":          `{ token_env: T_BOT }`,
		"remote":                 `{ token_env: T_BOT, recipients: ["p1@other.example"] }`,
		"roles, no lookup token": `{ token_env: T_BOT, recipient_role_ids: [1] }`,
		"bad hour":               `{ token_env: T_BOT, recipients: [p1], digest_hours: [24] }`,
	} {
		bad := strings.Replace(testConfig, `{ token_env: T_BOT, recipients: ["@p1", "P2"], escalation_recipients: [sabia] }`, dm, 1)
		if _, err := ParseConfig([]byte(fmt.Sprintf(bad, "https://a.example", "https://b.example", "https://c.example")), testEnv(map[string]string{"T_HOOK": "https://hook.example/x"})); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestAuthorsFixTheirOwnComments(t *testing.T) {
	w := newWorld(t)
	id := uniq()
	w.bolha.add(id, "tom", "tom@example.org", "hello")
	sabia, p1 := w.login("sabia"), w.login("p1")
	sabia.review("bolha-us", id, "reject", "Ne parece bot")
	ctx := context.Background()
	list, _ := w.srv.db.comments(ctx, "bolha-us", id)
	var cid int64
	for _, c := range list {
		if c.Kind == kindReview+"_"+verdictReject {
			cid = c.ID
		}
	}
	if cid == 0 {
		t.Fatalf("no review comment: %+v", list)
	}
	edit := func(c *browser, body string) string {
		_, loc := c.post("/r/bolha-us/"+id+"/edit", url.Values{"comment": {fmt.Sprint(cid)}, "body": {body}})
		return loc
	}
	if code, _ := p1.post("/r/bolha-us/"+id+"/edit", url.Values{"comment": {fmt.Sprint(cid)}, "body": {"hijack"}}); code != http.StatusForbidden {
		t.Errorf("someone else's comment: %d", code)
	}
	if loc := edit(sabia, ""); !strings.Contains(loc, "error=empty") {
		t.Errorf("empty edit: %s", loc)
	}
	if loc := edit(sabia, "Me parece bot"); !strings.Contains(loc, "done=edited") {
		t.Errorf("edit: %s", loc)
	}
	list, _ = w.srv.db.comments(ctx, "bolha-us", id)
	for _, c := range list {
		if c.ID == cid && (c.Body != "Me parece bot" || c.EditedAt == nil) {
			t.Errorf("after edit: %+v", c)
		}
	}
	var old string
	w.srv.db.pool.QueryRow(ctx, `SELECT detail FROM audit_log WHERE service = 'bolha-us' AND request_id = $1 AND action = 'comment_edit'`, id).Scan(&old)
	if old != "Ne parece bot" {
		t.Errorf("old text in the log: %q", old)
	}
	// A question already went out by e-mail: it stays as sent.
	sabia.review("bolha-us", id, "info", "Can you tell us more?")
	list, _ = w.srv.db.comments(ctx, "bolha-us", id)
	for _, c := range list {
		if c.Kind == kindInfoQuestion || c.Kind == kindReview+"_"+verdictInfo {
			if code, _ := sabia.post("/r/bolha-us/"+id+"/edit", url.Values{"comment": {fmt.Sprint(c.ID)}, "body": {"changed"}}); code != http.StatusForbidden {
				t.Errorf("edited a question already sent: %d", code)
			}
		}
	}
}

// A profile without approve: true sends nothing of aprova's own on approval.
func TestNoApprovalMailWhenOff(t *testing.T) {
	w := newWorld(t)
	g := "8" + uniq()[:6]
	w.gitlab.add(g, "una", "una@example.org")
	sabia := w.login("sabia")
	sabia.post("/r/gitlab-gcn/"+g+"/approve", url.Values{})
	if !w.gitlab.approved[g] {
		t.Fatal("not approved")
	}
	for _, m := range w.mail.sent {
		if m.To == "una@example.org" {
			t.Errorf("sent %q with approve off", m.Subject)
		}
	}
}

// With role ids the team comes from the instance, and with digest_hours the
// digest DM goes out once in each of those hours, only when something waits.
func TestBotFindsTheTeamByRoleAndKeepsToTheHours(t *testing.T) {
	loc, _ := time.LoadLocation("America/Sao_Paulo")
	var mu sync.Mutex
	now := time.Date(2026, 11, 7, 8, 30, 0, 0, loc)
	clock := func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	set := func(h, m int) { mu.Lock(); now = time.Date(2026, 11, 7, h, m, 0, 0, loc); mu.Unlock() }
	w := newWorldWith(t, func(c string) string {
		return strings.Replace(c, `{ token_env: T_BOT, recipients: ["@p1", "P2"], escalation_recipients: [sabia] }`,
			`{ token_env: T_BOT, recipient_role_ids: [1], escalation_role_ids: [5], lookup_token_env: T_LOOKUP, digest_hours: [9, 18] }`, 1)
	}, clock)
	w.bolha.team = map[string]int{"p1": 1, "P2": 1, "sabia": 5, "fig": 4}
	ctx := context.Background()
	w.jorn.add(uniq(), "zed", "zed@example.org", "hi")
	w.srv.Digest(ctx)
	if n := len(w.bolha.sentDMs()); n != 0 {
		t.Fatalf("%d DMs outside the hours", n)
	}
	set(9, 10)
	w.srv.Digest(ctx)
	dms := w.bolha.sentDMs()
	var to []string
	for _, d := range dms {
		to = append(to, strings.Fields(d.Get("status"))[0])
	}
	sort.Strings(to)
	if strings.Join(to, " ") != "@p1 @p2" {
		t.Fatalf("digest went to %v", to)
	}
	// Another request in the same hour: no second round.
	set(9, 40)
	w.jorn.add(uniq(), "zoe", "zoe@example.org", "hi")
	w.srv.Digest(ctx)
	if n := len(w.bolha.sentDMs()); n != 2 {
		t.Fatalf("%d DMs after a change in the same hour", n)
	}
	set(18, 5)
	w.srv.Digest(ctx)
	if n := len(w.bolha.sentDMs()); n != 4 {
		t.Fatalf("%d DMs after 18h", n)
	}
	// A role holder sees the switch; escalations go to the escalation role.
	if _, _, page := w.login("p1").do(http.MethodGet, "/queue", nil); !strings.Contains(page, "Turn off") {
		t.Error("no switch for a role holder")
	}
	id := uniq()
	w.bolha.add(id, "ash", "ash@example.org", "hello")
	before := len(w.bolha.sentDMs())
	w.login("p1").post("/r/bolha-us/"+id+"/escalate", url.Values{"body": {"unsure"}})
	esc := w.bolha.sentDMs()[before:]
	if len(esc) != 1 || !strings.HasPrefix(esc[0].Get("status"), "@sabia ") {
		t.Errorf("escalation DM: %v", esc)
	}
	w.bolha.mu.Lock()
	lookups := w.bolha.lookups
	w.bolha.mu.Unlock()
	if lookups != 3 { // one round of 3 pages (one account each), then the cache
		t.Errorf("%d lookups", lookups)
	}
}

// The request page shows where a pending sign-up came from and how many other
// accounts used the IP, never who they are; a decided request shows none of it. The IP is a
// public one: goweb's PublicAddr gives no origin for documentation ranges (198.51.100.0/24).
func TestOriginOfAPendingRequest(t *testing.T) {
	w := newWorld(t)
	id, spam, fam := uniq(), uniq(), uniq()
	w.bolha.add(id, "ana", "ana@example.org", "hello")
	w.bolha.add(spam, "spammer-name", "s@example.org", "")
	w.bolha.add(fam, "family-name", "f@example.org", "")
	w.bolha.mu.Lock()
	w.bolha.accounts[id].IP = "177.38.10.7"
	w.bolha.accounts[spam].IP, w.bolha.accounts[spam].Approved, w.bolha.accounts[spam].Suspended = "177.38.10.7", true, true
	w.bolha.accounts[fam].IP, w.bolha.accounts[fam].Approved = "177.38.10.7", true
	w.bolha.mu.Unlock()

	p1 := w.login("p1")
	_, _, page := p1.do(http.MethodGet, "/r/bolha-us/"+id, nil)
	for _, want := range []string{"177.38.10.7", "1 suspended", "1 active", "/admin/accounts?ip=177.38.10.7", strs("en")["check_ip_shared"]} {
		if !strings.Contains(page, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	if strings.Contains(page, "spammer-name") || strings.Contains(page, "family-name") {
		t.Error("the page names accounts that aren't pending")
	}
	_, out := api(t, w, p1.apiToken(), http.MethodGet, "/api/v1/requests/bolha-us/"+id, nil)
	if s := fmtAny(out); !strings.Contains(s, `"same_ip":{"active":1,"suspended":1}`) || strings.Contains(s, "spammer-name") {
		t.Errorf("api: %s", s)
	}
	// Shown, never required: the failed ip_shared check doesn't block the quorum.
	if s := fmtAny(out); !strings.Contains(s, `"chec`) || strings.Contains(s, `"checks_ok":false`) {
		t.Errorf("tally: %s", s)
	}

	sabia := w.login("sabia")
	sabia.post("/r/bolha-us/"+id+"/approve", url.Values{})
	_, out = api(t, w, sabia.apiToken(), http.MethodGet, "/api/v1/requests/bolha-us/"+id, nil)
	if s := fmtAny(out); strings.Contains(s, "177.38.10.7") || strings.Contains(s, "origin") {
		t.Errorf("a decided request shows its origin: %s", s)
	}
}

// The moderator picks the API token's lifetime; nothing is made before that,
// and only the listed lifetimes are taken.
func TestAPITokenLifetime(t *testing.T) {
	w := newWorld(t)
	b := w.login("p1")
	_, _, page := b.do(http.MethodGet, "/api-docs", nil)
	if apiTokenRe.MatchString(page) || !strings.Contains(page, `name="days" value="30"`) {
		t.Fatal("the page shows the lifetimes and makes no token")
	}
	if strings.Contains(page, `name="days" value="14"`) {
		t.Error("the page offers 14 days; the standard is 1, 7 or 30")
	}
	for _, days := range []string{"365", "14"} {
		_, _, page = b.do(http.MethodPost, "/api-docs", url.Values{"csrf": {b.csrf}, "action": {"create"}, "name": {"x"}, "days": {days}})
		if apiTokenRe.MatchString(page) {
			t.Errorf("a lifetime off the list (%s days) made a token", days)
		}
	}
	_, _, page = b.do(http.MethodPost, "/api-docs", url.Values{"csrf": {b.csrf}, "action": {"create"}, "name": {"x"}, "days": {"30"}})
	tok := apiTokenRe.FindString(page)
	if tok == "" {
		t.Fatal("no token for 30 days")
	}
	var expires time.Time
	if err := w.srv.db.pool.QueryRow(context.Background(), `SELECT expires FROM sessions WHERE id_hash = $1`, hashID(tok)).Scan(&expires); err != nil {
		t.Fatal(err)
	}
	if d := time.Until(expires); d < 29*24*time.Hour || d > 30*24*time.Hour+time.Minute {
		t.Errorf("expires in %v", d)
	}
	if status, _ := api(t, w, tok, http.MethodGet, "/api/v1/queue", nil); status != http.StatusOK {
		t.Errorf("the token works: %d", status)
	}
}

// The queue's cards count pending sign-ups per filter over the profiles shown, and the
// profile buttons narrow the queue to one profile.
func TestQueueCardsAndProfileButtons(t *testing.T) {
	w := newWorld(t)
	w.bolha.add(uniq(), "ana", "ana@example.org", "I write about coops")
	w.gitlab.add("78", "gl-user", "gl@example.org")
	sabia := w.login("sabia")
	_, _, page := sabia.do(http.MethodGet, "/queue", nil)
	for _, want := range []string{`href="/queue?p=gcn"`, `<span class="n">2</span>`, "@ana", "@gl-user"} {
		if !strings.Contains(page, want) {
			t.Errorf("queue lacks %q", want)
		}
	}
	_, _, page = sabia.do(http.MethodGet, "/queue?p=gcn", nil)
	if strings.Contains(page, "@ana") || !strings.Contains(page, "@gl-user") || !strings.Contains(page, `<span class="n">1</span>`) {
		t.Error("?p=gcn must show only the gcn profile, counted alone")
	}
	_, _, page = sabia.do(http.MethodGet, "/queue?p=nope", nil)
	if !strings.Contains(page, "@ana") || !strings.Contains(page, "@gl-user") {
		t.Error("an unknown profile must show them all")
	}
	if _, _, page := w.login("p1").do(http.MethodGet, "/queue", nil); strings.Contains(page, `href="/queue?p=`) {
		t.Error("one visible profile: no profile buttons")
	}
}

// The API follows goweb's standard: the contract matches the routes, unknown paths answer a
// JSON 404 behind the token, errors carry a message, answers carry the version, health.
func TestAPIStandard(t *testing.T) {
	w := newWorld(t)
	if problems := gapi.CheckSpec(openapiDoc, w.srv.apiRouter.Routes()); len(problems) > 0 {
		t.Fatalf("openapi.yaml and the routes differ:\n%s", strings.Join(problems, "\n"))
	}
	tok := w.login("p1").apiToken()
	if status, out := api(t, w, "", http.MethodGet, "/api/v1/openapi.json", nil); status != http.StatusOK || out["openapi"] != "3.1.0" {
		t.Errorf("spec: %d", status)
	}
	if status, out := api(t, w, "", http.MethodGet, "/api/v1/nope", nil); status != http.StatusUnauthorized || out["error"] != "missing_token" || out["message"] == "" {
		t.Errorf("unknown path without token: %d %v", status, out)
	}
	if status, out := api(t, w, tok, http.MethodGet, "/api/v1/nope", nil); status != http.StatusNotFound || out["error"] != "not_found" {
		t.Errorf("unknown path: %d %v", status, out)
	}
	if status, out := api(t, w, tok, http.MethodDelete, "/api/v1/me", nil); status != http.StatusMethodNotAllowed {
		t.Errorf("wrong method: %d %v", status, out)
	}
	if status, out := api(t, w, tok, http.MethodGet, "/api/v1/health", nil); status != http.StatusOK || out["app"] != "aprova" || out["version"] != Version {
		t.Errorf("health: %d %v", status, out)
	}
	if status, out := api(t, w, tok, http.MethodGet, "/api/v1/me", nil); status != http.StatusOK || out["version"] != Version {
		t.Errorf("me: %d %v", status, out)
	}
}

// /api-docs is public; signed in it lists the person's own tokens and revokes only those.
func TestAPIDocsListsAndRevokesOwnTokens(t *testing.T) {
	w := newWorld(t)
	anon := &browser{t: t, w: w}
	if _, _, page := anon.do(http.MethodGet, "/api-docs", nil); !strings.Contains(page, "/queue") || strings.Contains(page, `value="create"`) {
		t.Fatal("public docs: missing routes, or a token form")
	}
	p1, p2 := w.login("p1"), w.login("p2")
	tok1, tok2 := p1.apiToken(), p2.apiToken()
	_, _, page := p1.do(http.MethodGet, "/api-docs", nil)
	var id1 string
	if err := w.srv.db.pool.QueryRow(context.Background(), `SELECT left(id_hash,16) FROM sessions WHERE id_hash=$1`, hashID(tok1)).Scan(&id1); err != nil {
		t.Fatal(err)
	}
	var id2 string
	w.srv.db.pool.QueryRow(context.Background(), `SELECT left(id_hash,16) FROM sessions WHERE id_hash=$1`, hashID(tok2)).Scan(&id2)
	if !strings.Contains(page, `value="`+id1+`"`) || strings.Contains(page, id2) {
		t.Fatal("the list shows someone else's token, or misses one's own")
	}
	p1.do(http.MethodPost, "/api-docs", url.Values{"csrf": {p1.csrf}, "action": {"revoke"}, "id": {id2}})
	if status, _ := api(t, w, tok2, http.MethodGet, "/api/v1/me", nil); status != http.StatusOK {
		t.Error("revoked another person's token")
	}
	p1.do(http.MethodPost, "/api-docs", url.Values{"csrf": {p1.csrf}, "action": {"revoke"}, "id": {id1}})
	if status, _ := api(t, w, tok1, http.MethodGet, "/api/v1/me", nil); status != http.StatusUnauthorized {
		t.Error("own token still works after revoke")
	}
	if status, _, _ := p1.do(http.MethodGet, "/queue", nil); status != http.StatusOK {
		t.Error("revoking a token ended the browser session")
	}
}
