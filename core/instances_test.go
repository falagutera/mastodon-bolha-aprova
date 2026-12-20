package core

// Sign-in from more than one instance (0.26.0): the second fake instance (jorn) is also a
// sign-in instance, with its own OAuth app and its own people, whose account ids repeat
// bolha's. The profile jornal names roles of both instances.

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

// withJornal moves the jornalismo service out of bolha into a profile of its own, which
// bolha's seniors and jornalismo.social's Admin and Moderator share.
func withJornal(c string) string {
	c = strings.Replace(c, "services: [bolha-us, jornalismo]", "services: [bolha-us]", 1)
	return strings.Replace(c, "  gcn:\n", `  jornal:
    services: [jornalismo]
    approve: [Sábios, Fundador, "JORN:Admin", "JORN:Moderator"]
    bulk_reject: [Sábios, Fundador, "JORN:Admin"]
    escalate_to: [Sábios, Fundador, "JORN:Admin"]
    review: { quorum: 2 }
    mail: { from: "aprova@jornalismo.example" }
  gcn:
`, 1)
}

func jornalWorld(t *testing.T) *world { t.Helper(); return newWorldWith(t, withJornal, nil) }

func TestSignInThroughASecondInstance(t *testing.T) {
	w := jornalWorld(t)
	b := &browser{t: t, w: w}
	_, loc, _ := b.do(http.MethodGet, "/login?instance="+w.jorn.host(), nil)
	u, _ := url.Parse(loc)
	if u.Host != w.jorn.host() || u.Query().Get("client_id") != "jcid" || u.Query().Get("scope") != "profile" ||
		u.Query().Get("redirect_uri") != "https://aprova.example.org/auth/callback" {
		t.Fatalf("authorize: %s", loc)
	}
	// The primary keeps its own app and the admin scopes its auth: moderator service needs.
	_, loc, _ = (&browser{t: t, w: w}).do(http.MethodGet, "/login", nil)
	if u, _ := url.Parse(loc); u.Host != w.bolha.host() || u.Query().Get("client_id") != "cid" || u.Query().Get("scope") != "profile admin:read:accounts admin:write:accounts" {
		t.Fatalf("primary authorize: %s", loc)
	}
	if st, _, _ := (&browser{t: t, w: w}).do(http.MethodGet, "/login?instance=evil.example", nil); st != http.StatusBadRequest {
		t.Errorf("unknown instance: %d", st)
	}

	jid := uniq()
	w.jorn.add(jid, "rita", "rita@example.org", "reporter")
	j := w.loginJorn("jadmin")
	if j.csrf == "" {
		t.Fatal("jadmin could not sign in through the second instance")
	}
	if len(w.jorn.exchanged) != 1 || len(w.bolha.exchanged) != 0 {
		t.Errorf("codes exchanged: jorn %d, bolha %d", len(w.jorn.exchanged), len(w.bolha.exchanged))
	}
	var inst, acct, role string
	w.srv.db.pool.QueryRow(context.Background(), `SELECT instance, acct, role FROM sessions WHERE kind = 'web'`).Scan(&inst, &acct, &role)
	if inst != w.jorn.host() || acct != "jadmin@"+w.jorn.host() || role != w.jorn.host()+":Admin" {
		t.Errorf("session: %q %q %q", inst, acct, role)
	}
	_, _, page := j.do(http.MethodGet, "/queue", nil)
	if !strings.Contains(page, "rita") || strings.Contains(page, `href="/queue?p=bolha"`) {
		t.Error("jadmin should see jornal's queue and not bolha's")
	}
	// The index offers both instances.
	_, _, index := (&browser{t: t, w: w}).do(http.MethodGet, "/", nil)
	if !strings.Contains(index, "Sign in with jornalismo.social") || !strings.Contains(index, `/login?instance=`+url.QueryEscape(w.jorn.host())) {
		t.Error("no sign-in button for the second instance")
	}
	// Signing out revokes the token on its own instance, with its own app.
	j.post("/logout", url.Values{})
	w.srv.sweep(context.Background())
	if !contains(w.jorn.revoked, "token-jadmin") || contains(w.bolha.revoked, "token-jadmin") {
		t.Errorf("revoked: jorn %v, bolha %v", w.jorn.revoked, w.bolha.revoked)
	}
}

