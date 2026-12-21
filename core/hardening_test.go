package core

import (
	"bytes"
	"context"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

// A panic costs one request a 500: a page gets the translated error page, the API its
// standard "internal" error, both with the security headers, and the panic text stays in
// the log. A panic in the tickers' work is logged and the process goes on.
func TestPanicIsContained(t *testing.T) {
	tmpl, err := parseTemplates(nil)
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{cfg: &Config{Lang: "en"}, tmpl: tmpl}
	var logged bytes.Buffer
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })

	h := s.recoverPanics(securityHeaders(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("secret detail") })))
	for path, want := range map[string]string{"/queue": strs("en")["error_internal"], "/api/v1/queue": `"error": "internal"`} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		body := rec.Body.String()
		if rec.Code != http.StatusInternalServerError || strings.Contains(body, "secret") || !strings.Contains(body, want) {
			t.Errorf("%s: %d %q", path, rec.Code, body)
		}
		if rec.Header().Get("Content-Security-Policy") == "" || rec.Header().Get("X-Frame-Options") != "DENY" {
			t.Errorf("%s: the 500 lost the security headers: %v", path, rec.Header())
		}
	}
	if !strings.Contains(logged.String(), "secret detail") {
		t.Error("the panic is not in the log")
	}

	ran := false
	s.background(context.Background(), "test", func(context.Context) { panic("boom") })
	s.background(context.Background(), "test", func(context.Context) { ran = true })
	if !ran || !strings.Contains(logged.String(), "panic in test: boom") {
		t.Errorf("background work: ran=%v log=%q", ran, logged.String())
	}
}

// Every response carries the security headers: pages, errors, assets, sign-in, the
// health check and the API, signed in or not (rule 10 of the template).
func TestSecurityHeadersEverywhere(t *testing.T) {
	w := newWorld(t)
	b := w.login("p1")
	tok := b.apiToken()
	check := func(path, cookie, bearer string) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodGet, w.app.URL+path, nil)
		if cookie != "" {
			req.Header.Set("Cookie", cookie)
		}
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		res, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		h := res.Header
		csp := h.Get("Content-Security-Policy")
		if !strings.Contains(csp, "default-src 'none'") || !strings.Contains(csp, "frame-ancestors 'none'") || strings.Contains(csp, "unsafe-") {
			t.Errorf("%s (%d): CSP %q", path, res.StatusCode, csp)
		}
		for k, v := range map[string]string{"X-Content-Type-Options": "nosniff", "Referrer-Policy": "no-referrer",
			"X-Frame-Options": "DENY", "Cross-Origin-Opener-Policy": "same-origin"} {
			if h.Get(k) != v {
				t.Errorf("%s (%d): %s = %q", path, res.StatusCode, k, h.Get(k))
			}
		}
		if !strings.Contains(h.Get("Permissions-Policy"), "camera=()") {
			t.Errorf("%s (%d): Permissions-Policy %q", path, res.StatusCode, h.Get("Permissions-Policy"))
		}
	}
	for _, p := range []string{"/", "/how-it-works", "/release-notes", "/api-docs", "/nope", "/assets/style.css",
		"/healthz", "/login", "/auth/callback?state=bad&code=x", "/queue", "/api/v1/queue", "/api/v1/openapi.json"} {
		check(p, "", "")
	}
	for _, p := range []string{"/queue", "/audit", "/api-docs", "/r/bolha-us/1"} {
		check(p, b.cookie, "")
	}
	for _, p := range []string{"/api/v1/me", "/api/v1/queue", "/api/v1/nope"} {
		check(p, "", tok)
	}
}
