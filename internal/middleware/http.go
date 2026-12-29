package middleware

import (
	"github.com/gin-gonic/gin"
	"golang.org/x/time/rate"
	"net"

	"strings"
	"sync"
	"time"
)

type bucket struct {
	general, auth, expensive *rate.Limiter
	last                     time.Time
}

func Protect(origins string) gin.HandlerFunc {
	allowed := map[string]bool{"http://localhost:8081": true, "http://localhost:8082": true, "http://127.0.0.1:8082": true}
	for _, o := range strings.Split(origins, ",") {
		allowed[strings.TrimSpace(o)] = true
	}
	clients := map[string]*bucket{}
	var mu sync.Mutex
	cleanup := time.Now()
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
		if r.Method == "OPTIONS" {
			c.AbortWithStatus(204)
			return
		}
		ip, _, _ := net.SplitHostPort(r.RemoteAddr)
		now := time.Now()
		mu.Lock()
		if now.After(cleanup) {
			for k, b := range clients {
				if now.Sub(b.last) > 5*time.Minute {
					delete(clients, k)
				}
			}
			cleanup = now.Add(time.Minute)
		}
		b := clients[ip]
		if b == nil && len(clients) < 10000 {
			b = &bucket{expensive: rate.NewLimiter(rate.Every(5*time.Second), 10), general: rate.NewLimiter(4, 150), auth: rate.NewLimiter(rate.Every(3*time.Second), 15)}
			clients[ip] = b
		}
		if b != nil {
			b.last = now
		}
		mu.Unlock()
		costly := r.Method == "POST" && (r.URL.Path == "/api/contact" || r.URL.Path == "/api/payments/checkout" || r.URL.Path == "/api/quiz" || r.URL.Path == "/api/insight" || r.URL.Path == "/api/recommendations")
		if b == nil || costly && !b.expensive.Allow() || !b.general.Allow() || strings.HasPrefix(r.URL.Path, "/api/auth/") && r.Method == "POST" && !b.auth.Allow() {
			h.Set("Content-Type", "application/json")
			h.Set("Retry-After", "3")
			c.AbortWithStatus(429)
			_, _ = w.Write([]byte("{\"error\":\"Too many requests.\"}"))
			return
		}
		c.Next()
	}
}