// The instance travels in the sealed state, never in the query: a callback can't move a
// sign-in to another instance.
func TestSignInStateCannotSwitchInstance(t *testing.T) {
	w := jornalWorld(t)
	start := func(path string) (*browser, string) {
		b := &browser{t: t, w: w}
		_, loc, _ := b.do(http.MethodGet, path, nil)
		u, _ := url.Parse(loc)
		return b, u.Query().Get("state")
	}
	a, _ := start("/login?instance=" + w.jorn.host())
	_, bolhaState := start("/login")
	if st, _, _ := a.do(http.MethodGet, "/auth/callback?state="+url.QueryEscape(bolhaState)+"&code=guto", nil); st != http.StatusBadRequest {
		t.Errorf("state of another sign-in: %d", st)
	}
	// Started on jorn, with a bolha code and a query naming bolha: the code goes to jorn,
	// which never issued it, and nobody signs in.
	a, state := start("/login?instance=" + w.jorn.host())
	if st, _, _ := a.do(http.MethodGet, "/auth/callback?state="+url.QueryEscape(state)+"&code=guto&instance="+w.bolha.host(), nil); st != http.StatusBadGateway {
		t.Errorf("bolha code on a jorn sign-in: %d", st)
	}
	if len(w.bolha.exchanged) != 0 {
		t.Error("a jorn sign-in reached bolha's /oauth/token")
	}
	// An issuer (RFC 9207) other than the instance it started on is refused.
	a, state = start("/login?instance=" + w.jorn.host())
	if st, _, _ := a.do(http.MethodGet, "/auth/callback?state="+url.QueryEscape(state)+"&code=jadmin&iss="+url.QueryEscape(w.bolha.srv.URL), nil); st != http.StatusBadRequest {
		t.Errorf("wrong issuer: %d", st)
	}
	a, state = start("/login?instance=" + w.jorn.host())
	if st, _, _ := a.do(http.MethodGet, "/auth/callback?state="+url.QueryEscape(state)+"&code=jadmin&iss="+url.QueryEscape(w.jorn.srv.URL+"/"), nil); st != http.StatusFound {
		t.Errorf("right issuer: %d", st)
	}
	var n int
	w.srv.db.pool.QueryRow(context.Background(), `SELECT count(*) FROM sessions`).Scan(&n)
	if n != 1 {
		t.Errorf("%d sessions, want only the last one", n)
	}
}

// bolha's guto and jornalismo's jadmin are both account 1: two people, two votes, two authors.
func TestSameIDOnTwoInstancesAreTwoVoters(t *testing.T) {
	w := jornalWorld(t)
	id := uniq()
	w.jorn.add(id, "rita", "rita@example.org", "reporter")
	guto, jadmin := w.login("guto"), w.loginJorn("jadmin")
	jadmin.post("/r/jornalismo/"+id+"/comment", url.Values{"body": {"from jornalismo"}})
	guto.review("jornalismo", id, "approve", "")
	if d := w.decision("jornalismo", id); d != "" {
		t.Fatalf("one vote decided: %q", d)
	}
	jadmin.review("jornalismo", id, "approve", "")
	if d := w.decision("jornalismo", id); d != "approved" {
		t.Fatalf("two people of quorum 2 approved, decision %q", d)
	}
	if by, _ := w.jorn.state(id); by != "svc-jorn" {
		t.Errorf("approved with %q, want the service token", by)
	}
	ctx := context.Background()
	rows, _ := w.srv.db.pool.Query(ctx, `SELECT reviewer_instance, reviewer_id, reviewer_acct FROM reviews WHERE request_id = $1 ORDER BY reviewer_instance`, id)
	got, _ := pgx.CollectRows(rows, func(r pgx.CollectableRow) (string, error) {
		var i, rid, a string
		err := r.Scan(&i, &rid, &a)
		return i + "/" + rid + "/" + a, err
	})
	if want := []string{"/1/guto", w.jorn.host() + "/1/jadmin@" + w.jorn.host()}; fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("reviews %v, want %v", got, want)
	}
	// guto (account 1 on bolha) can't edit jadmin's (account 1 on jornalismo) comment.
	var cid int64
	w.srv.db.pool.QueryRow(ctx, `SELECT id FROM comments WHERE request_id = $1 AND kind = 'comment'`, id).Scan(&cid)
	e := auditEntry{Actor: ident{ID: "1"}, ActorAcct: "guto", Profile: "jornal", Service: "jornalismo", RequestID: id}
	if err := w.srv.db.editComment(ctx, e, cid, "hijacked"); err != errNotYours {
		t.Errorf("same id on another instance edited the comment: %v", err)
	}
	e.Actor = ident{Inst: w.jorn.host(), ID: "1"}
	if err := w.srv.db.editComment(ctx, e, cid, "fixed"); err != nil {
		t.Errorf("the author could not edit: %v", err)
	}
	var actorInst string
	w.srv.db.pool.QueryRow(ctx, `SELECT actor_instance FROM audit_log WHERE request_id = $1 AND actor_acct LIKE 'jadmin@%' LIMIT 1`, id).Scan(&actorInst)
	if actorInst != w.jorn.host() {
		t.Errorf("audit actor_instance %q", actorInst)
	}
}

