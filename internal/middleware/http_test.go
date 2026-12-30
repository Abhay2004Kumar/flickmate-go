package middleware

import (
	"github.com/gin-gonic/gin"
	"net/http"
	"net/http/httptest"
	"testing"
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
