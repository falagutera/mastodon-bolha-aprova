package core

import (
	"context"
	"crypto/subtle"
	"embed"
	"errors"
	"fmt"
	gapi "gitlab.gutocarvalho.net/open/base/goweb/api"
	"gitlab.gutocarvalho.net/open/base/goweb/apidocs"
	"html/template"
	"io/fs"
	"log"
	"net"
	"net/http"
	"net/url"
	"runtime/debug"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"gitlab.gutocarvalho.net/open/base/goweb/lookup"
	"gitlab.gutocarvalho.net/open/base/goweb/metrics"
	"gitlab.gutocarvalho.net/open/base/goweb/probe"
	"gitlab.gutocarvalho.net/open/bolha/aprova/internal/relnotes"
	"gitlab.gutocarvalho.net/open/bolha/aprova/module"
)

//go:embed templates/*.html
var templateFS embed.FS

//go:embed assets
var assetFS embed.FS

// Version is set by main.
var Version = "dev"

// Releases feed the release notes page; main sets them from CHANGELOG.md.
var Releases []relnotes.Release

type service struct {
	id      string
	cfg     *ServiceConfig
	mod     module.Module
	profile *Profile
}

type Server struct {
	probes    *probe.Probes // /livez, /readyz and the stop
	apiRouter *gapi.Router  // the API's routes, for the contract test
	cfg       *Config
	db        *store
	tmpl      *template.Template
	client    *http.Client
	services  map[string]*service
	order     []string // service ids, sorted
	tokenBox  *box
	stateBox  *box
	checks    *checker
	lookups   *lookup.Client
	mailer    Mailer
	inbox     Inbox
	bounce    Inbox // the sender mailbox, read for delivery-status notifications
	mm        *mattermost
	now       func() time.Time // for tests; nil means time.Now
	signIn    *rateLimit       // /login and /auth/callback, per client IP
	file      *ConfigFile      // aprova.yaml while running; nil in tests built from ParseConfig
	live      atomic.Pointer[liveSettings]
}

// Options lets tests swap what reaches the outside.
type Options struct {
	Client *http.Client
	Mailer Mailer
	// Inbox replaces the IMAP mailbox, for tests.
	Inbox Inbox
	// Bounce replaces the sender mailbox read for bounces, for tests.
	Bounce Inbox
	MX     func(ctx context.Context, domain string) ([]*net.MX, error)
	// Now replaces the clock, for tests.
	Now func() time.Time
	// HIBPURL and XONURL replace the breach providers' base URLs, for tests.
	HIBPURL, XONURL string
	// ConfigFile is the file cfg came from (OpenConfigFile): New uses its database, and Run
	// reads the file again.
	ConfigFile *ConfigFile
}

