package core

import (
	"context"
	"html/template"
	"unicode"
	"unicode/utf8"

	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"gitlab.gutocarvalho.net/open/base/goweb/apidocs"
	"gitlab.gutocarvalho.net/open/base/goweb/auth"
	"io"
	"log"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	sessionCookie = "__Host-aprova"
	stateCookie   = "__Host-aprova-state"
	stateTTL      = 10 * time.Minute
	sessionTTL    = 8 * time.Hour
	roleRecheck   = time.Minute
)

func (s *Server) setCookie(w http.ResponseWriter, name, value string, ttl time.Duration) {
	http.SetCookie(w, &http.Cookie{Name: name, Value: value, Path: "/", MaxAge: int(ttl.Seconds()),
		HttpOnly: true, Secure: true, SameSite: http.SameSiteLaxMode})
}

func (s *Server) clearCookie(w http.ResponseWriter, name string) {
	s.setCookie(w, name, "", -time.Second)
}

// scope is what sign-in on si asks for: the admin scopes only where an auth:
// moderator service lives (the moderator's own token approves there), else just
// profile, which reads the account and its role (verify_credentials).
func (s *Server) scope(si *SignIn) string {
	if s.cfg.moderatorScopes(si) {
		return "profile admin:read:accounts admin:write:accounts"
	}
	return "profile"
}

// loginState is sealed in a cookie for the trip to the instance and back. Instance
// (the host) says where the sign-in started: the callback takes it from here only,
// never from the query, so nobody can switch instances in the middle.
type loginState struct {
	State    string    `json:"s"`
	Verifier string    `json:"v"`
	Instance string    `json:"i"`
	Expires  time.Time `json:"e"`
}

// handleLogin starts the sign-in on the primary instance, or on the sign-in
// instance named by ?instance=<host> (only one the config lists).
func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	si := s.cfg.signIns[0]
	if h := r.URL.Query().Get("instance"); h != "" {
		if si = s.cfg.signInByHost(h); si == nil {
			s.renderError(w, r, http.StatusBadRequest, "no_instance")
			return
		}
	}
	st := loginState{State: randomToken(), Verifier: randomToken(), Instance: si.host, Expires: time.Now().Add(stateTTL)}
	raw, _ := json.Marshal(st)
	s.setCookie(w, stateCookie, base64.RawURLEncoding.EncodeToString(s.stateBox.seal(raw, []byte("state"))), stateTTL)
	challenge := sha256.Sum256([]byte(st.Verifier))
	q := url.Values{
		"response_type":         {"code"},
		"client_id":             {si.clientID},
		"redirect_uri":          {s.cfg.BaseURL + "/auth/callback"},
		"scope":                 {s.scope(si)},
		"state":                 {st.State},
		"code_challenge":        {base64.RawURLEncoding.EncodeToString(challenge[:])},
		"code_challenge_method": {"S256"},
	}
	http.Redirect(w, r, si.URL+"/oauth/authorize?"+q.Encode(), http.StatusFound)
}

// handleCallback is the one redirect URI of every sign-in instance: the sealed state
// says which instance the code is from.
func (s *Server) handleCallback(w http.ResponseWriter, r *http.Request) {
	c, err := r.Cookie(stateCookie)
	if err != nil {
		s.renderError(w, r, http.StatusBadRequest, "expired")
		return
	}
	s.clearCookie(w, stateCookie)
	var st loginState
	sealed, err := base64.RawURLEncoding.DecodeString(c.Value)
	if err == nil {
		var plain []byte
		if plain, err = s.stateBox.open(sealed, []byte("state")); err == nil {
			err = json.Unmarshal(plain, &st)
		}
	}
	q := r.URL.Query()
	if err != nil || time.Now().After(st.Expires) || subtle.ConstantTimeCompare([]byte(q.Get("state")), []byte(st.State)) != 1 {
		s.renderError(w, r, http.StatusBadRequest, "expired")
		return
	}
	si := s.cfg.signInByHost(st.Instance)
	if si == nil || st.Instance == "" {
		s.renderError(w, r, http.StatusBadRequest, "expired") // the instance left the config meanwhile
		return
	}
	// RFC 9207: an instance that names itself as the issuer must be the one the sign-in
	// started on (a code from another instance is not exchanged here).
	if iss := q.Get("iss"); iss != "" {
		if u, err := url.Parse(iss); err != nil || !strings.EqualFold(u.Host, si.host) {
			s.renderError(w, r, http.StatusBadRequest, "expired")
			return
		}
	}
	if q.Get("code") == "" {
		s.renderError(w, r, http.StatusForbidden, "denied")
		return
	}
	token, err := s.exchange(r.Context(), si, q.Get("code"), st.Verifier)
	if err != nil {
		log.Printf("token exchange %s: %v", si.host, err)
		s.renderError(w, r, http.StatusBadGateway, "instance")
		return
	}
	who, err := s.whoami(r.Context(), si, token)
	if err != nil {
		log.Printf("verify_credentials %s: %v", si.host, err)
		s.revokeLater(si, token)
		s.renderError(w, r, http.StatusBadGateway, "instance")
		return
	}
	role := roleKey(si.key, who.Role)
	if len(s.visibleProfiles(role)) == 0 {
		s.revokeLater(si, token)
		s.renderError(w, r, http.StatusForbidden, "role")
		return
	}
	acct := who.Username
	if si.key != "" {
		acct += "@" + si.host // shown with votes, comments and the log: never mistaken for a primary account
	}
	id := randomToken()
	sess := session{IDHash: hashID(id), Who: ident{Inst: si.key, ID: who.ID}, Acct: acct, Role: role, RoleChecked: time.Now(),
		Token: token, TokenHash: hashID(token), CSRF: randomToken(), Expires: time.Now().Add(sessionTTL)}
	if err := s.db.createSession(r.Context(), s.tokenBox, sess); err != nil {
		log.Printf("session: %v", err)
		s.revokeLater(si, token)
		s.renderError(w, r, http.StatusServiceUnavailable, "unavailable")
		return
	}
	s.setCookie(w, sessionCookie, id, sessionTTL)
	http.Redirect(w, r, "/queue", http.StatusFound)
}