// The tally counts accounts per instance: the same id from two instances is two votes.
func TestTallyCountsAccountsPerInstance(t *testing.T) {
	p := &Profile{Approve: []string{"mod", "j:mod"}, EscalateTo: []string{"mod"}, Review: ReviewConfig{Quorum: 2}}
	rs := []review{{Reviewer: ident{ID: "5"}, ReviewerRole: "mod", Verdict: verdictApprove}, {Reviewer: ident{Inst: "j", ID: "5"}, ReviewerRole: "j:mod", Verdict: verdictApprove}}
	if tl := p.count(false, rs, nil); tl.Approvals != 2 {
		t.Errorf("approvals %d, want 2", tl.Approvals)
	}
	if got := latest(append(rs, review{Reviewer: ident{ID: "5"}, ReviewerRole: "mod", Verdict: verdictReject})); len(got) != 2 {
		t.Errorf("latest kept %d votes, want 2", len(got))
	}
}

// A qualified role opens its profile only; a role on jornalismo named like bolha's counts for nothing.
func TestQualifiedRoleGrantsOnlyItsProfile(t *testing.T) {
	w := jornalWorld(t)
	bid, jid := uniq(), uniq()
	w.bolha.add(bid, "bia", "bia@example.org", "hi")
	w.jorn.add(jid, "rita", "rita@example.org", "reporter")
	jmod := w.loginJorn("jmod")
	if st, _, _ := jmod.do(http.MethodGet, "/r/jornalismo/"+jid, nil); st != http.StatusOK {
		t.Errorf("jmod on jornal: %d", st)
	}
	if st, _, _ := jmod.do(http.MethodGet, "/r/bolha-us/"+bid, nil); st != http.StatusNotFound {
		t.Errorf("jmod on bolha: %d", st)
	}
	if st, loc := jmod.post("/r/bolha-us/"+bid+"/review", url.Values{"verdict": {"approve"}}); st == http.StatusSeeOther && strings.Contains(loc, "done=") {
		t.Errorf("jmod voted on bolha: %s", loc)
	}
	_, _, page := jmod.do(http.MethodGet, "/queue", nil)
	if strings.Contains(page, "bia") {
		t.Error("jmod sees bolha's applicants")
	}
	// Moderator may approve but not bulk-reject (only JORN:Admin, Sábios, Fundador).
	if st, _ := jmod.post("/bulk-reject", url.Values{"service": {"jornalismo"}, "id": {jid}, "body": {"spam"}}); st == http.StatusSeeOther {
		if w.decision("jornalismo", jid) == "rejected" {
			t.Error("jmod bulk-rejected")
		}
	}
	// jsab has a role named Sábios on jornalismo: no role here, no sign-in.
	if b := w.loginJorn("jsab"); b.csrf != "" {
		t.Error("a jornalismo role named like bolha's let jsab in")
	}
	if b := w.loginJorn("juser"); b.csrf != "" {
		t.Error("an account with no role signed in")
	}
}

func TestPrimaryOnlyRoleCannotSeeTheSecondaryOnlyProfile(t *testing.T) {
	w := jornalWorld(t)
	jid := uniq()
	w.jorn.add(jid, "rita", "rita@example.org", "reporter")
	p1 := w.login("p1") // Protetores: bolha only
	if st, _, _ := p1.do(http.MethodGet, "/r/jornalismo/"+jid, nil); st != http.StatusNotFound {
		t.Errorf("p1 on jornal: %d", st)
	}
	_, _, page := p1.do(http.MethodGet, "/queue", nil)
	if strings.Contains(page, "rita") {
		t.Error("p1 sees jornal's applicants")
	}
	tok := p1.readToken()
	if _, out := api(t, w, tok, http.MethodGet, "/api/v1/me", nil); fmt.Sprint(out["profiles"]) != "[map[id:bolha name:bolha]]" {
		t.Errorf("p1 profiles: %v", out["profiles"])
	}
}

