package routes

import (
	"flickmate-go/internal/controllers"
	"flickmate-go/internal/middleware"
	"github.com/gin-gonic/gin"
	"io"
	"log/slog"

	"strings"
)

// ParseTrustedProxies splits a comma-separated TRUSTED_PROXIES env value.
func ParseTrustedProxies(raw string) []string {
	var proxies []string
	for _, entry := range strings.Split(raw, ",") {
		if p := strings.TrimSpace(entry); p != "" {
			proxies = append(proxies, p)
		}
	}
	return proxies
}

func New(a *controllers.API, origins string) *gin.Engine {
	engine, _ := NewWithProxies(a, origins, nil)
	return engine
}

func NewWithProxies(a *controllers.API, origins string, trustedProxies []string) (*gin.Engine, error) {
	engine := gin.New()
	engine.RedirectTrailingSlash = false
	if err := engine.SetTrustedProxies(trustedProxies); err != nil {
		return nil, err
	}
	engine.Use(gin.CustomRecoveryWithWriter(io.Discard, func(c *gin.Context, _ any) {
		slog.Error("handler recovered", "route", c.FullPath(), "method", c.Request.Method)
		c.AbortWithStatusJSON(500, gin.H{"error": "Internal server error."})
	}), middleware.Protect(origins))
	api := engine.Group("/api")
	bind := func(access string, handler controllers.Handler, patterns ...string) {
		handle := a.Wrap(handler, access)
		for _, pattern := range patterns {
			method, p, _ := strings.Cut(pattern, " ")
			var group gin.IRoutes = engine
			if strings.HasPrefix(p, "/api/") {
				group = api
				p = strings.TrimPrefix(p, "/api")
			}
			group.Handle(method, p, handle)
			if method == "GET" {
				group.HEAD(p, handle)
			}
		}
	}
	bind("public", a.Health, "GET /", "GET /health", "GET /ready")
	for _, path := range []string{"catalog", "movies", "movies/:id", "tv", "tv/:id", "people", "people/:id", "anime", "search", "trending", "discover", "providers"} {
		bind("public", a.Browse, "GET /api/"+path)
	}
	bind("public", a.Insight, "POST /api/insight")
	bind("public", a.Recommend, "POST /api/recommendations")
	bind("public", a.AuthConfig, "GET /api/auth/config")
	bind("database", a.OAuth, "POST /api/auth/google/start", "GET /api/auth/google/callback", "POST /api/auth/google/finish")
	bind("public", a.PaymentConfig, "GET /api/payments/config")
	bind("database", a.Checkout, "POST /api/payments/checkout")
	bind("database", a.Webhook, "POST /api/payments/webhook")
	bind("database", a.PaymentReturn, "GET /api/payments/return")
	bind("database", a.Auth, "POST /api/auth/register", "POST /api/auth/login")
	bind("member", a.Auth, "GET /api/auth/session", "POST /api/auth/logout", "POST /api/auth/change-password")
	bind("optional", a.Verdict, "GET /api/verdict")
	bind("member", a.Verdict, "POST /api/verdict")
	bind("optional", a.Reviews, "GET /api/reviews/:id/:title")
	bind("member", a.WriteReview, "POST /api/reviews", "PUT /api/reviews/:id", "DELETE /api/reviews/:id")

	bind("member", a.Comments, "POST /api/reviews/:id/comments")
	bind("member", a.Reports, "GET /api/review-actions")
	bind("member", a.React, "POST /api/reviews/:id/likes", "DELETE /api/reviews/:id/likes", "POST /api/review-actions")
	bind("member", a.Reminders, "GET /api/reminders", "POST /api/reminders")
	bind("member", a.Library, "GET /api/watchlist", "GET /api/watched", "GET /api/favorites", "PUT /api/watchlist/:id", "POST /api/random")
	bind("public", a.Streaming, "GET /api/streaming")
	bind("member", a.Streaming, "POST /api/streaming")
	bind("member", a.Account, "GET /api/profile", "GET /api/user/progress", "GET /api/user/activity", "GET /api/settings", "PUT /api/settings", "GET /api/personal")
	bind("database", a.Stats, "GET /api/community/stats")
	bind("optional", a.Social, "GET /api/social")
	bind("member", a.Social, "POST /api/social")
	bind("optional", a.Collections, "GET /api/collections")
	bind("member", a.Collections, "POST /api/collections")
	bind("optional", a.Threads, "GET /api/discussions", "GET /api/discussions/:id", "GET /api/discussions/:id/replies")
	bind("member", a.Threads, "POST /api/discussions", "PATCH /api/discussions/:id", "DELETE /api/discussions/:id", "POST /api/discussions/:id/like", "POST /api/discussions/:id/replies", "PATCH /api/replies/:id", "DELETE /api/replies/:id", "POST /api/replies/:id/like")
	bind("optional", a.Polls, "GET /api/polls")
	bind("member", a.Polls, "POST /api/polls", "PATCH /api/polls/:id", "DELETE /api/polls/:id", "POST /api/polls/vote")
	bind("member", a.Badges, "POST /api/badges/check", "GET /api/badges/user")
	bind("database", a.Community, "GET /api/badges", "GET /api/leaderboard", "GET /api/quiz")
	bind("database", a.Quiz, "GET /api/quiz/:id")
	bind("member", a.Quiz, "POST /api/quiz", "POST /api/quiz/:id")
	bind("database", a.Contact, "POST /api/contact")
	bind("database", a.ContactStatus, "POST /api/contact/status")
	bind("member", a.Devices, "GET /api/devices", "POST /api/devices", "DELETE /api/devices")
	engine.NoRoute(func(c *gin.Context) { c.JSON(404, gin.H{"error": "API route not found."}) })
	return engine, nil
}
