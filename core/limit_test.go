package core

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestRateLimitBucket(t *testing.T) {
	now := time.Unix(1e9, 0)
	l := newRateLimit(signInBurst, signInEvery, func() time.Time { return now })
	for i := 0; i < signInBurst; i++ {
		if !l.allow("a") {
			t.Fatalf("request %d refused", i+1)
		}
	}
	if l.allow("a") {
		t.Fatal("past the burst")
	}
	if !l.allow("b") {
		t.Fatal("another client shares the bucket")
	}
	now = now.Add(signInEvery)
	if !l.allow("a") || l.allow("a") {
		t.Fatal("one request per interval after the burst")
	}
	for i := 0; i < limitMaxKeys+50; i++ {
		l.allow(fmt.Sprint("spray-", i))
	}
	if n := len(l.buckets); n > limitMaxKeys {
		t.Errorf("%d keys kept", n)
	}
}

func TestClientIP(t *testing.T) {
	trusted := []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")}
	for _, c := range []struct {
		remote, xff string
		trusted     []netip.Prefix
		want        string
	}{
		{"203.0.113.9:4000", "1.2.3.4", nil, "203.0.113.9"},                 // no trusted proxy: the header is ignored
		{"203.0.113.9:4000", "1.2.3.4", trusted, "203.0.113.9"},             // not from the proxy: ignored too
		{"10.1.1.1:4000", "1.2.3.4, 10.2.2.2", trusted, "1.2.3.4"},          // right-most untrusted hop
		{"10.1.1.1:4000", "6.6.6.6, 1.2.3.4", trusted, "1.2.3.4"},           // a forged left entry doesn't count
		{"10.1.1.1:4000", "garbage", trusted, "10.1.1.1"},                   // nothing usable: the proxy
		{"[::ffff:10.1.1.1]:4000", "198.51.100.1", trusted, "198.51.100.1"}, // IPv4-mapped peer
	} {
		r := httptest.NewRequest(http.MethodGet, "/login", nil)
		r.RemoteAddr = c.remote
		r.Header.Set("X-Forwarded-For", c.xff)
		if got := clientIP(r, c.trusted); got != c.want {
			t.Errorf("%s via %q: %s, want %s", c.remote, c.xff, got, c.want)
		}
	}
	if a, b := ipBucket("2001:db8:1:2:aaaa::1"), ipBucket("2001:db8:1:2:bbbb::2"); a != b {
		t.Errorf("one /64, two buckets: %s %s", a, b)
	}
	if ipBucket("192.0.2.1") == ipBucket("192.0.2.2") {
		t.Error("two IPv4 addresses share a bucket")
	}
}

func TestTrustedProxiesSetting(t *testing.T) {
	conf := fmt.Sprintf(testConfig, "http://127.0.0.1:1", "http://127.0.0.1:2", "http://127.0.0.1:3")
	if _, err := ParseConfig([]byte(conf), testEnv(map[string]string{"T_HOOK": "https://hook.example", "APROVA_TRUSTED_PROXIES": "not-an-ip"})); err == nil || !strings.Contains(err.Error(), "APROVA_TRUSTED_PROXIES") {
		t.Errorf("bad proxies: %v", err)
	}
	c, err := ParseConfig([]byte(conf), testEnv(map[string]string{"T_HOOK": "https://hook.example", "APROVA_TRUSTED_PROXIES": "10.42.0.0/16, 127.0.0.1", "APROVA_DB_HOST": "db.invalid"}))
	if err != nil || len(c.trustedProxies) != 2 {
		t.Errorf("proxies: %v %v", c, err)
	}
}

// Anonymous sign-in traffic is throttled per client: past the burst, /login and
// /auth/callback answer 429 and aprova stops calling the instance's /oauth/token.
func TestSignInIsRateLimited(t *testing.T) {
	w := newWorld(t)
	b := &browser{t: t, w: w}
	codes := map[int]int{}
	for i := 0; i < 30; i++ {
		status, loc, _ := b.do(http.MethodGet, "/login", nil)
		codes[status]++
		if status != http.StatusFound {
			continue
		}
		u, _ := url.Parse(loc)
		status, _, _ = b.do(http.MethodGet, "/auth/callback?code=p1&state="+url.QueryEscape(u.Query().Get("state")), nil)
		codes[status]++
	}
	if codes[http.StatusTooManyRequests] == 0 || codes[http.StatusFound] > signInBurst {
		t.Errorf("statuses %v", codes)
	}
	req, _ := http.NewRequest(http.MethodGet, w.app.URL+"/auth/callback?code=p1&state=x", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusTooManyRequests || resp.Header.Get("Retry-After") == "" {
		t.Errorf("callback past the limit: %d %q", resp.StatusCode, resp.Header.Get("Retry-After"))
	}
}