// A token made by someone from the second instance acts as them: their instance, their
// role, their id; and nobody with the same id elsewhere lists or revokes it.
func TestAPITokenOfASecondInstanceUser(t *testing.T) {
	w := jornalWorld(t)
	jid := uniq()
	w.jorn.add(jid, "rita", "rita@example.org", "reporter")
	jadmin := w.loginJorn("jadmin")
	tok := jadmin.apiToken()
	st, out := api(t, w, tok, http.MethodGet, "/api/v1/me", nil)
	if st != http.StatusOK || out["instance"] != w.jorn.host() || out["acct"] != "jadmin@"+w.jorn.host() || out["role"] != w.jorn.host()+":Admin" {
		t.Fatalf("me: %d %v", st, out)
	}
	if st, out := api(t, w, tok, http.MethodPost, "/api/v1/requests/jornalismo/"+jid+"/review", map[string]string{"verdict": "approve"}); st != http.StatusOK {
		t.Fatalf("review: %d %v", st, out)
	}
	var inst, rid string
	w.srv.db.pool.QueryRow(context.Background(), `SELECT reviewer_instance, reviewer_id FROM reviews WHERE request_id = $1`, jid).Scan(&inst, &rid)
	if inst != w.jorn.host() || rid != "1" {
		t.Errorf("vote by %q/%q", inst, rid)
	}
	if st, _ := api(t, w, tok, http.MethodGet, "/api/v1/requests/bolha-us/1", nil); st != http.StatusNotFound {
		t.Errorf("jadmin's token on bolha: %d", st)
	}
	// guto is account 1 on bolha: jadmin's token is not his to see or revoke.
	guto := w.login("guto")
	_, _, page := guto.do(http.MethodGet, "/api-docs", nil)
	if strings.Contains(page, shortID(tok)) {
		t.Error("guto lists jadmin's token")
	}
	guto.do(http.MethodPost, "/api-docs", url.Values{"csrf": {guto.csrf}, "action": {"revoke"}, "id": {shortID(tok)}})
	if st, _ := api(t, w, tok, http.MethodGet, "/api/v1/me", nil); st != http.StatusOK {
		t.Error("guto revoked jadmin's token")
	}
	// The role is checked on jornalismo: losing it there ends the token; bolha's account 1 changing role does not.
	w.bolha.mu.Lock()
	w.bolha.roles["1"] = ""
	w.bolha.mu.Unlock()
	age := func() {
		w.srv.db.pool.Exec(context.Background(), `UPDATE sessions SET role_checked = now() - interval '2 minutes'`)
	}
	age()
	if st, _ := api(t, w, tok, http.MethodGet, "/api/v1/me", nil); st != http.StatusOK {
		t.Errorf("a role change on bolha ended jadmin's token: %d", st)
	}
	w.jorn.mu.Lock()
	w.jorn.roles["1"] = "Owner"
	w.jorn.mu.Unlock()
	age()
	if st, _ := api(t, w, tok, http.MethodGet, "/api/v1/me", nil); st != http.StatusUnauthorized {
		t.Errorf("jadmin lost the role on jornalismo, token still works: %d", st)
	}
}

// Someone from the second instance never touches the DM preferences of a primary account,
// even with the same username.
func TestDMPreferencesStayOnThePrimary(t *testing.T) {
	w := newWorldWith(t, func(c string) string {
		return strings.Replace(withJornal(c), `approve: [Sábios, Fundador, "JORN:Admin", "JORN:Moderator"]`, `approve: [Sábios, Fundador, "JORN:Admin", "JORN:Moderator", "JORN:Protetores"]`, 1)
	}, nil)
	w.jorn.mu.Lock()
	w.jorn.people = map[string]*person{"token-p1": {"9", "p1", "Protetores"}}
	w.jorn.mu.Unlock()
	jp1 := w.loginJorn("p1")
	if jp1.csrf == "" {
		t.Fatal("jornalismo's p1 could not sign in")
	}
	jp1.post("/prefs", url.Values{"dm": {"off"}})
	off, _ := w.srv.db.dmOff(context.Background(), []string{"p1"})
	if off["p1"] {
		t.Error("jornalismo's p1 turned off bolha's p1's DMs")
	}
}