// New builds the server: it opens the database and every enabled service.
func New(ctx context.Context, cfg *Config, opt Options) (*Server, error) {
	client := opt.Client
	if client == nil {
		client = &http.Client{Timeout: 15 * time.Second}
	}
	client = routed(client, cfg.routes)
	tokenBox, err := newBox(cfg.EncryptionKey, "session-token")
	if err != nil {
		return nil, err
	}
	stateBox, _ := newBox(cfg.EncryptionKey, "login-state")
	var db *store
	if opt.ConfigFile != nil && opt.ConfigFile.db != nil {
		db = opt.ConfigFile.db
	} else if db, err = openStore(ctx, cfg); err != nil {
		return nil, err
	}
	tmpl, err := parseTemplates(cfg.loc)
	if err != nil {
		return nil, err
	}
	s := &Server{cfg: cfg, db: db, tmpl: tmpl, client: client, services: map[string]*service{}, tokenBox: tokenBox, stateBox: stateBox,
		checks: newChecker(cfg.Checks), mailer: opt.Mailer, mm: &mattermost{client: client}, now: opt.Now,
		signIn: newRateLimit(signInBurst, signInEvery, opt.Now), file: opt.ConfigFile}
	s.probes = probe.New()
	s.probes.Check("database", db.pool.Ping)
	if opt.MX != nil {
		s.checks.lookupMX = opt.MX
	}
	s.lookups = lookup.New(cfg.Lookups.Config, client, "aprova/"+Version+" (+https://gitlab.gutocarvalho.net/open/bolha/aprova)")
	if opt.HIBPURL != "" {
		s.lookups.HIBPURL = opt.HIBPURL
	}
	if opt.XONURL != "" {
		s.lookups.XONURL = opt.XONURL
	}
	keyEnv := map[string]string{lookup.HIBP: cfg.file.envName("APROVA_HIBP_KEY"), lookup.AbuseIPDB: cfg.file.envName("APROVA_ABUSEIPDB_KEY"),
		lookup.CleanTalk: cfg.file.envName("APROVA_CLEANTALK_KEY")}
	for _, p := range s.lookups.Off() {
		log.Printf("lookups: %s is listed but %s is empty; asking the others only", p, keyEnv[p])
	}
	s.inbox = opt.Inbox
	if s.inbox == nil && cfg.IMAPHost != "" {
		s.inbox = &imapInbox{host: cfg.IMAPHost, port: cfg.IMAPPort, user: cfg.IMAPUser, pass: cfg.IMAPPass}
	}
	// Bounces return to the sender account (SMTP user), a different mailbox from
	// the reply-to. Read it over IMAPS with the SMTP credentials (one account on
	// the mail host). Skip when it is the same mailbox as the replies: readReplies
	// would mark a bounce seen before readBounces could see it.
	s.bounce = opt.Bounce
	if s.bounce == nil && cfg.IMAPHost != "" && cfg.SMTPUser != "" && cfg.SMTPUser != cfg.IMAPUser {
		s.bounce = &imapInbox{host: cfg.IMAPHost, port: cfg.IMAPPort, user: cfg.SMTPUser, pass: cfg.SMTPPass}
	}
	if s.mailer == nil && cfg.SMTPEnabled() {
		s.mailer = &smtpMailer{host: cfg.SMTPHost, port: cfg.SMTPPort, user: cfg.SMTPUser, pass: cfg.SMTPPass, mode: cfg.SMTPTLS}
	}
	for id, sc := range cfg.Services {
		f, _ := module.Lookup(sc.Module)
		m, err := f(module.Config{URL: sc.URL, Auth: sc.Auth, Token: sc.token, Client: client})
		if err != nil {
			return nil, fmt.Errorf("service %s: %w", id, err)
		}
		if sc.Auth == "moderator" && !m.Caps().ModeratorAuth {
			return nil, fmt.Errorf("service %s: module %s can't use auth moderator", id, sc.Module)
		}
		s.services[id] = &service{id: id, cfg: sc, mod: m, profile: cfg.Profiles[cfg.serviceProfile[id]]}
		s.order = append(s.order, id)
	}
	sort.Strings(s.order)
	return s, nil
}

// Serve answers on hs until ctx ends, then finishes the requests in flight (goweb probe).
func (s *Server) Serve(ctx context.Context, hs *http.Server) error { return s.probes.Serve(ctx, hs) }

// Metrics is what the metrics.listen listener shows: the requests by route, never by path, and
// whether the database answers. No service, person or request is ever in a label.
func (s *Server) Metrics() *metrics.Registry {
	m := metrics.New("aprova", Version)
	m.Health(s.health)
	return m
}

// Close releases the database.
func (s *Server) Close() { s.db.pool.Close() }

// Run starts the background work: session sweep and digests, and reading aprova.yaml again.
func (s *Server) Run(ctx context.Context) {
	if s.file != nil {
		go s.watchConfig(ctx)
	}
	go func() {
		t := time.NewTicker(time.Minute)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				s.background(ctx, "sweep", s.sweep)
				s.background(ctx, "replies", s.readReplies)
				s.background(ctx, "bounces", s.readBounces)
				s.background(ctx, "welcome", s.welcomeAll)
				s.background(ctx, "unanswered", s.rejectUnanswered)
			}
		}
	}()
	go func() {
		t := time.NewTicker(10 * time.Minute)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				s.background(ctx, "digest", s.Digest)
			}
		}
	}()
}

// background runs one piece of the tickers' work. A panic in it is logged with its stack
// and the work is tried again at the next tick; it never takes the process down, and one
// piece failing does not skip the others.
func (s *Server) background(ctx context.Context, name string, fn func(context.Context)) {
	defer func() {
		if v := recover(); v != nil {
			log.Printf("panic in %s: %v\n%s", name, v, debug.Stack())
		}
	}()
	fn(ctx)
}

