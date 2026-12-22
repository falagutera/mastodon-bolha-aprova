package core

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// /readyz follows the database, /livez doesn't; both are open to anyone.
func TestProbes(t *testing.T) {
	s := newWorld(t).srv
	h := s.Handler()
	want := func(path string, code int) {
		t.Helper()
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != code {
			t.Errorf("%s: %d, want %d", path, rec.Code, code)
		}
	}
	want("/livez", 200)
	want("/readyz", 200)
	want("/healthz", 200)
	s.db.pool.Close()
	time.Sleep(1100 * time.Millisecond) // /readyz repeats an answer for a second
	want("/readyz", 503)
	want("/livez", 200)
	want("/healthz", 503) // Uptime Kuma notices the database here
}
