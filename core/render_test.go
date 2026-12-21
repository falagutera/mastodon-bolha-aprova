package core

import (
	"bytes"
	"html/template"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"gitlab.gutocarvalho.net/open/base/goweb/lookup"
	"gitlab.gutocarvalho.net/open/bolha/aprova/module"
)

// Every page renders in every language, with data in every branch. A template
// error would otherwise only reach the log, after a 200.
func TestEveryPageRenders(t *testing.T) {
	tmpl, err := parseTemplates(nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, lang := range supportedLangs {
		v := viewData{T: strs(lang), Lang: lang, Version: "test", Domain: "aprova.example", Acct: "ana", Role: "Sábios", CSRF: "c",
			Flash: "x", Error: "y", Modules: []string{"mastodon"}, Message: "m", Filters: filters, Mail: true, Filter: "new",
			Pager: newPager("/queue", map[string][]string{"f": {"new"}}, 2, 1, 3)}
		item := itemView{Service: "s", ID: "1", Username: "u", Email: "e@x", Reason: "r", Status: "ready", Approvals: 2, Needed: 2, Stale: true, Flags: []string{checkBotSignal}, CanBulk: true}
		v.Profiles = []profileView{{ID: "p", Name: "P", Counts: map[string]int{"ready": 1}, Services: []serviceView{
			{ID: "s", Name: "S", CanBulk: true, Items: []itemView{item}, Total: 1}, {ID: "t", Name: "T", Error: "unavailable"}, {ID: "u", Name: "U"}, {ID: "v", Name: "V", Total: 4}}}}
		for _, kind := range []string{kindComment, kindReview + "_approve", kindReview + "_reject", kindEscalate, kindDeescalate, kindInfoQuestion, kindInfoAnswer, kindRejectReason, kindApproveNote} {
			v.Req.Comments = append(v.Req.Comments, comment{Round: 1, Author: "a", Kind: kind, Body: "<b>x</b>", At: time.Now()})
		}
		v.Req.Comments = append(v.Req.Comments, comment{Kind: kindSystem, Body: "conflict", At: time.Now()})
		v.Audit = []auditEntry{{ActorAcct: "a", Profile: "p", Service: "s", RequestID: "1", Username: "u", Action: "approve", Detail: "d", Result: "ok", At: time.Now()}}
		for _, rv := range []requestView{
			{Service: "s", ID: "1", Pending: true, Username: "u", Email: "e@x", Reason: "r", Escalated: true, Awaiting: "now",
				Checks:    []module.Check{{Name: checkBotSignal, OK: false, Detail: "link_in_reason"}, {Name: checkReason, OK: true}},
				Reviews:   []reviewView{{Acct: "a", Role: "Sábios", Verdict: verdictApprove, Counts: true}, {Acct: "b", Verdict: verdictReject}, {Acct: "c", Verdict: verdictInfo}},
				CanReview: true, CanDecide: true, CanDeescalate: true, WouldApprove: true, SendsWelcome: true,
				Origin: &lookup.Origin{IP: "203.0.113.9", Place: "<b>x</b>", ASN: "AS1", Network: "N", Route: "203.0.113.0/24", Hostname: "h", Timezone: "z", InfoURL: "https://ip.example/?ip=203.0.113.9", InfoHost: "ip.example", Instance: "<b>x</b>",
					SameIP: map[string]int{"suspended": 1, "active": 2}, SameIPSeen: true, SameIPMore: true, SameIPURL: "https://i.example/admin/accounts?ip=203.0.113.9", InfoDown: true},
				Breaches: []lookup.Breach{{Provider: lookup.HIBP, Count: 14, Names: []string{"<b>x</b>", "B"}, Oldest: "2012", Newest: "2024"}, {Provider: lookup.XON, Down: true}, {Provider: lookup.XON}, {Provider: lookup.HIBP, Off: true}},
				Reputation: []lookup.Rep{{Provider: lookup.SFS, IP: &lookup.Hit{Listed: true, Reports: 84, Score: 95, Last: "2026-11-20"}, Email: &lookup.Hit{}, Tor: true},
					{Provider: lookup.AbuseIPDB, IP: &lookup.Hit{Listed: true, Reports: 1, Reporters: 1, Score: 12, Last: "2026-11-01"}, Usage: "<b>x</b>"},
					{Provider: lookup.CleanTalk, IP: &lookup.Hit{Listed: true, Reports: 4, Score: 40}, Email: &lookup.Hit{Disposable: true}, Network: "hosting", Tor: true},
					{Provider: lookup.SFS, Down: true}, {Provider: lookup.AbuseIPDB, Off: true}}},
			{Service: "s", ID: "1", Pending: true, Origin: &lookup.Origin{IP: "203.0.113.9", SameIPDown: true}},
			{Service: "s", ID: "1", Pending: true, Domain: &lookup.Domain{Provider: lookup.IPTools, Domain: "mail.<b>x</b>", Registrable: "<b>x</b>", Created: "2026-12-01", AgeDays: 18,
				Registrar: "<b>x</b>", RegistrarCountry: "US", RegistrantCountry: "BR", Status: []string{"ok"}, AbuseEmail: "a@x", AbusePhone: "+1", AbuseName: "<b>x</b>",
				IP: "203.0.113.7", Country: "BR", Network: "<b>x</b>", InfoURL: "https://ip.example/?ip=203.0.113.7", InfoHost: "ip.example", Site: lookup.SiteActive, Title: "<b>x</b>", Stale: true}},
			{Service: "s", ID: "1", Pending: true, Domain: &lookup.Domain{Domain: "d", Site: lookup.SiteParked}},
			{Service: "s", ID: "1", Pending: true, Domain: &lookup.Domain{Domain: "d", Site: lookup.SiteRedirect, SiteStatus: 301, Unknown: true}},
			{Service: "s", ID: "1", Pending: true, Domain: &lookup.Domain{Domain: "d", Site: lookup.SiteNone}},
			{Service: "s", ID: "1", Pending: true, Domain: &lookup.Domain{Domain: "d", Unregistered: true}},
			{Service: "s", ID: "1", Pending: true, Domain: &lookup.Domain{Domain: "d", Down: true, InfoHost: "ip.example"}},
			{Service: "s", ID: "1", Pending: true, Domain: &lookup.Domain{Domain: "gmail.com", Common: true}},
			{Service: "s", ID: "1", Pending: true, Origin: &lookup.Origin{IP: "203.0.113.9", SameIPSeen: true}},
			{Service: "s", ID: "1", Pending: true, CanReview: true, SilentReject: true},
			{Service: "s", ID: "1", Decision: "approved", DecidedBy: "ana"},
			{Service: "s", ID: "1"},
		} {
			comments := v.Req.Comments
			v.Req = rv
			v.Req.Comments = comments
			for _, page := range []string{"index.html", "queue.html", "request.html", "audit.html", "error.html", "apidocs_page.html"} {
				var b bytes.Buffer
				if err := tmpl.ExecuteTemplate(&b, page, v); err != nil {
					t.Fatalf("%s %s: %v", lang, page, err)
				}
				if strings.Contains(b.String(), "<b>x</b>") {
					t.Errorf("%s %s: HTML not escaped", lang, page)
				}
			}
		}
	}
}

// The rules page renders in both languages, with tabs only when there is more
// than one profile, and only the selected profile's card.
func TestRulesPageRenders(t *testing.T) {
	tmpl, err := parseTemplates(nil)
	if err != nil {
		t.Fatal(err)
	}
	a := ruleView{ID: "a", Name: "<b>x</b>", Services: []string{"s1", "s2"}, Approve: []string{"r"}, EscalateTo: []string{"r"}, Quorum: 2, RejectQuorum: 2,
		Escalate: true, Checks: []string{checkBotSignal}, Welcome: true, Unanswered: 24, NoAutoAct: []string{"s2"}, RejectMail: true, ApproveMail: true,
		AppWelcome: []string{"s1"}, NoWelcome: []string{"s2", "s3"},
		Mails: profileMails(&Profile{id: "a", Mail: ProfileMail{WelcomeBody: "<b>x</b> {{.Service}}"}}, true, false, false)}
	b := ruleView{ID: "b", Name: "B", Services: []string{"s3"}, AutoBounce: true, AppWelcome: []string{"s3", "s4"}, NoWelcome: []string{"s5"}}
	for _, lang := range supportedLangs {
		for _, c := range []struct {
			rules    []ruleView
			selected string
			tabs     bool
		}{{[]ruleView{a, b}, "b", true}, {[]ruleView{a}, "a", false}, {nil, "", false}} {
			v := viewData{T: strs(lang), Lang: lang, Version: "test", Domain: "aprova.example", Acct: "ana", Role: "r", Nav: "rules", Rules: c.rules, Selected: c.selected,
				ConfigSource: "https://git.example/aprova.yaml", ConfigSourceURL: "https://git.example/aprova.yaml"}
			var out bytes.Buffer
			if err := tmpl.ExecuteTemplate(&out, "rules.html", v); err != nil {
				t.Fatalf("%s: %v", lang, err)
			}
			page := out.String()
			if strings.Contains(page, "<b>x</b>") {
				t.Errorf("%s: HTML not escaped", lang)
			}
			if strings.Contains(page, `class="proftabs"`) != c.tabs {
				t.Errorf("%s, %d profiles: tabs = %v", lang, len(c.rules), !c.tabs)
			}
			if n := strings.Count(page, `class="card rulecard"`); n != min(len(c.rules), 1) {
				t.Errorf("%s: %d profile cards", lang, n)
			}
			if strings.Contains(page, "rules_") || strings.Contains(page, "—") {
				t.Errorf("%s: raw key or dash on the page", lang)
			}
			// The applicant e-mails come with the profile a only: three boxes, the
			// template text as written, the keys, and the link to the file.
			if c.selected == "a" {
				for _, want := range []string{`class="mail"`, "profiles.a.mail.welcome_body", "profiles.a.mail.approve: true", "{{.Service}}", `<a href="https://git.example/aprova.yaml">`} {
					if !strings.Contains(page, want) {
						t.Errorf("%s: e-mail box without %q", lang, want)
					}
				}
				if n := strings.Count(page, `<details class="mail">`); n != 3 {
					t.Errorf("%s: %d e-mail boxes", lang, n)
				}
			}
		}
	}
}

// The built-in text fills what the config leaves empty, and says so.
func TestProfileMailsFallBackToTheBuiltIn(t *testing.T) {
	p := &Profile{id: "p", Mail: ProfileMail{Lang: "pt-BR", RejectSubject: "S", RejectBody: "B\n\n"}}
	m := profileMails(p, true, true, true)
	if m[2].Subject != "S" || m[2].Body != "B" || m[2].Builtin || m[2].Toggle != "" {
		t.Errorf("reject = %+v", m[2])
	}
	if !m[0].Builtin || m[0].Body != strings.TrimRight(strs("pt-BR")["mail_welcome_body"], "\n") || m[0].Toggle != "profiles.p.mail.welcome: true" {
		t.Errorf("welcome = %+v", m[0])
	}
}

// Every key used with t in the templates exists in every language.
func TestTranslationsHaveTheSameKeys(t *testing.T) {
	en := translations["en"]
	for lang, m := range translations {
		for k := range en {
			if _, ok := m[k]; !ok {
				t.Errorf("%s lacks %s", lang, k)
			}
		}
		for k := range m {
			if _, ok := en[k]; !ok {
				t.Errorf("en lacks %s (from %s)", k, lang)
			}
		}
	}
	for _, k := range []string{"status_new", "status_reviewing", "status_ready", "status_blocked", "status_awaiting", "status_escalated",
		"check_bot_signal", "check_disposable_email", "check_reason_given", "decision_approved", "decision_rejected", "decision_gone",
		"filter_new", "filter_reviewing", "filter_awaiting", "filter_escalated", "service_unavailable", "service_unauthorized"} {
		if en[k] == "" {
			t.Errorf("missing %s", k)
		}
	}
	for _, f := range flashes {
		if en["flash_"+f] == "" {
			t.Errorf("missing flash_%s", f)
		}
	}
}

// The discussion is split by round once there is more than one, and the current
// round shows even before anyone reviews in it.
func TestDiscussionSplitsRounds(t *testing.T) {
	r := requestView{Round: 2, Comments: []comment{
		{Round: 1, Author: "a", Kind: kindReview + "_approve", At: time.Now()},
		{Kind: kindSystem, Body: "conflict", At: time.Now()},
		{Round: 1, Kind: kindInfoAnswer, Body: "answer", At: time.Now()},
	}}
	rs := r.Rounds()
	if len(rs) != 2 || rs[0].N != 1 || len(rs[0].Comments) != 3 || rs[0].Current || rs[1].N != 2 || !rs[1].Current || len(rs[1].Comments) != 0 {
		t.Fatalf("rounds = %+v", rs)
	}
	if one := (requestView{Round: 1, Comments: r.Comments[:1]}).Rounds(); len(one) != 1 || !one[0].Current {
		t.Fatalf("single round = %+v", one)
	}

	tmpl, err := parseTemplates(nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, lang := range supportedLangs {
		v := viewData{T: strs(lang), Lang: lang, Version: "test", Domain: "aprova.example", Acct: "ana", Role: "Sábios", CSRF: "c", Req: r}
		var b bytes.Buffer
		if err := tmpl.ExecuteTemplate(&b, "request.html", v); err != nil {
			t.Fatal(err)
		}
		out := b.String()
		for _, want := range []string{v.T["round_closed"], v.T["round_current"], v.T["round_started"], v.T["round_empty"]} {
			if !strings.Contains(out, template.HTMLEscapeString(want)) {
				t.Errorf("%s: missing %q", lang, want)
			}
		}
	}
}

// Every check name (core and modules) and every bot-signal detail has its
// texts in every language: a missing key renders the raw id and nothing fails.
func TestEveryCheckAndDetailHasTexts(t *testing.T) {
	names := slices.Clone(coreChecks)
	mods, _ := filepath.Glob("../modules/*/*.go")
	for _, f := range mods {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		src, _ := os.ReadFile(f)
		for _, m := range regexp.MustCompile(`Check\{\{?Name: "([a-z_]+)"`).FindAllSubmatch(src, -1) {
			names = append(names, string(m[1]))
		}
	}
	src, err := os.ReadFile("checks.go")
	if err != nil {
		t.Fatal(err)
	}
	details := regexp.MustCompile(`return true, "([a-z_]+)"`).FindAllSubmatch(src, -1)
	if len(names) <= len(coreChecks) || len(details) == 0 {
		t.Fatalf("found no module checks or no details: %v %d", names, len(details))
	}
	var keys []string
	for _, n := range names {
		keys = append(keys, "check_"+n, "checked_"+n)
	}
	for _, d := range details {
		keys = append(keys, "detail_"+string(d[1]))
	}
	for _, lang := range supportedLangs {
		for _, k := range keys {
			if strs(lang)[k] == "" {
				t.Errorf("%s lacks %s", lang, k)
			}
		}
	}
}

// The pages follow the bolha.io look (open/base/ui VISUAL.md): family, brand bubble,
// hero kicker, the key word in the accent and the standard footer; no web fonts.
func TestPagesFollowTheLook(t *testing.T) {
	tmpl, err := parseTemplates(nil)
	if err != nil {
		t.Fatal(err)
	}
	v := viewData{T: strs("pt-BR"), Lang: "pt-BR", Version: "test", Domain: "aprova.example"}
	var b bytes.Buffer
	if err := tmpl.ExecuteTemplate(&b, "index.html", v); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`data-family="bolha"`, `class="bubble"`, `class="kicker"`, `<em>`, `/assets/style.css`, `bolha.io</a>`} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("index: missing %s", want)
		}
	}
	for _, gone := range []string{"assets/artefatos.css"} {
		if _, err := os.Stat(gone); err == nil {
			t.Errorf("%s is back: the look uses style.css (and its synced Ubuntu fonts)", gone)
		}
	}
}