func parseTemplates(loc *time.Location) (*template.Template, error) {
	if loc == nil {
		loc = time.UTC
	}
	t, err := template.New("").Funcs(template.FuncMap{
		"when": func(t time.Time) string { return t.In(loc).Format("2006-01-02 15:04") },
		"zone": func() string { return loc.String() },
		"ago": func(m map[string]string, t time.Time) string {
			d := time.Since(t)
			switch {
			case t.IsZero():
				return ""
			case d < time.Minute:
				return m["ago_now"]
			case d < time.Hour:
				return fmt.Sprintf(m["ago_min"], int(d.Minutes()))
			case d < 48*time.Hour:
				return fmt.Sprintf(m["ago_h"], int(d.Hours()))
			}
			return fmt.Sprintf(m["ago_d"], int(d.Hours()/24))
		},
		"failed": func(cs []module.Check) []module.Check {
			return slices.DeleteFunc(slices.Clone(cs), func(c module.Check) bool { return c.OK })
		},
		"passed": func(cs []module.Check) []module.Check {
			return slices.DeleteFunc(slices.Clone(cs), func(c module.Check) bool { return !c.OK })
		},
		"join": func(xs []string) string { return strings.Join(xs, ", ") },
		"tf":   func(m map[string]string, key string, args ...any) string { return fmt.Sprintf(m[key], args...) },
		"t": func(m map[string]string, key string) string {
			if v, ok := m[key]; ok {
				return v
			}
			return key
		},
	}).Funcs(apidocs.Funcs).ParseFS(templateFS, "templates/*.html")
	if err != nil {
		return nil, err
	}
	return t.Parse(apidocs.Template) // the API page shared by every app (goweb apidocs)
}

func (s *Server) visibleProfiles(role string) []*Profile {
	var out []*Profile
	for _, id := range sortedKeys(s.cfg.Profiles) {
		if p := s.cfg.Profiles[id]; p.canView(role) {
			out = append(out, p)
		}
	}
	return out
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// systemSession is how aprova acts on its own (no moderator behind it): auth
// token services use their configured token; auth moderator ones only with
// act_token_env. ok is false when aprova can't act alone on the service.
func (svc *service) systemSession() (session, bool) {
	switch {
	case svc.cfg.Auth == "token":
		return session{}, true
	case svc.cfg.actToken != "":
		return session{Token: svc.cfg.actToken}, true
	}
	return session{}, false
}

// actorFor is who acts on the app. An auth: moderator service gets the person's own
// token only when they signed in on that service's instance: a token never goes to
// another instance (the config already keeps others out of its profile; this holds
// whatever slips by, and the module refuses an empty token).
func actorFor(sess session, svc *service) module.Actor {
	a := module.Actor{AccountID: sess.Who.ID, Acct: sess.Acct}
	if svc.cfg.Auth == "moderator" && svc.cfg.signIn != nil && sess.Who.Inst == svc.cfg.signIn.key {
		a.Token = sess.Token
	}
	return a
}

// ---- handlers plumbing

type authed func(http.ResponseWriter, *http.Request, session)

func sameSite(r *http.Request) bool {
	site := r.Header.Get("Sec-Fetch-Site")
	return site == "" || site == "same-origin"
}

func (s *Server) page(next authed) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		sess, ok, failed := s.current(w, r)
		if failed {
			return
		}
		if !ok {
			http.Redirect(w, r, "/", http.StatusFound)
			return
		}
		next(w, r, sess)
	}
}

