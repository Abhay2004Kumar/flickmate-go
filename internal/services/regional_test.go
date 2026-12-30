package services

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestRegionalCalendar(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		day := 7
		if r.URL.Path == "/movie/2/release_dates" {
			day = 3
		}
		fmt.Fprintf(w, `{"results":[{"iso_3166_1":"IN","release_dates":[{"type":4,"release_date":"2027-01-%02d"},{"type":2,"release_date":"2027-01-01"}]}]}`, day)
	}))
	defer s.Close()
	c := NewCatalog("fixture")
	c.base = s.URL
	items := []Object{{"id": float64(1)}, {"id": float64(2)}}
	rows, err := c.regional(context.Background(), items, "IN", "digital", "2027-01-01", "2027-01-20")
	if err != nil || len(rows) != 2 || rows[0]["releaseDate"] != "2027-01-03" || rows[1]["releaseDate"] != "2027-01-07" {
		t.Fatal(rows, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := c.regional(ctx, items, "IN", "digital", "2027-01-01", "2027-01-20"); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if err := c.get(ctx, "/movie/1/release_dates", nil, &result{}); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}
func TestCatalogRedirectPolicy(t *testing.T) {
	c := NewCatalog("fixture")
	if c.http.CheckRedirect == nil || c.http.CheckRedirect(nil, nil) != http.ErrUseLastResponse {
		t.Fatal("unexpected redirect policy")
	}
}