func (s *Server) exchange(ctx context.Context, si *SignIn, code, verifier string) (string, error) {
	form := url.Values{
		"grant_type": {"authorization_code"}, "code": {code}, "client_id": {si.clientID}, "client_secret": {si.clientSecret},
		"redirect_uri": {s.cfg.BaseURL + "/auth/callback"}, "code_verifier": {verifier}, "scope": {s.scope(si)},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, si.URL+"/oauth/token", strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := s.client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("status %d", resp.StatusCode)
	}
	var out struct {
		AccessToken string `json:"access_token"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&out); err != nil {
		return "", err
	}
	if out.AccessToken == "" {
		return "", errors.New("empty access token")
	}
	return out.AccessToken, nil
}

// whoami is the account as its instance reports it; Role is the role's name there
// (roleKey makes it a key).
type whoami struct {
	ID       string
	Username string
	Role     string
}

var errRevoked = errors.New("token revoked")

func (s *Server) whoami(ctx context.Context, si *SignIn, token string) (whoami, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, si.URL+"/api/v1/accounts/verify_credentials", nil)
	if err != nil {
		return whoami{}, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := s.client.Do(req)
	if err != nil {
		return whoami{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return whoami{}, errRevoked
	}
	if resp.StatusCode != http.StatusOK {
		return whoami{}, fmt.Errorf("status %d", resp.StatusCode)
	}
	var out struct {
		ID       string `json:"id"`
		Username string `json:"username"`
		Role     *struct {
			Name string `json:"name"`
		} `json:"role"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&out); err != nil {
		return whoami{}, err
	}
	if out.ID == "" || out.Username == "" {
		return whoami{}, errors.New("empty account")
	}
	w := whoami{ID: out.ID, Username: out.Username}
	if out.Role != nil {
		w.Role = out.Role.Name
	}
	return w, nil
}

// revokeToken revokes a token on the instance that issued it, with that instance's app.
func (s *Server) revokeToken(si *SignIn, token string) error {
	form := url.Values{"client_id": {si.clientID}, "client_secret": {si.clientSecret}, "token": {token}}
	resp, err := s.client.PostForm(si.URL+"/oauth/revoke", form)
	if err != nil {
		return err
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("revoke: status %d", resp.StatusCode)
	}
	return nil
}

// revokeLater is for a token that never became a session.
func (s *Server) revokeLater(si *SignIn, token string) {
	if err := s.revokeToken(si, token); err != nil {
		log.Printf("revoke %s: %v", si.host, err)
	}
}