func (s *Server) action(next authed) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !sameSite(r) {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		sess, ok, failed := s.current(w, r)
		if failed {
			return
		}
		if !ok {
			http.Redirect(w, r, "/", http.StatusSeeOther)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
		if err := r.ParseForm(); err != nil || subtle.ConstantTimeCompare([]byte(sess.CSRF), []byte(r.PostForm.Get("csrf"))) != 1 {
			s.renderError(w, r, http.StatusForbidden, "expired")
			return
		}
		next(w, r, sess)
	}
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	s.probes.Register(mux)                       // /livez and /readyz
	mux.Handle("GET /healthz", s.probes.Ready()) // docker's healthcheck and Uptime Kuma, which must notice the database
	mux.HandleFunc("GET /robots.txt", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, "User-agent: *\nDisallow: /\n")
	})
	assets, _ := fs.Sub(assetFS, "assets")
	mux.Handle("GET /assets/", http.StripPrefix("/assets/", http.FileServerFS(assets)))
	mux.HandleFunc("GET /{$}", s.handleIndex)
	mux.HandleFunc("GET /login", s.limitSignIn(s.handleLogin))
	mux.HandleFunc("GET /auth/callback", s.limitSignIn(s.handleCallback))
	mux.HandleFunc("POST /logout", s.action(s.handleLogout))
	// the API page: public docs; signed in, the person's own tokens (auth.go handleAPIDocs)
	mux.HandleFunc("GET /api-docs", func(w http.ResponseWriter, r *http.Request) {
		sess, ok, failed := s.current(w, r)
		if failed {
			return
		}
		s.handleAPIDocs(w, r, sess, ok)
	})
	mux.HandleFunc("POST /api-docs", s.action(func(w http.ResponseWriter, r *http.Request, sess session) {
		s.handleAPIDocs(w, r, sess, true)
	}))
	apidocs.Register(mux)
	mux.HandleFunc("POST /api-token", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/api-docs", http.StatusSeeOther) // the old page, from bookmarks
	})
	mux.HandleFunc("POST /prefs", s.action(s.handlePrefs))
	mux.HandleFunc("GET /queue", s.page(s.handleQueue))
	mux.HandleFunc("GET /audit", s.page(s.handleAudit))
	mux.HandleFunc("GET /release-notes", s.page(s.handleNotes))
	mux.HandleFunc("GET /how-it-works", s.page(s.handleRules))
	mux.HandleFunc("GET /release-notes.json", func(w http.ResponseWriter, r *http.Request) {
		relnotes.JSONHandler("aprova", Version, Releases).ServeHTTP(w, r)
	})
	mux.HandleFunc("GET /r/{service}/{id}", s.page(s.handleRequest))
	for _, a := range actions {
		mux.HandleFunc("POST /r/{service}/{id}/"+a, s.action(s.handleAct(a)))
	}
	mux.HandleFunc("POST /r/{service}/{id}/edit", s.action(s.handleEdit))
	mux.HandleFunc("POST /bulk-reject", s.action(s.handleBulkReject))
	s.apiRouter = s.apiRoutes(mux)
	return s.recoverPanics(securityHeaders(mux))
}

// recoverPanics turns a panic in one request into a 500 for that request only and logs
// the stack: a page gets the translated error page, the API its standard "internal"
// error. The visitor never sees the panic text. It sits outside securityHeaders, which
// has set the headers on the response before the handler ran, so the 500 carries them.
func (s *Server) recoverPanics(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if v := recover(); v != nil {
				if v == http.ErrAbortHandler {
					panic(v)
				}
				log.Printf("panic: %s %s: %v\n%s", r.Method, r.URL.Path, v, debug.Stack())
				if strings.HasPrefix(r.URL.Path, "/api/") {
					apiError(w, http.StatusInternalServerError, "internal")
					return
				}
				s.renderError(w, r, http.StatusInternalServerError, "internal")
			}
		}()
		next.ServeHTTP(w, r)
	})
}

func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Cache-Control", "no-store")
		h.Set("X-Robots-Tag", "noindex, nofollow")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Cross-Origin-Opener-Policy", "same-origin")
		h.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=()")
		// script-src/connect-src 'self' exist only for the bolha-bar the edge injects (/__bolha/bar.js
		// and its services.json, same origin); the pages themselves carry no script.
		h.Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; connect-src 'self'; style-src 'self'; img-src 'self'; font-src 'self'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'")
		next.ServeHTTP(w, r)
	})
}

// ---- views

type viewData struct {
	T        map[string]string
	Lang     string
	Version  string
	Domain   string
	Acct     string
	Role     string
	CSRF     string
	Flash    string
	Error    string
	Nav      string
	Modules  []string
	TeamChat string
	Releases template.HTML
	Rules    []ruleView
	Selected string // the profile tab open on the rules page
	// Where the config is edited, shown with the applicant e-mails (rules page).
	ConfigSource, ConfigSourceURL string
	Message                       string
	Profiles                      []profileView
	Tabs                          []profileTab   // one button per profile the role sees (queue)
	Profile                       string         // the profile shown, "" for all
	Totals                        map[string]int // queue cards: pending per filter, over the profiles shown
	Filter                        string
	Req                           requestView
	Audit                         []auditEntry
	Pager                         pager // the page of the queue or the log shown
	Mail                          bool
	Filters                       []string
	DM                            bool         // this moderator is a recipient of the bot's messages
	SignIns                       []signInView // the sign-in buttons (index)
	DMOff                         bool
	// The API token page: the lifetimes to pick from, and when the token made expires.
	TokenDays    []int
	TokenExpires time.Time
	APIPage      apidocs.Page // /api-docs
}

