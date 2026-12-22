package core

import (
	"net/http"
	"strings"
	"sync"
)

// welcomeRun keeps one welcome pass at a time started from the queue page.
var welcomeRun sync.Mutex

// ruleView is how one profile decides, as the "how it works" page shows it.
// Everything comes from the running config, so the page never drifts from it.
type ruleView struct {
	ID           string // profile id, the tab's ?profile=
	Name         string
	Services     []string
	Approve      []string
	EscalateTo   []string
	Quorum       int
	RejectQuorum int
	Escalate     bool // on_conflict: escalate (else block)
	Reset        bool
	Checks       []string
	Welcome      bool
	AutoBounce   bool
	StaleDays    int
	Unanswered   int      // review.reject_unanswered_hours (0 = off)
	NoAutoAct    []string // services aprova can't act on alone, so the deadline skips them
	RejectMail   bool
	ApproveMail  bool
	AppWelcome   []string // services whose app e-mails the person on approval
	NoWelcome    []string // services where approval sends nothing
	Mails        []mailView
}

// mailView is one e-mail the applicant can get, as the template in the config
// (or the built-in one) reads, with the key that changes it.
type mailView struct {
	Kind       string // welcome, approve, reject
	On         bool
	Toggle     string // the key that turns it on, when there is one
	Subject    string
	Body       string
	SubjectKey string
	BodyKey    string
	Builtin    bool // the config leaves it empty: aprova's own text
}

// profileMails lists, in the order a person meets them, the e-mails of a profile.
func profileMails(p *Profile, welcome, approve, reject bool) []mailView {
	t := strs(p.Mail.Lang)
	key := "profiles." + p.id + ".mail."
	mk := func(kind string, on bool, toggle, subject, body string) mailView {
		m := mailView{Kind: kind, On: on, Subject: subject, Body: body, SubjectKey: key + kind + "_subject", BodyKey: key + kind + "_body"}
		if toggle != "" {
			m.Toggle = key + toggle + ": true"
		}
		if m.Subject == "" {
			m.Subject, m.Builtin = t["mail_"+kind+"_subject"], true
		}
		if m.Body == "" {
			m.Body, m.Builtin = t["mail_"+kind+"_body"], true
		}
		m.Subject, m.Body = strings.TrimSpace(m.Subject), strings.TrimRight(m.Body, "\n")
		return m
	}
	return []mailView{
		mk("welcome", welcome, "welcome", p.Mail.WelcomeSubject, p.Mail.WelcomeBody),
		mk("approve", approve, "approve", p.Mail.ApproveSubject, p.Mail.ApproveBody),
		mk("reject", reject, "", p.Mail.RejectSubject, p.Mail.RejectBody),
	}
}

func (s *Server) handleRules(w http.ResponseWriter, r *http.Request, sess session) {
	v := s.view(r, sess, "rules")
	for _, p := range s.visibleProfiles(sess.Role) {
		rv := ruleView{ID: p.id, Name: p.Name, Approve: p.Approve, EscalateTo: p.EscalateTo, Quorum: p.Review.Quorum,
			RejectQuorum: p.Review.Quorum, Escalate: p.Review.OnConflict == "escalate", Reset: *p.Review.ResetOnNewInfo,
			Checks: p.Review.RequiredChecks, Welcome: p.Mail.Welcome && s.mailer != nil,
			AutoBounce: s.cfg.AutoRejectOnBounce, StaleDays: s.cfg.Checks.InfoStaleDays,
			RejectMail: s.mailer != nil && p.Mail.From != "", ApproveMail: p.Mail.Approve && s.mailer != nil && p.Mail.From != "",
			Unanswered: p.Review.RejectUnansweredHours}
		rv.Mails = profileMails(p, rv.Welcome, rv.ApproveMail, rv.RejectMail)
		if rv.Name == "" {
			rv.Name = p.id
		}
		for _, sid := range p.Services {
			svc := s.services[sid]
			rv.Services = append(rv.Services, svc.cfg.Name)
			if _, ok := svc.systemSession(); !ok && rv.Unanswered > 0 {
				rv.NoAutoAct = append(rv.NoAutoAct, svc.cfg.Name)
			}
			if svc.mod.Caps().SendsWelcome {
				rv.AppWelcome = append(rv.AppWelcome, svc.cfg.Name)
			} else {
				rv.NoWelcome = append(rv.NoWelcome, svc.cfg.Name)
			}
		}
		v.Rules = append(v.Rules, rv)
	}
	// One tab per profile: ?profile=<id> picks it; a missing or unknown one (or one
	// this role can't see, which is never in v.Rules) falls back to the first.
	if len(v.Rules) > 0 {
		v.Selected = v.Rules[0].ID
		for _, rv := range v.Rules {
			if rv.ID == r.URL.Query().Get("profile") {
				v.Selected = rv.ID
			}
		}
	}
	v.ConfigSource = s.liveCfg().configSource
	if v.ConfigSource == "" { // ParseConfig without a file (tests, embedding)
		v.ConfigSource = "APROVA_CONFIG"
	}
	if strings.HasPrefix(v.ConfigSource, "https://") {
		v.ConfigSourceURL = v.ConfigSource
	}
	s.render(w, "rules.html", http.StatusOK, v)
}
