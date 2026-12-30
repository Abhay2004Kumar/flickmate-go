package middleware

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"golang.org/x/time/rate"
)

func TestPreviewOrigins(t *testing.T) {
	const local = "http://localhost:8081"
	for _, tc := range []struct{ origins, origin, expected string }{
		{"", local, ""}, {local, local, local}, {" https://web.example , " + local, local, local}, {local, "", ""}, {local, "https://web.example", ""},
	} {
		h := gin.New()
		h.Use(Protect(tc.origins))
		h.GET("/ping", func(c *gin.Context) { c.Status(200) })
		for _, method := range []string{http.MethodGet, http.MethodOptions} {
			w := httptest.NewRecorder()
			r := httptest.NewRequest(method, "/ping", nil)
			if tc.origin != "" {
				r.Header.Set("Origin", tc.origin)
			}
			h.ServeHTTP(w, r)
			if got := w.Header().Get("Access-Control-Allow-Origin"); got != tc.expected || w.Code != map[string]int{"GET": 200, "OPTIONS": 204}[method] {
				t.Fatalf("%+v %s: %q, %d", tc, method, got, w.Code)
			}
		}
	}
}

func newTestEngine(opts Options) *gin.Engine {
	gin.SetMode(gin.TestMode)
	h := gin.New()
	_ = h.SetTrustedProxies(nil)
	h.Use(ProtectWithOptions("", opts))
	okHandler := func(c *gin.Context) { c.Status(200) }
	for _, p := range []string{"/", "/health", "/ready", "/api/payments/return", "/api/auth/google/callback", "/api/auth/callback/google", "/api/search", "/api/people", "/api/community/stats", "/api/social", "/api/discussions", "/api/collections", "/api/watchlist"} {
		h.GET(p, okHandler)
	}
	for _, p := range []string{"/api/contact", "/api/payments/checkout", "/api/payments/webhook", "/api/insight", "/api/recommendations", "/api/quiz", "/api/auth/login", "/api/auth/logout", "/api/badges/check"} {
		h.POST(p, okHandler)
	}
	return h
}

func doReq(h http.Handler, method, target, remoteAddr string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	r := httptest.NewRequest(method, target, nil)
	r.RemoteAddr = remoteAddr
	h.ServeHTTP(w, r)
	return w
}

func TestRateLimitBucketIsolationAndRetryAfter(t *testing.T) {
	now := time.Unix(1700000000, 0)
	h := newTestEngine(Options{Now: func() time.Time { return now }})
	const ip = "203.0.113.10:1234"

	// Sensitive bucket allows burst 4; 5th request returns 429 with dynamic Retry-After (~10s).
	for i := 0; i < 4; i++ {
		if w := doReq(h, http.MethodPost, "/api/contact", ip); w.Code != 200 {
			t.Fatalf("contact %d: got %d", i+1, w.Code)
		}
	}
	w := doReq(h, http.MethodPost, "/api/contact", ip)
	if w.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 on 5th contact, got %d", w.Code)
	}
	wait, err := strconv.Atoi(w.Header().Get("Retry-After"))
	if err != nil || wait < 9 || wait > 11 {
		t.Fatalf("unexpected Retry-After for sensitive bucket: %q", w.Header().Get("Retry-After"))
	}

	// Exhausting sensitive must not block AI, auth, logout, or general traffic.
	for _, tc := range []struct{ method, path string }{
		{http.MethodPost, "/api/insight"},
		{http.MethodPost, "/api/auth/login"},
		{http.MethodPost, "/api/auth/logout"},
		{http.MethodGet, "/api/watchlist"},
	} {
		if res := doReq(h, tc.method, tc.path, ip); res.Code != 200 {
			t.Fatalf("%s %s blocked by sensitive bucket: %d", tc.method, tc.path, res.Code)
		}
	}

	// Advancing clock by 10s refills one sensitive token.
	now = now.Add(10 * time.Second)
	if res := doReq(h, http.MethodPost, "/api/contact", ip); res.Code != 200 {
		t.Fatalf("expected contact to refill after 10s, got %d", res.Code)
	}
}