var flashes = []string{"prefs", "approved", "rejected", "reviewed", "escalated", "deescalated", "answered", "commented", "asked", "gone", "already", "bulk", "mail_failed", "no_mail", "edited", "ask_failed"}

func (s *Server) view(r *http.Request, sess session, nav string) viewData {
	lang := language(r, s.liveCfg().lang)
	v := viewData{T: strs(lang), Lang: lang, Version: Version, Domain: hostOf(s.cfg.BaseURL), Acct: sess.Acct, Role: sess.Role,
		CSRF: sess.CSRF, Nav: nav, Modules: s.cfg.Enabled(), TeamChat: s.cfg.TeamChat, Mail: s.mailer != nil, Filters: filters}
	for i, si := range s.cfg.signIns {
		href := "/login"
		if i > 0 {
			href += "?instance=" + url.QueryEscape(si.host)
		}
		v.SignIns = append(v.SignIns, signInView{Name: si.Name, Href: href})
	}
	if k := r.URL.Query().Get("done"); slices.Contains(flashes, k) {
		v.Flash = v.T["flash_"+k]
	}
	if k := r.URL.Query().Get("error"); k != "" {
		v.Error = v.T["form_"+k]
	}
	return v
}

func hostOf(u string) string {
	return strings.TrimPrefix(strings.TrimPrefix(u, "https://"), "http://")
}

func (s *Server) render(w http.ResponseWriter, name string, status int, v viewData) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	if err := s.tmpl.ExecuteTemplate(w, name, v); err != nil {
		log.Printf("render %s: %v", name, err)
	}
}

func (s *Server) renderError(w http.ResponseWriter, r *http.Request, status int, key string) {
	v := s.view(r, session{}, "")
	v.Message = v.T["error_"+key]
	s.render(w, "error.html", status, v)
}

func (s *Server) handleIndex(w http.ResponseWriter, r *http.Request) {
	if q := r.URL.Query().Get("lang"); q != "" {
		setLanguage(w, q)
	}
	_, ok, failed := s.current(w, r)
	if failed {
		return
	}
	if ok {
		http.Redirect(w, r, "/queue", http.StatusFound)
		return
	}
	s.render(w, "index.html", http.StatusOK, s.view(r, session{}, ""))
}

// ---- queue

type itemView struct {
	Service       string    `json:"service"`
	ID            string    `json:"id"`
	Username      string    `json:"username"`
	Email         string    `json:"email"`
	Reason        string    `json:"reason"`
	Created       string    `json:"created"`
	CreatedAt     time.Time `json:"-"`
	Status        string    `json:"status"` // new, reviewing, ready, blocked, awaiting, escalated
	Approvals     int       `json:"approvals"`
	Rejects       int       `json:"rejects"`
	Needed        int       `json:"needed"`
	Stale         bool      `json:"stale"`
	Flags         []string  `json:"flags"` // failed checks
	Undeliverable bool      `json:"undeliverable"`
	CanBulk       bool      `json:"can_bulk"`
}

type serviceView struct {
	ID      string     `json:"id"`
	Name    string     `json:"name"`
	Color   int        `json:"-"` // palette slot, stable per service
	Error   string     `json:"error"`
	Items   []itemView `json:"items"`
	CanBulk bool       `json:"can_bulk"`
	// Total is the service's count of the list, whatever page Items holds.
	Total int `json:"total"`
}

type profileView struct {
	ID       string         `json:"id"`
	Name     string         `json:"name"`
	Services []serviceView  `json:"services"`
	Counts   map[string]int `json:"counts"`
}

// paletteSize matches the .svc-N classes in aprova.css.
const paletteSize = 6

// color gives each service a slot by its place in the configuration, so it keeps
// its color on every page.
func (s *Server) color(id string) int {
	if i := slices.Index(s.order, id); i >= 0 {
		return i % paletteSize
	}
	return 0
}

