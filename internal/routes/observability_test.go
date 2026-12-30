package routes_test

import (
	"bytes"
	"flickmate-go/internal/controllers"
	"flickmate-go/internal/routes"
	"flickmate-go/internal/services"
	"log/slog"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestServiceLogFields(t *testing.T) {
	var log bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&log, nil)))
	defer slog.SetDefault(old)
	router := routes.New(&controllers.API{Catalog: services.NewCatalog("")}, "")
	w := httptest.NewRecorder()
	r := httptest.NewRequest("GET", "/api/movies/11?label=fixture-value", nil)
	router.ServeHTTP(w, r)
	if w.Code != 503 || !strings.Contains(log.String(), "/api/movies/:id") || strings.Contains(log.String(), "fixture-value") {
		t.Fatal("expected a route template and status only")
	}
}
