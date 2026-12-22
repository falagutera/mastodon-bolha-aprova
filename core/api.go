package core

// The JSON API. The pages and the API share every rule: both end in act and
// buildRequest. API clients authenticate with an aprova token made on
// /api-docs (Authorization: Bearer aprova_...). It is a session of the
// moderator, with the same role checks, that always reads and acts only with
// requests:act; the instance's token never leaves aprova.

import (
	"context"
	"crypto/subtle"
	_ "embed"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"strings"
	"time"

	gapi "gitlab.gutocarvalho.net/open/base/goweb/api"
	"gitlab.gutocarvalho.net/open/bolha/aprova/module"
)

// The contract, served at /api/v1/openapi.json and held against the routes by
// TestAPISpecMatchesRoutes (goweb docs/api-standard.md).
//
//go:embed openapi.yaml
var openapiDoc []byte

// apiMessages: the standard error body is {"error": code, "message": text}. The codes are
// aprova's own and stay as they were (clients read them); the text is for people.
var apiMessages = map[string]string{
	"missing_token":    "send an aprova token: Authorization: Bearer aprova_...",
	"bad_token":        "the token is unknown, expired, or its owner lost the role",
	"unavailable":      "aprova's database or a service did not answer",
	"internal":         "something failed inside aprova; it is in the log",
	"instance":         "the instance did not answer the role check",
	"not_found":        "no such request, or not in a profile you see",
	"forbidden":        "your role, or this token's scopes, can't do that here (writes need requests:act)",
	"unauthorized":     "the service refused aprova's token",
	"bad_json":         "the body must be a JSON object with the fields in the document",
	"too_long":         "the text is too long",
	"bad_text":         "the text has control characters (only newline and tab) or is not UTF-8",
	"email":            "email: one address, up to 320 characters",
	"not_your_comment": "only the author edits a comment",
	"bad_parameter":    "limit is 1-200 and offset 0-1000000",
}

func (s *Server) apiSession(w http.ResponseWriter, r *http.Request) (session, bool) {
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	id, isOurs := strings.CutPrefix(token, apiTokenPrefix)
	if !ok || !isOurs || id == "" || len(id) > 128 {
		// Only aprova's own tokens: a Mastodon token from any other app must not work here.
		apiError(w, http.StatusUnauthorized, "missing_token")
		return session{}, false
	}
	sess, err := s.db.session(r.Context(), s.tokenBox, hashID(apiTokenPrefix+id), kindAPI)
	if errors.Is(err, errNoSession) {
		apiError(w, http.StatusUnauthorized, "bad_token")
		return session{}, false
	}
	if err != nil {
		log.Printf("api session: %v", err)
		apiError(w, http.StatusServiceUnavailable, "unavailable")
		return session{}, false
	}
	sess, alive, err := s.recheck(r.Context(), sess)
	if err != nil {
		log.Printf("api role check: %v", err)
		apiError(w, http.StatusBadGateway, "instance")
		return session{}, false
	}
	if !alive {
		apiError(w, http.StatusUnauthorized, "bad_token")
		return session{}, false
	}
	s.db.touchAPIToken(r.Context(), sess.IDHash) // "last use" on /api-docs
	return sess, true
}

func apiError(w http.ResponseWriter, status int, code string) {
	msg := apiMessages[code]
	if msg == "" {
		msg = strings.ReplaceAll(code, "_", " ") // a form error (reason_required...): its code says it
	}
	gapi.Error(w, status, code, msg)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func (s *Server) api(next authed) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		// Cookies never authenticate the API, so a browser can't be made to call it.
		if _, err := r.Cookie(sessionCookie); err == nil && r.Header.Get("Authorization") == "" {
			apiError(w, http.StatusUnauthorized, "missing_token")
			return
		}
		sess, ok := s.apiSession(w, r)
		if !ok {
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
		next(w, r, sess)
	}
}

