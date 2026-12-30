package controllers

import (
	"context"
	"encoding/json"
	"errors"
	"flickmate-go/internal/middleware"
	"flickmate-go/internal/services"
	"github.com/gin-gonic/gin"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"golang.org/x/time/rate"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

type limiters struct {
	userWrite      *middleware.KeyedLimiter
	userQuiz       *middleware.KeyedLimiter
	authFail       *middleware.KeyedLimiter
	contactMail    *middleware.KeyedLimiter
	contactGlobal  *middleware.KeyedLimiter
	checkoutMail   *middleware.KeyedLimiter
	checkoutGlobal *middleware.KeyedLimiter
}

type API struct {
	Google     *Google
	Delivery   Delivery
	Stripe     Stripe
	DB         *mongo.Database
	Catalog    *services.Catalog
	initLimits sync.Once
	limits     *limiters
}

func (a *API) rateLimiters() *limiters {
	a.initLimits.Do(func() {
		a.limits = &limiters{
			userWrite:      middleware.NewKeyedLimiter(rate.Every(2*time.Second), 20, 10000, 10*time.Minute),
			userQuiz:       middleware.NewKeyedLimiter(rate.Every(12*time.Second), 3, 10000, 10*time.Minute),
			authFail:       middleware.NewKeyedLimiter(rate.Every(12*time.Second), 5, 20000, 15*time.Minute),
			contactMail:    middleware.NewKeyedLimiter(rate.Every(20*time.Second), 2, 10000, 15*time.Minute),
			contactGlobal:  middleware.NewKeyedLimiter(rate.Every(2*time.Second), 10, 1, 15*time.Minute),
			checkoutMail:   middleware.NewKeyedLimiter(rate.Every(15*time.Second), 3, 10000, 15*time.Minute),
			checkoutGlobal: middleware.NewKeyedLimiter(rate.Every(2*time.Second), 10, 1, 15*time.Minute),
		}
	})
	return a.limits
}

type M = bson.M
type ID = bson.ObjectID
type Handler func(*http.Request, ID) (any, error)
type problem struct {
	status  int
	message string
}
type retryProblem struct {
	problem
	retryAfter int
}

func tooMany(wait int) error {
	return retryProblem{problem: problem{429, "Too many requests."}, retryAfter: wait}
}

func (p problem) Error() string { return p.message }

var bad = problem{400, "Check the fields and try again."}
var unauthorized = problem{401, "Please sign in again."}
var missing = problem{404, "Not found."}
var forbidden = problem{403, "You cannot perform that action."}
var ok = M{"success": true}

type BrowserText string

func (a *API) Wrap(fn Handler, access string) gin.HandlerFunc {
	switch access {
	case "member", "public", "database", "optional":
	default:
		panic("invalid route access")
	}
	return func(c *gin.Context) {
		w, r := c.Writer, c.Request
		for _, p := range c.Params {
			r.SetPathValue(p.Key, p.Value)
		}
		ctx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
		defer cancel()
		r = r.WithContext(ctx)
		if r.Method == http.MethodHead {
			r.Method = http.MethodGet
		}
		limit := int64(16 << 10)
		if r.URL.Path == "/api/payments/webhook" {
			limit = 1 << 20
		}
		r.Body = http.MaxBytesReader(w, r.Body, limit)
		var id ID
		var err error
		var data any
		if access != "public" {
			if a.DB == nil {
				err = problem{503, "Database is not configured."}
			} else if access == "member" || access == "optional" && r.Header.Get("Authorization") != "" {
				id, err = a.authenticate(r)
			}
		}
		if err == nil && access == "member" && !id.IsZero() {
			err = a.checkUserLimit(r, id)
		}
		if err == nil {
			data, err = fn(r, id)
		}
		if err == nil {
			if access == "member" && (r.Method == "POST" || r.Method == "PUT") && eligibleForBadges(r.URL.Path) {
				badgeCtx, finish := context.WithTimeout(ctx, 1500*time.Millisecond)
				if state, err := a.badges(badgeCtx, id, true); err == nil {
					if m, ok := data.(M); ok && len(state["newBadges"].([]string)) > 0 {
						copy := M{}
						for k, v := range m {
							copy[k] = v
						}
						copy["newBadges"] = state["newBadges"]
						data = copy
					}
				}
				finish()
			}
			if target, ok := data.(googleReturn); ok {
				c.Header("Referrer-Policy", "no-referrer")
				c.Header("Location", string(target))
				c.Status(http.StatusFound)
				return
			}
			if msg, ok := data.(BrowserText); ok {
				c.String(200, "%s", msg)
				return
			}
			c.JSON(200, data)
			return
		}
		var p problem
		var rp retryProblem
		switch {
		case errors.As(err, &rp):
			p = rp.problem
			if rp.retryAfter > 0 {
				c.Header("Retry-After", strconv.Itoa(rp.retryAfter))
			}
		case errors.As(err, &p):
		case errors.Is(err, mongo.ErrNoDocuments), errors.Is(err, services.ErrNotFound):
			p = missing
		case errors.Is(err, services.ErrInput):
			p = bad
		case mongo.IsDuplicateKeyError(err):
			p = problem{409, "Already exists."}
		default:
			p = problem{503, "FlickMate is temporarily unavailable. Please retry."}
		}
		if p.status >= 500 {
			slog.Warn("request unavailable", "route", c.FullPath(), "method", r.Method, "status", p.status, "timeout", errors.Is(err, context.DeadlineExceeded))
		}
		c.JSON(p.status, M{"error": p.message})
	}
}
func decode(r *http.Request, dst any) error {
	d := json.NewDecoder(r.Body)
	if d.Decode(dst) != nil || d.Decode(new(any)) != io.EOF {
		return bad
	}
	return nil
}
func pageOf(r *http.Request) (int, error) {
	v := r.URL.Query().Get("page")
	if v == "" {
		return 1, nil
	}
	n, e := strconv.Atoi(v)
	if e != nil || n < 1 || n > 1000 {
		return 0, bad
	}
	return n, nil
}
func valid(s string, max int) bool { return strings.TrimSpace(s) != "" && len([]rune(s)) <= max }
func (a *API) Health(r *http.Request, _ ID) (any, error) {
	configured := a.Catalog.Configured()
	if r.URL.Path == "/ready" {
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		if !configured || a.DB == nil || a.DB.Client().Ping(ctx, nil) != nil {
			return nil, problem{503, "Catalog or database unavailable."}
		}
		return M{"ready": true}, nil
	}
	return M{"service": "FlickMate Go API", "status": "ok", "catalogConfigured": configured, "databaseConfigured": a.DB != nil}, nil
}

func (a *API) checkUserLimit(r *http.Request, id ID) error {
	if r.Method == http.MethodPost && r.URL.Path == "/api/quiz" {
		if ok, wait := a.rateLimiters().userQuiz.Allow(id.Hex()); !ok {
			return tooMany(wait)
		}
		return nil
	}
	if (r.Method == http.MethodPost || r.Method == http.MethodPut || r.Method == http.MethodPatch || r.Method == http.MethodDelete) && r.URL.Path != "/api/auth/logout" && r.URL.Path != "/api/auth/change-password" {
		if ok, wait := a.rateLimiters().userWrite.Allow(id.Hex()); !ok {
			return tooMany(wait)
		}
	}
	return nil
}

func eligibleForBadges(path string) bool {
	for _, domain := range []string{"reviews", "verdict", "discussions", "replies", "polls", "quiz", "watchlist"} {
		if path == "/api/"+domain || strings.HasPrefix(path, "/api/"+domain+"/") {
			return true
		}
	}
	return false
}