var filters = []string{"new", "reviewing", "awaiting", "escalated"}

type profileTab struct{ ID, Name string }

// signInView is one sign-in button: the instance's name and /login?instance=host.
type signInView struct{ Name, Href string }

// filterOf is the queue card a status counts under ("reviewing" also holds ready and objected).
func filterOf(status string) string {
	if status == "ready" || status == "blocked" {
		return "reviewing"
	}
	return status
}

func (s *Server) handleQueue(w http.ResponseWriter, r *http.Request, sess session) {
	v := s.view(r, sess, "queue")
	v.Filter = r.URL.Query().Get("f")
	if !slices.Contains(filters, v.Filter) {
		v.Filter = ""
	}
	date := v.T["date_format"]
	v.Totals = map[string]int{}
	visible := s.visibleProfiles(sess.Role)
	for _, p := range visible {
		v.Tabs = append(v.Tabs, profileTab{ID: p.id, Name: p.Name})
		if p.id == r.URL.Query().Get("p") {
			v.Profile = p.id
		}
	}
	for _, p := range visible {
		if v.Profile != "" && p.id != v.Profile {
			continue
		}
		pv := profileView{ID: p.id, Name: p.Name, Counts: map[string]int{}}
		var wg sync.WaitGroup
		svcs := make([]serviceView, len(p.Services))
		for i, sid := range p.Services {
			wg.Add(1)
			go func(i int, svc *service) {
				defer wg.Done()
				svcs[i] = s.serviceQueue(r.Context(), sess, svc, date)
			}(i, s.services[sid])
		}
		wg.Wait()
		for i := range svcs {
			all := svcs[i].Items
			svcs[i].Items = nil
			for _, it := range all {
				pv.Counts[it.Status]++
				v.Totals[filterOf(it.Status)]++
				v.Totals[""]++
				if v.Filter == "" || filterOf(it.Status) == v.Filter {
					svcs[i].Items = append(svcs[i].Items, it)
				}
			}
			svcs[i].Color = s.color(svcs[i].ID)
			pv.Services = append(pv.Services, svcs[i])
		}
		v.Profiles = append(v.Profiles, pv)
	}
	// One page of what the filter keeps; the cards and counts above are over all of it.
	v.Pager = newPager("/queue", url.Values{"p": {v.Profile}, "f": {v.Filter}}, pageParam(r), panelPageSize, queueTotal(v.Profiles))
	windowQueue(v.Profiles, v.Pager.offset, v.Pager.pageSize)
	if v.Pager.Page > 1 { // past the first page, only the services with requests on it
		for i := range v.Profiles {
			v.Profiles[i].Services = slices.DeleteFunc(v.Profiles[i].Services, func(sv serviceView) bool { return len(sv.Items) == 0 })
		}
	}
	// The bot writes to local accounts of the primary instance; someone signed in
	// elsewhere is never one of them, even with the same username.
	acct := strings.ToLower(sess.Acct)
	for _, p := range s.visibleProfiles(sess.Role) {
		if sess.Who.Inst != "" {
			break
		}
		if dg, esc := s.dmRecipients(r.Context(), p); slices.Contains(dg, acct) || slices.Contains(esc, acct) {
			v.DM = true
		}
	}
	if v.DM {
		off, err := s.db.dmOff(r.Context(), []string{acct})
		if err != nil {
			log.Printf("prefs: %v", err)
		}
		v.DMOff = off[acct]
	}
	s.render(w, "queue.html", http.StatusOK, v)
}

// handlePrefs turns the bot's direct messages off or on for the signed-in moderator.
func (s *Server) handlePrefs(w http.ResponseWriter, r *http.Request, sess session) {
	if sess.Who.Inst != "" {
		http.Redirect(w, r, "/queue", http.StatusSeeOther) // the bot only writes to primary accounts
		return
	}
	if err := s.db.setDMOff(r.Context(), sess.Acct, r.PostForm.Get("dm") == "off"); err != nil {
		log.Printf("prefs: %v", err)
		s.renderError(w, r, http.StatusServiceUnavailable, "unavailable")
		return
	}
	http.Redirect(w, r, "/queue?done=prefs", http.StatusSeeOther)
}