// apiRouter: the routes on goweb's gapi.Router (unknown paths under /api/ answer a JSON 404 or
// 405, behind the token too), the public contract and the standard health.
func (s *Server) apiRoutes(mux *http.ServeMux) *gapi.Router {
	guard := func(h http.Handler) http.Handler {
		return s.api(func(w http.ResponseWriter, r *http.Request, _ session) { h.ServeHTTP(w, r) })
	}
	rt := gapi.NewRouter(mux, guard)
	if err := rt.ServeSpec(openapiDoc); err != nil {
		panic(err) // the embedded document is checked by the tests
	}
	// Every route other than GET changes something and needs requests:act; a read token gets
	// 403 before the handler runs. Decided by the method, so a new route can't forget it.
	handle := func(pattern string, h authed) {
		if method, _, _ := strings.Cut(pattern, " "); method != http.MethodGet {
			next := h
			h = func(w http.ResponseWriter, r *http.Request, sess session) {
				if !sess.can(scopeAct) {
					apiError(w, http.StatusForbidden, "forbidden")
					return
				}
				next(w, r, sess)
			}
		}
		rt.Handle(pattern, s.api(h))
	}
	handle("GET /health", func(w http.ResponseWriter, r *http.Request, _ session) { s.apiHealth(w, r) })
	handle("GET /me", func(w http.ResponseWriter, r *http.Request, sess session) {
		var ps []map[string]string
		for _, p := range s.visibleProfiles(sess.Role) {
			ps = append(ps, map[string]string{"id": p.id, "name": p.Name})
		}
		inst := ""
		if si := s.cfg.signInByKey(sess.Who.Inst); si != nil {
			inst = si.host
		}
		writeJSON(w, http.StatusOK, map[string]any{"version": Version, "acct": sess.Acct, "role": sess.Role, "instance": inst, "profiles": ps, "modules": s.cfg.Enabled()})
	})
	handle("GET /queue", func(w http.ResponseWriter, r *http.Request, sess session) {
		pg, ok := apiPage(w, r)
		if !ok {
			return
		}
		var out []profileView
		for _, p := range s.visibleProfiles(sess.Role) {
			pv := profileView{ID: p.id, Name: p.Name, Counts: map[string]int{}}
			for _, sid := range p.Services {
				sv := s.serviceQueue(r.Context(), sess, s.services[sid], time.RFC3339)
				for _, it := range sv.Items {
					pv.Counts[it.Status]++
				}
				pv.Services = append(pv.Services, sv)
			}
			out = append(out, pv)
		}
		// counts are over the whole queue; items hold one page of it, read in order
		// (profile, service, oldest first), and each service says its total.
		total := windowQueue(out, pg.Offset, pg.Limit)
		writeJSON(w, http.StatusOK, struct {
			Version string `json:"version"`
			gapi.List
			Profiles []profileView `json:"profiles"`
		}{Version, gapi.List{Total: total, Limit: pg.Limit, Offset: pg.Offset}, out})
	})
	// search finds pending requests by e-mail, for the help desk's link to aprova.
	handle("GET /search", func(w http.ResponseWriter, r *http.Request, sess session) {
		email := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("email")))
		if email == "" || !strings.Contains(email, "@") || len(email) > 320 {
			apiError(w, http.StatusBadRequest, "email")
			return
		}
		pg, ok := apiPage(w, r)
		if !ok {
			return
		}
		var found []itemView
		for _, p := range s.visibleProfiles(sess.Role) {
			for _, sid := range p.Services {
				for _, it := range s.serviceQueue(r.Context(), sess, s.services[sid], time.RFC3339).Items {
					if strings.EqualFold(it.Email, email) {
						found = append(found, it)
					}
				}
			}
		}
		page, l := gapi.Window(found, pg)
		writeJSON(w, http.StatusOK, struct {
			Version string `json:"version"`
			gapi.List
			Requests []itemView `json:"requests"`
		}{Version, l, page})
	})
	handle("GET /requests/{service}/{id}", func(w http.ResponseWriter, r *http.Request, sess session) {
		svc, ok := s.services[r.PathValue("service")]
		if !ok || !svc.profile.canView(sess.Role) {
			apiError(w, http.StatusNotFound, "not_found")
			return
		}
		rv, err := s.buildRequest(r.Context(), sess, svc, r.PathValue("id"), time.RFC3339)
		if s.apiFailed(w, err) {
			return
		}
		writeJSON(w, http.StatusOK, rv)
	})
	handle("POST /requests/{service}/{id}/{action}", func(w http.ResponseWriter, r *http.Request, sess session) {
		svc, ok := s.services[r.PathValue("service")]
		if !ok || !svc.profile.canView(sess.Role) {
			apiError(w, http.StatusNotFound, "not_found")
			return
		}
		action := r.PathValue("action")
		if !slicesContains(actions, action) {
			apiError(w, http.StatusNotFound, "not_found")
			return
		}
		var in struct {
			Verdict string `json:"verdict"`
			Body    string `json:"body"`
		}
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			apiError(w, http.StatusBadRequest, "bad_json")
			return
		}
		var bad string
		if in.Body, bad = cleanText(in.Body); bad != "" {
			apiError(w, http.StatusBadRequest, bad)
			return
		}
		out, err := s.act(r.Context(), sess, svc, r.PathValue("id"), action, in.Body, in.Verdict)
		if s.apiFailed(w, err) {
			return
		}
		if out.formError != "" {
			apiError(w, http.StatusUnprocessableEntity, out.formError)
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"version": Version, "result": out.done})
	})
	// Fix the text of one's own comment: {"body": "..."}.
	handle("PATCH /requests/{service}/{id}/comments/{comment}", func(w http.ResponseWriter, r *http.Request, sess session) {
		svc, ok := s.services[r.PathValue("service")]
		if !ok || !svc.profile.canView(sess.Role) {
			apiError(w, http.StatusNotFound, "not_found")
			return
		}
		var in struct {
			Body string `json:"body"`
		}
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			apiError(w, http.StatusBadRequest, "bad_json")
			return
		}
		var bad string
		if in.Body, bad = cleanText(in.Body); bad != "" {
			apiError(w, http.StatusBadRequest, bad)
			return
		}
		formErr, err := s.editComment(r.Context(), sess, svc, r.PathValue("id"), r.PathValue("comment"), in.Body)
		switch {
		case errors.Is(err, errNotYours):
			apiError(w, http.StatusForbidden, "not_your_comment")
			return
		case s.apiFailed(w, err):
			return
		case formErr != "":
			apiError(w, http.StatusUnprocessableEntity, formErr)
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"version": Version, "result": "edited"})
	})
	handle("GET /audit", func(w http.ResponseWriter, r *http.Request, sess session) {
		pg, ok := apiPage(w, r)
		if !ok {
			return
		}
		var ids []string
		for _, p := range s.visibleProfiles(sess.Role) {
			ids = append(ids, p.id)
		}
		total, err := s.db.auditCount(r.Context(), ids)
		if s.apiFailed(w, err) {
			return
		}
		list, err := s.db.auditLog(r.Context(), ids, pg.Limit, pg.Offset)
		if s.apiFailed(w, err) {
			return
		}
		if list == nil {
			list = []auditEntry{}
		}
		writeJSON(w, http.StatusOK, struct {
			Version string `json:"version"`
			gapi.List
			Entries []auditEntry `json:"entries"`
		}{Version, gapi.List{Total: total, Limit: pg.Limit, Offset: pg.Offset}, list})
	})
	return rt
}

