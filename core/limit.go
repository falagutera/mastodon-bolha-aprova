package core

import (
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"time"
)

// The sign-in pages are the only ones anyone may call: /login hands out a state cookie for
// free, and each /auth/callback with it makes aprova call the instance's /oauth/token with
// its client secret. Unthrottled, an anonymous client could turn aprova into a stream of
// token exchanges and get its egress IP banned at the instance's edge (Strix vuln-0001).
// Each client IP gets a bucket of signInBurst requests that refills one every signInEvery:
// a person signing in uses two (login and callback).
const (
	signInBurst   = 20
	signInEvery   = 15 * time.Second
	limitMaxKeys  = 10000
	retryAfterSec = "15"
)

type bucket struct {
	tokens float64
	last   time.Time
}

// rateLimit is a token bucket per key, in memory (each replica counts its own), with a
// bounded number of keys.
type rateLimit struct {
	mu      sync.Mutex
	burst   float64
	every   time.Duration
	buckets map[string]*bucket
	now     func() time.Time
}

func newRateLimit(burst int, every time.Duration, now func() time.Time) *rateLimit {
	if now == nil {
		now = time.Now
	}
	return &rateLimit{burst: float64(burst), every: every, buckets: map[string]*bucket{}, now: now}
}

// allow takes one request from key's bucket; false when it is empty.
func (l *rateLimit) allow(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	b, ok := l.buckets[key]
	if !ok {
		if len(l.buckets) >= limitMaxKeys {
			l.prune(now)
		}
		b = &bucket{tokens: l.burst, last: now}
		l.buckets[key] = b
	}
	b.tokens = min(l.burst, b.tokens+float64(now.Sub(b.last))/float64(l.every))
	b.last = now
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}

// prune drops buckets that are full again (they remember nothing), and, if that is not
// enough, any: the limit gets looser for a moment, memory never grows past the cap.
func (l *rateLimit) prune(now time.Time) {
	full := time.Duration(l.burst) * l.every
	for k, b := range l.buckets {
		if now.Sub(b.last) >= full {
			delete(l.buckets, k)
		}
	}
	for k := range l.buckets {
		if len(l.buckets) < limitMaxKeys {
			break
		}
		delete(l.buckets, k)
	}
}

// limitSignIn answers 429 when the client's bucket is empty.
func (s *Server) limitSignIn(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.signIn.allow(ipBucket(clientIP(r, s.cfg.trustedProxies))) {
			w.Header().Set("Retry-After", retryAfterSec)
			s.renderError(w, r, http.StatusTooManyRequests, "too_many")
			return
		}
		next(w, r)
	}
}

// clientIP is the address of the person: RemoteAddr, unless that is a trusted proxy
// (APROVA_TRUSTED_PROXIES), in which case the right-most X-Forwarded-For entry that isn't
// one. Without trusted proxies the header is ignored: anyone can send it.
func clientIP(r *http.Request, trusted []netip.Prefix) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	peer, err := netip.ParseAddr(host)
	if err != nil {
		return host
	}
	peer = peer.Unmap()
	if !isTrusted(peer, trusted) {
		return peer.String()
	}
	hops := strings.Split(r.Header.Get("X-Forwarded-For"), ",")
	for i := len(hops) - 1; i >= 0; i-- {
		a, err := netip.ParseAddr(strings.TrimSpace(hops[i]))
		if err != nil {
			break
		}
		if a = a.Unmap(); !isTrusted(a, trusted) {
			return a.String()
		}
	}
	return peer.String() // nothing usable: the proxy itself (one shared bucket)
}

func isTrusted(a netip.Addr, trusted []netip.Prefix) bool {
	for _, p := range trusted {
		if p.Contains(a) {
			return true
		}
	}
	return false
}

// ipBucket counts an IPv6 address as its /64 (one server has a whole /64 to rotate
// through) and an IPv4 address as itself.
func ipBucket(ip string) string {
	a, err := netip.ParseAddr(ip)
	if err != nil || a.Is4() {
		return ip
	}
	if p, err := a.Prefix(64); err == nil {
		return p.String()
	}
	return ip
}
