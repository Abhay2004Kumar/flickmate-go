package middleware

import (
	"container/list"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"golang.org/x/time/rate"
)

const (
	defaultMaxClients = 10000
	defaultClientTTL  = 5 * time.Minute
)

// Options configures the HTTP protection and rate-limiting middleware.
type Options struct {
	MaxClients int
	TTL        time.Duration
	Now        func() time.Time
}

// KeyedLimiter is a thread-safe, LRU-bounded map of token-bucket limiters.
type KeyedLimiter struct {
	rate       rate.Limit
	burst      int
	maxEntries int
	ttl        time.Duration
	now        func() time.Time

	mu      sync.Mutex
	order   *list.List
	entries map[string]*list.Element
}

type keyedEntry struct {
	key     string
	limiter *rate.Limiter
	last    time.Time
}

// NewKeyedLimiter creates an LRU-bounded per-key rate limiter.
func NewKeyedLimiter(r rate.Limit, burst, maxEntries int, ttl time.Duration) *KeyedLimiter {
	if maxEntries <= 0 {
		maxEntries = defaultMaxClients
	}
	if ttl <= 0 {
		ttl = defaultClientTTL
	}
	return &KeyedLimiter{
		rate:       r,
		burst:      burst,
		maxEntries: maxEntries,
		ttl:        ttl,
		now:        time.Now,
		order:      list.New(),
		entries:    make(map[string]*list.Element),
	}
}

func (k *KeyedLimiter) evictLocked(now time.Time) {
	for e := k.order.Back(); e != nil; {
		prev := e.Prev()
		item := e.Value.(*keyedEntry)
		if now.Sub(item.last) > k.ttl || k.order.Len() >= k.maxEntries {
			k.order.Remove(e)
			delete(k.entries, item.key)
			e = prev
			continue
		}
		break
	}
}

func (k *KeyedLimiter) getLocked(key string, now time.Time) *rate.Limiter {
	if e, ok := k.entries[key]; ok {
		item := e.Value.(*keyedEntry)
		item.last = now
		k.order.MoveToFront(e)
		return item.limiter
	}
	k.evictLocked(now)
	item := &keyedEntry{key: key, limiter: rate.NewLimiter(k.rate, k.burst), last: now}
	k.entries[key] = k.order.PushFront(item)
	return item.limiter
}

func (k *KeyedLimiter) peekLocked(key string, now time.Time) *rate.Limiter {
	e, ok := k.entries[key]
	if !ok {
		return nil
	}
	item := e.Value.(*keyedEntry)
	if now.Sub(item.last) > k.ttl {
		k.order.Remove(e)
		delete(k.entries, key)
		return nil
	}
	return item.limiter
}

// Allow consumes one token for key, or reports retry-after seconds when limited.
func (k *KeyedLimiter) Allow(key string) (bool, int) {
	now := k.now()
	k.mu.Lock()
	l := k.getLocked(key, now)
	k.mu.Unlock()
	return checkLimit(l, now)
}

// Blocked reports whether key currently has fewer than one token without consuming one.
func (k *KeyedLimiter) Blocked(key string) (bool, int) {
	now := k.now()
	k.mu.Lock()
	l := k.peekLocked(key, now)
	k.mu.Unlock()
	if l == nil || l.TokensAt(now) >= 1 {
		return false, 0
	}
	res := l.ReserveN(now, 1)
	if !res.OK() {
		return true, 60
	}
	delay := res.DelayFrom(now)
	res.CancelAt(now)
	return true, retrySeconds(delay)
}

// Reset removes key's limiter state.
func (k *KeyedLimiter) Reset(key string) {
	k.mu.Lock()
	if e, ok := k.entries[key]; ok {
		k.order.Remove(e)
		delete(k.entries, key)
	}
	k.mu.Unlock()
}

func retrySeconds(delay time.Duration) int {
	wait := int(math.Ceil(delay.Seconds()))
	if wait < 1 {
		return 1
	}
	return wait
}

func checkLimit(l *rate.Limiter, now time.Time) (bool, int) {
	res := l.ReserveN(now, 1)
	if !res.OK() {
		return false, 60
	}
	delay := res.DelayFrom(now)
	if delay > 0 {
		res.CancelAt(now)
		return false, retrySeconds(delay)
	}
	return true, 0
}

type bucket struct {
	key                                                                   string
	general, auth, sensitive, paymentReturn, ai, search, heavyRead, hook *rate.Limiter
	last                                                                  time.Time
}

func newBucket(key string, now time.Time) *bucket {
	return &bucket{
		key:           key,
		general:       rate.NewLimiter(4, 150),
		auth:          rate.NewLimiter(rate.Every(3*time.Second), 10),
		sensitive:     rate.NewLimiter(rate.Every(10*time.Second), 4),
		paymentReturn: rate.NewLimiter(rate.Every(6*time.Second), 6),
		ai:            rate.NewLimiter(rate.Every(6*time.Second), 6),
		search:        rate.NewLimiter(1, 20),
		heavyRead:     rate.NewLimiter(rate.Limit(0.5), 15),
		hook:          rate.NewLimiter(20, 60),
		last:          now,
	}
}