func TestSignInConfigErrors(t *testing.T) {
	env := testEnv(map[string]string{"T_HOOK": "https://hook.example/x", "APROVA_DB_HOST": "db.invalid"})
	parse := func(c string) error {
		_, err := ParseConfig([]byte(fmt.Sprintf(c, "https://a.example", "https://b.example", "https://c.example")), env)
		return err
	}
	if err := parse(strings.ReplaceAll(withJornal(testConfig), "JORN:", "b.example:")); err != nil {
		t.Fatalf("good config refused: %v", err)
	}
	si := "  - { url: %[2]s, name: jornalismo.social, client_id_env: T_JCID, client_secret_env: T_JCSECRET }\n"
	for name, c := range map[string]string{
		"http sign_in":         strings.Replace(testConfig, si, "  - { url: http://b.example, client_id_env: T_JCID, client_secret_env: T_JCSECRET }\n", 1),
		"sign_in with a path":  strings.Replace(testConfig, si, "  - { url: https://b.example/x, client_id_env: T_JCID, client_secret_env: T_JCSECRET }\n", 1),
		"the primary again":    strings.Replace(testConfig, si, "  - { url: %[1]s, client_id_env: T_JCID, client_secret_env: T_JCSECRET }\n", 1),
		"twice":                strings.Replace(testConfig, si, si+si, 1),
		"no client env":        strings.Replace(testConfig, si, "  - { url: %[2]s }\n", 1),
		"empty client env":     strings.Replace(testConfig, si, "  - { url: %[2]s, client_id_env: T_NONE, client_secret_env: T_JCSECRET }\n", 1),
		"unknown qualifier":    strings.Replace(testConfig, "escalate_to: [Sábios, Fundador]\n    review: { quorum: 2, required", "escalate_to: [Sábios, \"other.example:Admin\"]\n    review: { quorum: 2, required", 1),
		"colon in a bare role": strings.Replace(testConfig, "approve: [Protetores, Sábios, Fundador]", "approve: [\"Pro:tetores\", Sábios, Fundador]", 1),
		"qualifier, no name":   strings.Replace(testConfig, "approve: [Protetores, Sábios, Fundador]", "approve: [\"b.example:\", Sábios, Fundador]", 1),
		// bolha-us is auth: moderator on a.example: a b.example role in its profile would
		// see a service only a.example tokens can act on.
		"moderator service, other instance's role": strings.Replace(testConfig, "approve: [Protetores, Sábios, Fundador]", "approve: [Protetores, Sábios, Fundador, \"b.example:Admin\"]", 1),
		// auth: moderator on a host nobody signs in with.
		"moderator off the sign-in instances": strings.Replace(testConfig, "url: %[3]s, auth: token, token_env: T_GITLAB", "url: %[3]s, auth: moderator", 1),
	} {
		if err := parse(c); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	// A qualified role on the primary is just the role.
	cfg, err := ParseConfig([]byte(fmt.Sprintf(strings.Replace(testConfig, "approve: [Protetores, Sábios, Fundador]", "approve: [\"A.EXAMPLE:Protetores\", Sábios, Fundador]", 1), "https://a.example", "https://b.example", "https://c.example")), env)
	if err != nil || cfg.Profiles["bolha"].Approve[0] != "Protetores" {
		t.Errorf("primary-qualified role: %v %v", err, cfg)
	}
	// auth: moderator on the second sign-in instance works when the profile is all theirs.
	ok := strings.Replace(strings.ReplaceAll(withJornal(testConfig), "JORN:", "b.example:"), "auth: token, token_env: T_JORN", "auth: moderator", 1)
	ok = strings.Replace(ok, "approve: [Sábios, Fundador, \"b.example:Admin\", \"b.example:Moderator\"]", "approve: [\"b.example:Admin\", \"b.example:Moderator\"]", 1)
	ok = strings.Replace(ok, "bulk_reject: [Sábios, Fundador, \"b.example:Admin\"]\n    escalate_to: [Sábios, Fundador, \"b.example:Admin\"]", "bulk_reject: [\"b.example:Admin\"]\n    escalate_to: [\"b.example:Admin\"]", 1)
	cfg, err = ParseConfig([]byte(fmt.Sprintf(ok, "https://a.example", "https://b.example", "https://c.example")), env)
	if err != nil {
		t.Fatalf("moderator service on the second instance: %v", err)
	}
	if !cfg.moderatorScopes(cfg.signIns[1]) || !cfg.moderatorScopes(cfg.signIns[0]) {
		t.Error("each instance with a moderator service asks for the admin scopes")
	}
	svc := &service{cfg: cfg.Services["jornalismo"]}
	if a := actorFor(session{Who: ident{Inst: "", ID: "1"}, Token: "t"}, svc); a.Token != "" {
		t.Error("a primary token went to the second instance's moderator service")
	}
	if a := actorFor(session{Who: ident{Inst: "b.example", ID: "1"}, Token: "t"}, svc); a.Token != "t" {
		t.Error("the second instance's own token did not reach its moderator service")
	}
}

func TestRoleKeys(t *testing.T) {
	for _, c := range []struct{ key, name, want string }{
		{"", "Sábios", "Sábios"},
		{"", "", ""},
		{"", "jornalismo.social:Admin", ""}, // a primary role can't pose as another instance's
		{"jornalismo.social", "Admin", "jornalismo.social:Admin"},
		{"jornalismo.social", "Sábios", "jornalismo.social:Sábios"},
		{"jornalismo.social", "", ""},
		{"jornalismo.social", "evil:Admin", ""}, // a crafted name gets no key on any instance
		{"a", "b:Admin", ""},
	} {
		if got := roleKey(c.key, c.name); got != c.want {
			t.Errorf("roleKey(%q, %q) = %q, want %q", c.key, c.name, got, c.want)
		}
	}
}

// A role named "evil:Admin" on one instance matches no qualified role: not other.host:Admin,
// not evil:Admin, not the instance's own Admin.
func TestCraftedRoleNameMatchesNothing(t *testing.T) {
	cfg, err := ParseConfig([]byte(fmt.Sprintf(strings.Replace(withJornal(testConfig), "JORN:", "b.example:", -1), "https://a.example", "https://b.example", "https://c.example")),
		testEnv(map[string]string{"T_HOOK": "https://hook.example/x", "APROVA_DB_HOST": "db.invalid"}))
	if err != nil {
		t.Fatal(err)
	}
	for _, si := range cfg.signIns {
		for _, name := range []string{"evil:Admin", "b.example:Admin", "a.example:Sábios", ":Admin", "Admin:"} {
			k := roleKey(si.key, name)
			for _, p := range cfg.Profiles {
				if p.canView(k) {
					t.Errorf("role %q on %q (key %q) opens profile %s", name, si.host, k, p.id)
				}
			}
		}
	}
	// Nested hosts can't meet: a key splits back into one (instance, role) pair.
	if roleKey("a", "b:Admin") == roleKey("a:b", "Admin") {
		t.Error("two (instance, role) pairs share a key")
	}
	for _, bad := range []string{"https://b.example.", "https://-b.example", "https://b_x.example"} {
		c := strings.Replace(testConfig, "url: %[2]s, name: jornalismo.social", "url: "+bad+", name: jornalismo.social", 1)
		if _, err := ParseConfig([]byte(fmt.Sprintf(c, "https://a.example", "https://b.example", "https://c.example")),
			testEnv(map[string]string{"T_HOOK": "https://hook.example/x", "APROVA_DB_HOST": "db.invalid"})); err == nil {
			t.Errorf("sign_in %s accepted", bad)
		}
	}
}

// schema.sql upgrades a 0.25 database and runs again without harm. It needs the owner's
// password (APROVA_TEST_DB_OWNER_PASSWORD, or PGPASSWORD as in CI; user postgres): the app's
// role can't alter tables.
func TestSchemaMigrationIsIdempotent(t *testing.T) {
	pw := os.Getenv("APROVA_TEST_DB_OWNER_PASSWORD")
	if pw == "" {
		pw = os.Getenv("PGPASSWORD") // what the CI job already sets for psql
	}
	if os.Getenv("APROVA_TEST_DB_HOST") == "" || pw == "" {
		t.Skip("APROVA_TEST_DB_HOST or APROVA_TEST_DB_OWNER_PASSWORD (PGPASSWORD) not set")
	}
	ctx := context.Background()
	dsn := func(db string) string {
		u := url.URL{Scheme: "postgres", User: url.UserPassword("postgres", pw), Host: os.Getenv("APROVA_TEST_DB_HOST") + ":" + os.Getenv("APROVA_TEST_DB_PORT"),
			Path: "/" + db, RawQuery: "sslmode=disable"}
		return u.String()
	}
	admin, err := pgx.Connect(ctx, dsn("postgres"))
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close(ctx)
	const db = "aprova_migrate_test"
	admin.Exec(ctx, "DROP DATABASE IF EXISTS "+db)
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+db); err != nil {
		t.Fatal(err)
	}
	defer admin.Exec(context.Background(), "DROP DATABASE IF EXISTS "+db+" WITH (FORCE)")
	c, err := pgx.Connect(ctx, dsn(db))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close(ctx)
	// The 0.25 tables this release changes, with a row each.
	old := `
CREATE TABLE sessions (id_hash text PRIMARY KEY, account_id text NOT NULL, acct text NOT NULL, role text NOT NULL,
  role_checked timestamptz NOT NULL, token bytea NOT NULL, token_hash text NOT NULL, csrf text NOT NULL, expires timestamptz NOT NULL,
  kind text NOT NULL DEFAULT 'web', name text NOT NULL DEFAULT '', created timestamptz NOT NULL DEFAULT now(), last_used timestamptz, scopes text[]);
CREATE TABLE reviews (service text NOT NULL, request_id text NOT NULL, round integer NOT NULL, reviewer_id text NOT NULL,
  reviewer_acct text NOT NULL, reviewer_role text NOT NULL, verdict text NOT NULL CHECK (verdict IN ('approve', 'reject', 'info')),
  at timestamptz NOT NULL DEFAULT now(), PRIMARY KEY (service, request_id, round, reviewer_id));
CREATE TABLE comments (id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY, service text NOT NULL, request_id text NOT NULL,
  round integer NOT NULL, author_id text NOT NULL, author_acct text NOT NULL, kind text NOT NULL, body text NOT NULL,
  at timestamptz NOT NULL DEFAULT now(), edited_at timestamptz);
CREATE TABLE audit_log (id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY, at timestamptz NOT NULL DEFAULT now(), actor_id text NOT NULL,
  actor_acct text NOT NULL, profile text NOT NULL, service text NOT NULL, request_id text NOT NULL, username text NOT NULL,
  action text NOT NULL, detail text NOT NULL DEFAULT '', result text NOT NULL, via text NOT NULL DEFAULT '');
INSERT INTO sessions (id_hash, account_id, acct, role, role_checked, token, token_hash, csrf, expires) VALUES ('h', '1', 'guto', 'Fundador', now(), '\x00', 't', 'c', now() + interval '1 hour');
INSERT INTO reviews VALUES ('s', '7', 1, '1', 'guto', 'Fundador', 'approve', now());
INSERT INTO comments (service, request_id, round, author_id, author_acct, kind, body) VALUES ('s', '7', 1, '1', 'guto', 'comment', 'hi');
INSERT INTO audit_log (actor_id, actor_acct, profile, service, request_id, username, action, result) VALUES ('1', 'guto', 'p', 's', '7', 'u', 'approve', 'ok');`
	if _, err := c.Exec(ctx, old); err != nil {
		t.Fatal(err)
	}
	schema, err := os.ReadFile("../schema.sql")
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if _, err := c.Exec(ctx, string(schema)); err != nil {
			t.Fatalf("apply %d: %v", i+1, err)
		}
	}
	var inst [4]string
	c.QueryRow(ctx, `SELECT (SELECT instance FROM sessions), (SELECT reviewer_instance FROM reviews), (SELECT author_instance FROM comments), (SELECT actor_instance FROM audit_log)`).
		Scan(&inst[0], &inst[1], &inst[2], &inst[3])
	if inst != [4]string{} {
		t.Errorf("old rows are not the primary's: %q", inst)
	}
	// The vote key has the instance: account 1 on another instance votes too, account 1 on the primary once.
	if _, err := c.Exec(ctx, `INSERT INTO reviews (service, request_id, round, reviewer_instance, reviewer_id, reviewer_acct, reviewer_role, verdict)
		VALUES ('s', '7', 1, 'j.example', '1', 'jadmin@j.example', 'j.example:Admin', 'approve')`); err != nil {
		t.Errorf("same id on another instance: %v", err)
	}
	if _, err := c.Exec(ctx, `INSERT INTO reviews (service, request_id, round, reviewer_id, reviewer_acct, reviewer_role, verdict) VALUES ('s', '7', 1, '1', 'guto', 'Fundador', 'reject')`); err == nil {
		t.Error("the primary's account 1 voted twice")
	}
}
