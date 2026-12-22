package core

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// /metrics is never on the panel's own port, and what its listener shows has routes and check
// names, never a path or a request's id.
func TestMetrics(t *testing.T) {
	s := newWorld(t).srv
	show := func(paths ...string) string {
		t.Helper()
		m := s.Metrics()
		h := m.HTTP(s.Handler())
		for _, p := range paths {
			h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, p, nil))
		}
		var b bytes.Buffer
		if err := m.Write(t.Context(), &b); err != nil {
			t.Fatal(err)
		}
		return b.String()
	}
	has := func(got string, want ...string) {
		t.Helper()
		for _, w := range want {
			if !strings.Contains(got, w) {
				t.Errorf("missing %s in:\n%s", w, got)
			}
		}
	}
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if rec.Code != http.StatusNotFound {
		t.Errorf("/metrics on the panel: %d, want 404", rec.Code)
	}
	got := show("/livez", "/r/some-service/secret-id", "/no-such-page/xyz")
	has(got, `app_info{app="aprova"`, `route="/livez",code="200"} 1`, `route="/r/{service}/{id}"`, `app_health_status{check="database"} 0`)
	for _, w := range []string{"secret-id", "some-service", "no-such-page"} {
		if strings.Contains(got, w) {
			t.Errorf("%q reached the metrics", w)
		}
	}
	s.db.pool.Close()
	time.Sleep(10 * time.Millisecond)
	has(show(), `app_health_status{check="database"} 2`)
}

// A listen address that can't be one is refused, by its key and without the value.
func TestMetricsListenRefused(t *testing.T) {
	env := exampleEnv()
	_, err := ParseConfig([]byte(refuseBase+"metrics:\n  listen: nonsense\n"), func(k string) string { return env[k] })
	if err == nil || !strings.Contains(err.Error(), "metrics.listen") || strings.Contains(err.Error(), "nonsense") {
		t.Errorf("got %v", err)
	}
}