func (b *bucket) limiterFor(scope string) *rate.Limiter {
	switch scope {
	case "auth":
		return b.auth
	case "sensitive":
		return b.sensitive
	case "paymentReturn":
		return b.paymentReturn
	case "ai":
		return b.ai
	case "search":
		return b.search
	case "heavyRead":
		return b.heavyRead
	case "webhook":
		return b.hook
	default:
		return b.general
	}
}

func scopeForRequest(r *http.Request) string {
	path, method := r.URL.Path, r.Method
	isRead := method == http.MethodGet || method == http.MethodHead
	if isRead && (path == "/" || path == "/health" || path == "/ready") {
		return ""
	}
	if method == http.MethodPost && path == "/api/payments/webhook" {
		return "webhook"
	}
	if method == http.MethodPost && (path == "/api/contact" || path == "/api/payments/checkout") {
		return "sensitive"
	}
	if isRead && path == "/api/payments/return" {
		return "paymentReturn"
	}
	if method == http.MethodPost && (path == "/api/insight" || path == "/api/recommendations" || path == "/api/quiz") {
		return "ai"
	}
	if method == http.MethodPost && (path == "/api/auth/login" || path == "/api/auth/register" || path == "/api/auth/change-password" || path == "/api/auth/google/start" || path == "/api/auth/google/finish") {
		return "auth"
	}
	if isRead && (path == "/api/auth/google/callback" || path == "/api/auth/callback/google") {
		return "auth"
	}
	if isRead && (path == "/api/search" || path == "/api/people") {
		return "search"
	}
	if isRead && path == "/api/community/stats" {
		return "heavyRead"
	}
	if isRead && path == "/api/social" && r.URL.Query().Get("mode") == "reviewers" {
		return "heavyRead"
	}
	if isRead && path == "/api/discussions" && strings.TrimSpace(r.URL.Query().Get("search")) != "" {
		return "heavyRead"
	}
	if isRead && path == "/api/collections" && strings.TrimSpace(r.URL.Query().Get("q")) != "" {
		return "heavyRead"
	}
	if method == http.MethodPost && path == "/api/badges/check" {
		return "heavyRead"
	}
	return "general"
}

// Protect applies CORS headers, baseline security headers, and scoped per-IP rate limiting.
func Protect(origins string) gin.HandlerFunc {
	return ProtectWithOptions(origins, Options{})
}

// ProtectWithOptions applies Protect with custom limiter sizing and clock options.
func ProtectWithOptions(origins string, opts Options) gin.HandlerFunc {
	maxClients := opts.MaxClients
	if maxClients <= 0 {
		maxClients = defaultMaxClients
	}
	ttl := opts.TTL
	if ttl <= 0 {
		ttl = defaultClientTTL
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	allowed := map[string]bool{}
	for _, o := range strings.Split(origins, ",") {
		if origin := strings.TrimSpace(o); origin != "" {
			allowed[origin] = true
		}
	}
	order := list.New()
	clients := make(map[string]*list.Element)
	var mu sync.Mutex
	return func(c *gin.Context) {
		w, r := c.Writer, c.Request
		h := w.Header()
		h.Set("Cache-Control", "private, no-store")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Vary", "Origin")
		if origin := r.Header.Get("Origin"); origin != "" && allowed[origin] {
			h.Set("Access-Control-Allow-Origin", origin)
			h.Set("Access-Control-Allow-Headers", "Authorization, Content-Type, Accept")
			h.Set("Access-Control-Allow-Methods", "GET, HEAD, POST, PUT, PATCH, DELETE, OPTIONS")
		}
		if r.Method == http.MethodOptions {
			c.AbortWithStatus(http.StatusNoContent)
			return
		}
		scope := scopeForRequest(r)
		if scope == "" {
			c.Next()
			return
		}
		ip := c.ClientIP()
		if ip == "" {
			ip = "unknown"
		}
		now := nowFn()
		mu.Lock()
		var b *bucket
		if e, ok := clients[ip]; ok {
			b = e.Value.(*bucket)
			b.last = now
			order.MoveToFront(e)
		} else {
			for e := order.Back(); e != nil; {
				prev := e.Prev()
				item := e.Value.(*bucket)
				if now.Sub(item.last) > ttl || order.Len() >= maxClients {
					order.Remove(e)
					delete(clients, item.key)
					e = prev
					continue
				}
				break
			}
			b = newBucket(ip, now)
			clients[ip] = order.PushFront(b)
		}
		mu.Unlock()
		if ok, wait := checkLimit(b.limiterFor(scope), now); !ok {
			h.Set("Content-Type", "application/json")
			h.Set("Retry-After", strconv.Itoa(wait))
			c.AbortWithStatus(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":"Too many requests."}`))
			return
		}
		c.Next()
	}
}