func TestRateLimitMissingScopesCovered(t *testing.T) {
	now := time.Unix(1700000000, 0)
	h := newTestEngine(Options{Now: func() time.Time { return now }})
	const ip = "203.0.113.20:5678"

	// Health checks are exempt even after massive volume.
	for i := 0; i < 200; i++ {
		if w := doReq(h, http.MethodGet, "/health", ip); w.Code != 200 {
			t.Fatalf("health check %d limited: %d", i, w.Code)
		}
		if w := doReq(h, http.MethodGet, "/ready", ip); w.Code != 200 {
			t.Fatalf("ready check %d limited: %d", i, w.Code)
		}
	}

	// Payment return (GET) is capped at burst 6.
	for i := 0; i < 6; i++ {
		if w := doReq(h, http.MethodGet, "/api/payments/return?session_id=cs_test_1", ip); w.Code != 200 {
			t.Fatalf("return %d: got %d", i+1, w.Code)
		}
	}
	if w := doReq(h, http.MethodGet, "/api/payments/return?session_id=cs_test_1", ip); w.Code != 429 {
		t.Fatalf("expected 429 on payment return, got %d", w.Code)
	}

	// OAuth GET callback shares auth bucket (burst 10).
	for i := 0; i < 10; i++ {
		if w := doReq(h, http.MethodGet, "/api/auth/google/callback?state=x", ip); w.Code != 200 {
			t.Fatalf("oauth callback %d: got %d", i+1, w.Code)
		}
	}
	if w := doReq(h, http.MethodGet, "/api/auth/google/callback?state=x", ip); w.Code != 429 {
		t.Fatalf("expected 429 on oauth callback, got %d", w.Code)
	}

	// Logout is not blocked by exhausted auth bucket.
	if w := doReq(h, http.MethodPost, "/api/auth/logout", ip); w.Code != 200 {
		t.Fatalf("expected logout to remain allowed, got %d", w.Code)
	}

	// Search is capped at burst 20.
	for i := 0; i < 20; i++ {
		if w := doReq(h, http.MethodGet, "/api/search?q=matrix", ip); w.Code != 200 {
			t.Fatalf("search %d: got %d", i+1, w.Code)
		}
	}
	if w := doReq(h, http.MethodGet, "/api/search?q=matrix", ip); w.Code != 429 {
		t.Fatalf("expected 429 on search, got %d", w.Code)
	}

	// Heavy read bucket (burst 15) covers stats, reviewers, regex searches, and badges/check.
	heavy := []struct{ method, target string }{
		{http.MethodGet, "/api/community/stats"},
		{http.MethodGet, "/api/social?mode=reviewers"},
		{http.MethodGet, "/api/discussions?search=dune"},
		{http.MethodGet, "/api/collections?q=scifi"},
		{http.MethodPost, "/api/badges/check"},
	}
	for i := 0; i < 15; i++ {
		tc := heavy[i%len(heavy)]
		if w := doReq(h, tc.method, tc.target, ip); w.Code != 200 {
			t.Fatalf("heavy %d (%s): got %d", i+1, tc.target, w.Code)
		}
	}
	if w := doReq(h, http.MethodGet, "/api/community/stats", ip); w.Code != 429 {
		t.Fatalf("expected 429 on heavy read bucket, got %d", w.Code)
	}

	// Webhook has its own bucket (burst 60) even when general/sensitive/heavy are exhausted.
	for i := 0; i < 60; i++ {
		if w := doReq(h, http.MethodPost, "/api/payments/webhook", ip); w.Code != 200 {
			t.Fatalf("webhook %d: got %d", i+1, w.Code)
		}
	}
	if w := doReq(h, http.MethodPost, "/api/payments/webhook", ip); w.Code != 429 {
		t.Fatalf("expected 429 on webhook burst overflow, got %d", w.Code)
	}
}

func TestRateLimitLRUEvictionFailsOpen(t *testing.T) {
	now := time.Unix(1700000000, 0)
	h := newTestEngine(Options{MaxClients: 2, TTL: 5 * time.Minute, Now: func() time.Time { return now }})

	// Exhaust IP1's sensitive bucket, then bring in IP2 and IP3 so IP1 is evicted (not rejecting IP3!).
	for i := 0; i < 4; i++ {
		doReq(h, http.MethodPost, "/api/contact", "198.51.100.1:1000")
	}
	if w := doReq(h, http.MethodPost, "/api/contact", "198.51.100.1:1000"); w.Code != 429 {
		t.Fatalf("expected IP1 limited, got %d", w.Code)
	}
	if w := doReq(h, http.MethodPost, "/api/contact", "198.51.100.2:1000"); w.Code != 200 {
		t.Fatalf("expected IP2 allowed, got %d", w.Code)
	}
	if w := doReq(h, http.MethodPost, "/api/contact", "198.51.100.3:1000"); w.Code != 200 {
		t.Fatalf("expected IP3 allowed via LRU eviction, got %d", w.Code)
	}
	// RemoteAddr without port should also be handled cleanly.
	if w := doReq(h, http.MethodGet, "/api/watchlist", "198.51.100.4"); w.Code != 200 {
		t.Fatalf("expected portless RemoteAddr allowed, got %d", w.Code)
	}
}

func TestKeyedLimiterBlockedAndReset(t *testing.T) {
	now := time.Unix(1700000000, 0)
	kl := NewKeyedLimiter(rate.Every(10*time.Second), 2, 10, time.Minute)
	kl.now = func() time.Time { return now }

	if blocked, _ := kl.Blocked("alice@example.org"); blocked {
		t.Fatal("fresh key should not be blocked")
	}
	if ok, _ := kl.Allow("alice@example.org"); !ok {
		t.Fatal("first failure token should be allowed")
	}
	if ok, _ := kl.Allow("alice@example.org"); !ok {
		t.Fatal("second failure token should be allowed")
	}
	blocked, wait := kl.Blocked("alice@example.org")
	if !blocked || wait < 9 || wait > 11 {
		t.Fatalf("expected blocked ~10s, got blocked=%v wait=%d", blocked, wait)
	}
	// Checking Blocked does not advance/reset the wait.
	if blocked2, _ := kl.Blocked("alice@example.org"); !blocked2 {
		t.Fatal("expected still blocked")
	}
	kl.Reset("alice@example.org")
	if blocked, _ := kl.Blocked("alice@example.org"); blocked {
		t.Fatal("reset key should not be blocked")
	}
}