func (s *Server) serviceQueue(ctx context.Context, sess session, svc *service, date string) serviceView {
	sv := serviceView{ID: svc.id, Name: svc.cfg.Name, CanBulk: svc.profile.canBulkReject(sess.Role)}
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	reqs, err := svc.mod.Pending(ctx, actorFor(sess, svc))
	if err != nil {
		log.Printf("%s pending: %v", svc.id, err)
		sv.Error = "unavailable"
		if errors.Is(err, module.ErrUnauthorized) {
			sv.Error = "unauthorized"
		}
		return sv
	}
	// auth: moderator services without a digest token can only be listed with a
	// moderator's credentials, so new requests there are greeted from here.
	if svc.profile.Mail.Welcome && svc.cfg.digestToken == "" && welcomeRun.TryLock() {
		go func() {
			defer welcomeRun.Unlock()
			s.welcome(context.WithoutCancel(ctx), svc, reqs)
		}()
	}
	ids := make([]string, len(reqs))
	for i, q := range reqs {
		ids[i] = q.ID
	}
	states, err := s.db.states(ctx, svc.id, ids)
	if err != nil {
		log.Printf("%s states: %v", svc.id, err)
		sv.Error = "unavailable"
		return sv
	}
	rounds := map[string]int{}
	for _, id := range ids {
		rounds[id] = 1
		if st, ok := states[id]; ok {
			rounds[id] = st.Round
		}
	}
	counts, err := s.db.reviewCounts(ctx, svc.id, rounds)
	if err != nil {
		log.Printf("%s reviews: %v", svc.id, err)
		sv.Error = "unavailable"
		return sv
	}
	stale := time.Duration(s.cfg.Checks.InfoStaleDays) * 24 * time.Hour
	// Oldest first, the id breaking ties, so a page holds the same requests from one view to the next.
	sort.Slice(reqs, func(i, j int) bool {
		if !reqs[i].Created.Equal(reqs[j].Created) {
			return reqs[i].Created.Before(reqs[j].Created)
		}
		return reqs[i].ID < reqs[j].ID
	})
	for _, q := range reqs {
		st := states[q.ID]
		c := counts[q.ID]
		it := itemView{Service: svc.id, ID: q.ID, Username: q.Username, Email: q.Email, Reason: q.Reason, Created: q.Created.In(s.cfg.loc).Format(date), CreatedAt: q.Created,
			Approvals: c[0], Rejects: c[1], Needed: svc.profile.Review.Quorum}
		it.CanBulk = sv.CanBulk && svc.profile.canDecide(sess.Role, st.Escalated)
		it.Undeliverable = st.Undeliverable
		for _, chk := range s.checks.run(ctx, q, svc.mod.Caps().NoReason) {
			if !chk.OK {
				it.Flags = append(it.Flags, chk.Name)
			}
		}
		switch {
		case st.Escalated:
			it.Status = "escalated"
		case st.AwaitingSince != nil:
			it.Status = "awaiting"
			it.Stale = time.Since(*st.AwaitingSince) > stale
		case c[1] > 0:
			it.Status = "blocked"
		case c[0] >= it.Needed:
			it.Status = "ready"
		case c[0] > 0:
			it.Status = "reviewing"
		default:
			it.Status = "new"
		}
		sv.Items = append(sv.Items, it)
	}
	return sv
}

func (s *Server) handleAudit(w http.ResponseWriter, r *http.Request, sess session) {
	var ids []string
	for _, p := range s.visibleProfiles(sess.Role) {
		ids = append(ids, p.id)
	}
	v := s.view(r, sess, "audit")
	total, err := s.db.auditCount(r.Context(), ids)
	if err != nil {
		log.Printf("audit: %v", err)
		s.renderError(w, r, http.StatusServiceUnavailable, "unavailable")
		return
	}
	v.Pager = newPager("/audit", nil, pageParam(r), panelPageSize, total)
	list, err := s.db.auditLog(r.Context(), ids, v.Pager.pageSize, v.Pager.offset)
	if err != nil {
		log.Printf("audit: %v", err)
		s.renderError(w, r, http.StatusServiceUnavailable, "unavailable")
		return
	}
	v.Audit = list
	s.render(w, "audit.html", http.StatusOK, v)
}

func (s *Server) handleNotes(w http.ResponseWriter, r *http.Request, sess session) {
	v := s.view(r, sess, "notes")
	v.Releases = relnotes.HTML(Releases)
	s.render(w, "notes.html", http.StatusOK, v)
}