// current loads the session and re-reads the role from the instance when it is
// older than a minute: losing a role there takes effect here right away.
func (s *Server) current(w http.ResponseWriter, r *http.Request) (session, bool, bool) {
	c, err := r.Cookie(sessionCookie)
	// An API token (aprova_...) must never authenticate a browser session: its
	// own row is keyed by hashID(apiTokenPrefix+id), and a bare id sent as the
	// cookie is refused here too, so it can't be replayed as a UI session.
	if err != nil || c.Value == "" || strings.HasPrefix(c.Value, apiTokenPrefix) {
		return session{}, false, false
	}
	sess, err := s.db.session(r.Context(), s.tokenBox, hashID(c.Value), kindWeb)
	if errors.Is(err, errNoSession) {
		s.clearCookie(w, sessionCookie)
		return session{}, false, false
	}
	if err != nil {
		log.Printf("session: %v", err)
		s.renderError(w, r, http.StatusServiceUnavailable, "unavailable")
		return session{}, false, true
	}
	sess, alive, err := s.recheck(r.Context(), sess)
	if err != nil {
		log.Printf("role check: %v", err)
		s.renderError(w, r, http.StatusBadGateway, "instance")
		return session{}, false, true
	}
	if !alive {
		s.clearCookie(w, sessionCookie)
		return session{}, false, false
	}
	return sess, true, false
}

// recheck re-reads the role from the person's own instance when it is older than a
// minute. alive is false, and the session ends, when the token or the role is gone,
// or the instance is no longer in the config.
func (s *Server) recheck(ctx context.Context, sess session) (session, bool, error) {
	if time.Since(sess.RoleChecked) <= roleRecheck {
		return sess, true, nil
	}
	si := s.cfg.signInByKey(sess.Who.Inst)
	if si == nil {
		s.db.expireSession(ctx, sess.IDHash)
		return session{}, false, nil
	}
	who, err := s.whoami(ctx, si, sess.Token)
	role := roleKey(si.key, who.Role)
	switch {
	case errors.Is(err, errRevoked) || err == nil && (who.ID != sess.Who.ID || len(s.visibleProfiles(role)) == 0):
		s.db.expireSession(ctx, sess.IDHash)
		return session{}, false, nil
	case err != nil:
		return session{}, false, err
	}
	sess.Role = role
	if err := s.db.updateRole(ctx, sess.IDHash, sess.Role); err != nil {
		log.Printf("session: %v", err)
	}
	return sess, true, nil
}

// apiTokenDays are the lifetimes a moderator may pick for an API token. The
// role is still checked against the instance every minute, so losing it, or
// revoking aprova under the instance's authorized apps, ends the token before
// then. Signing out of the instance's web pages does not: that ends the browser's
// own token there, not aprova's.
var apiTokenDays = []int{1, 7, 14, 30}

// handleAPIDocs is the API page (goweb apidocs, the same in every app), built from the
// embedded contract: public, so someone with a token reads the docs again. Signed in, it
// lists the person's API tokens; a POST (through action: CSRF, same site) makes one (a new
// session of the same account, with the same checks and the lifetime picked) or revokes one.
// The instance's token never leaves aprova.
func (s *Server) handleAPIDocs(w http.ResponseWriter, r *http.Request, sess session, signedIn bool) {
	v := s.view(r, sess, "api")
	t := v.T
	base := strings.TrimSuffix(s.cfg.BaseURL, "/")
	p, err := apidocs.Build(openapiDoc, apidocs.Options{App: "aprova", Kicker: t["kicker"], Lede: t["api_lede"],
		Warn: t["api_warn"], Rule: t["api_rule"], BaseURL: base, Lang: v.Lang,
		Scopes: []apidocs.Def{{Name: scopeRead, What: t["api_scope_read"]}, {Name: scopeAct, What: t["api_scope_act"], Title: t["api_scope_act_title"]}},
		Examples: []apidocs.Example{
			{Title: t["token_ex_queue"], Code: "TOKEN=aprova_…   # " + t["api_from_vault"] + "\nAPI=" + base + "/api/v1\ncurl -s -H \"Authorization: Bearer $TOKEN\" $API/queue"},
			{Title: t["token_ex_reject"], Code: "curl -s -X POST -H \"Authorization: Bearer $TOKEN\" -H \"Content-Type: application/json\" \\\n  -d '{\"verdict\": \"reject\", \"body\": \"" + t["token_ex_reason"] + "\"}' $API/requests/SERVICE/ID/review"},
		}})
	if err != nil {
		log.Printf("api-docs: %v", err)
		s.renderError(w, r, http.StatusInternalServerError, "unavailable")
		return
	}
	tv := auth.WebTokenView{SignedIn: signedIn, Allowed: signedIn, Days: apiTokenDays, Max: maxAPITokens, LoginURL: "/login"}
	// A token always reads; acting (requests:act) is an opt-in box. The list names it from here.
	tv.Choices = []auth.ScopeChoice{{Scope: scopeAct, Label: scopeAct, Note: t["api_scope_act"]}}
	// apidocs' token_scope speaks of organizations; aprova has a box instead. Texts is
	// goweb's shared map: change a copy.
	p.T = maps.Clone(p.T)
	p.T["token_scope"] = t["token_scope_bad"]
	if signedIn {
		tv.CSRF = template.HTML(`<input type="hidden" name="csrf" value="` + template.HTMLEscapeString(sess.CSRF) + `">`)
		if r.Method == http.MethodPost {
			switch r.PostFormValue("action") {
			case "create":
				s.makeAPIToken(r, sess, &tv)
			case "revoke":
				if err := s.db.revokeAPIToken(r.Context(), sess.Who, r.PostFormValue("id")); err != nil {
					log.Printf("api token revoke: %v", err)
					tv.Error = "token_failed"
				}
			}
		}
		mine, err := s.db.apiTokens(r.Context(), sess.Who)
		if err != nil {
			log.Printf("api tokens: %v", err)
			tv.Error = "token_failed"
		}
		for _, m := range mine {
			tv.Mine = append(tv.Mine, auth.Token{ID: m.ID, Name: m.Name, Created: m.Created, Expires: m.Expires, LastUsed: m.LastUsed,
				Scopes: append([]string{scopeRead}, slices.DeleteFunc(m.Scopes, func(sc string) bool { return sc == scopeRead })...)})
		}
	}
	if tv.New != "" {
		w.Header().Set("Cache-Control", "no-store")
	}
	p.Tokens = tv
	v.APIPage = p
	s.render(w, "apidocs_page.html", http.StatusOK, v)
}