// apiPage reads the standard ?limit=&offset=; out of range it answers 400 bad_parameter.
func apiPage(w http.ResponseWriter, r *http.Request) (gapi.Page, bool) {
	pg, err := gapi.ParsePage(r)
	if err != nil {
		apiError(w, http.StatusBadRequest, gapi.CodeBadParameter)
		return pg, false
	}
	return pg, true
}

var actions = []string{"review", "approve", "reject", "escalate", "deescalate", "answer", "comment"}

func slicesContains(list []string, v string) bool {
	for _, x := range list {
		if subtle.ConstantTimeCompare([]byte(x), []byte(v)) == 1 {
			return true
		}
	}
	return false
}

func (s *Server) apiFailed(w http.ResponseWriter, err error) bool {
	switch {
	case err == nil:
		return false
	case errors.Is(err, errNotFound):
		apiError(w, http.StatusNotFound, "not_found")
	case errors.Is(err, errForbidden):
		apiError(w, http.StatusForbidden, "forbidden")
	case errors.Is(err, module.ErrUnauthorized):
		apiError(w, http.StatusForbidden, "unauthorized")
	default:
		log.Printf("api: %v", err)
		apiError(w, http.StatusServiceUnavailable, "unavailable")
	}
	return true
}

// apiHealth: the standard health. database: aprova's PostgreSQL.
func (s *Server) apiHealth(w http.ResponseWriter, r *http.Request) {
	gapi.WriteHealth(w, s.health(r.Context()))
}

// health says whether the database answers, for the API and for /metrics.
func (s *Server) health(ctx context.Context) gapi.Health {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	h := gapi.Health{App: "aprova", Version: Version, Checks: map[string]gapi.Check{}}
	if err := s.db.pool.Ping(ctx); err != nil {
		h.Checks["database"] = gapi.Check{Status: gapi.StatusDown, Detail: "unreachable"}
	} else {
		h.Checks["database"] = gapi.Check{Status: gapi.StatusOK, At: gapi.Time(time.Now())}
	}
	return h
}