func (s *Server) makeAPIToken(r *http.Request, sess session, tv *auth.WebTokenView) {
	name := strings.TrimSpace(r.PostFormValue("name"))
	days, err := strconv.Atoi(r.PostFormValue("days"))
	switch {
	case name == "" || utf8.RuneCountInString(name) > 60 || strings.ContainsFunc(name, unicode.IsControl):
		tv.Error = "token_name"
		return
	case err != nil || !slices.Contains(apiTokenDays, days):
		tv.Error = "token_days"
		return
	}
	scopes := []string{scopeRead}
	for _, sc := range r.PostForm["scope"] {
		if sc != scopeAct {
			tv.Error = "token_scope" // only the box the page offers
			return
		}
		if !slices.Contains(scopes, sc) {
			scopes = append(scopes, sc)
		}
	}
	if mine, err := s.db.apiTokens(r.Context(), sess.Who); err != nil {
		tv.Error = "token_failed"
		return
	} else if len(mine) >= maxAPITokens {
		tv.Error = "token_max"
		return
	}
	id := randomToken()
	// Keyed by the prefixed token, so the browser-cookie path (hashID of the raw
	// cookie value) can never resolve to an API session and mint more tokens.
	tok := session{IDHash: hashID(apiTokenPrefix + id), Who: sess.Who, Acct: sess.Acct, Role: sess.Role, RoleChecked: sess.RoleChecked,
		Token: sess.Token, TokenHash: sess.TokenHash, CSRF: randomToken(), Expires: time.Now().Add(time.Duration(days) * 24 * time.Hour),
		Kind: kindAPI, Name: name, Scopes: scopes}
	if err := s.db.createSession(r.Context(), s.tokenBox, tok); err != nil {
		log.Printf("api token: %v", err)
		tv.Error = "token_failed"
		return
	}
	log.Printf("api token made by %s: %s %q %dd %s", sess.Acct, tok.IDHash[:16], name, days, strings.Join(scopes, ","))
	tv.New = apiTokenPrefix + id
	tv.NewToken = auth.Token{ID: tok.IDHash[:16], Name: name, Created: time.Now(), Expires: tok.Expires, Scopes: scopes}
}

// API tokens carry a prefix, so a Mastodon token sent by mistake is told apart.
const apiTokenPrefix = "aprova_"

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request, sess session) {
	if err := s.db.expireSession(r.Context(), sess.IDHash); err != nil {
		log.Printf("logout: %v", err)
	}
	s.sweep(r.Context())
	s.clearCookie(w, sessionCookie)
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (s *Server) sweep(ctx context.Context) {
	revoke := func(inst, token string) error {
		si := s.cfg.signInByKey(inst)
		if si == nil {
			return nil // the instance left the config: nothing to revoke it with, so just forget the session
		}
		return s.revokeToken(si, token)
	}
	if err := s.db.finishSessions(ctx, s.tokenBox, revoke); err != nil {
		log.Printf("sweep: %v", err)
	}
	// Questions and handled messages are only needed while answers may come.
	if _, err := s.db.pool.Exec(ctx, `DELETE FROM asked WHERE at < now() - interval '180 days'`); err != nil {
		log.Printf("sweep asked: %v", err)
	}
	if _, err := s.db.pool.Exec(ctx, `DELETE FROM inbound WHERE at < now() - interval '180 days'`); err != nil {
		log.Printf("sweep inbound: %v", err)
	}
}
