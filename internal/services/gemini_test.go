package services

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type testTransport func(*http.Request) (*http.Response, error)

func (f testTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func TestGeminiPicks(t *testing.T) {
	c := NewCatalog("test")
	c.AI = NewGemini("fixture", "model")
	c.AI.client.Transport = testTransport(func(r *http.Request) (*http.Response, error) {
		if r.Header.Get("x-goog-api-key") != "fixture" {
			t.Error("missing key")
		}
		data, _ := io.ReadAll(r.Body)
		text := `{"genre":"drama","runtime":95,"type":"movie"}`
		if strings.Contains(string(data), "Rank the candidate") {
			text = `{"picks":[{"index":1,"reason":"Fit"},{"index":1},{"index":30}]}`
		}
		out, _ := json.Marshal(Object{"candidates": []Object{{"content": Object{"parts": []Object{{"text": text}}}}}})
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(string(out)))}, nil
	})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("with_genres") != "35" || q.Get("with_runtime.lte") != "95" {
			t.Error("explicit filters or Gemini refinement lost", q)
		}
		io.WriteString(w, `{"results":[{"id":1,"title":"First"},{"id":2,"title":"Second"}],"total_pages":1}`)
	}))
	defer srv.Close()
	c.base = srv.URL
	result, e := c.Recommend(context.Background(), Preferences{History: []string{"Short mood picks"}, Filters: Object{"genre": "35"}})
	if e != nil {
		t.Fatal(e)
	}
	rows := result["data"].(Object)["recommendations"].([]Object)
	if len(rows) != 2 || rows[0]["title"] != "Second" || rows[0]["reason"] != "Fit" {
		t.Fatal(rows)
	}
}
func TestConcurrentAnime(t *testing.T) {
	var running atomic.Int32
	both := make(chan struct{})
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if running.Add(1) == 2 {
			close(both)
		}
		select {
		case <-both:
		case <-time.After(2 * time.Second):
			t.Error("requests serialized")
		}
		io.WriteString(w, `{"results":[],"total_pages":1}`)
	}))
	defer s.Close()
	c := NewCatalog("test")
	c.base = s.URL
	if _, e := c.Browse(context.Background(), "anime", url.Values{}); e != nil {
		t.Fatal(e)
	}
}
func BenchmarkCatalogCached(b *testing.B) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"results":[{"id":1,"title":"Local","media_type":"movie"}],"total_pages":1}`)
	}))
	defer srv.Close()
	c := NewCatalog("test")
	c.base = srv.URL
	q := url.Values{"name": {"week"}}
	if _, e := c.Browse(context.Background(), "catalog", q); e != nil {
		b.Fatal(e)
	}
	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			if _, e := c.Browse(context.Background(), "catalog", q); e != nil {
				b.Error(e)
			}
		}
	})
}

func TestGeminiGlobalRateLimit(t *testing.T) {
	calls := 0
	g := NewGemini("test-key", "gemini-2.5-flash")
	g.client.Transport = testTransport(func(r *http.Request) (*http.Response, error) {
		calls++
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"candidates":[{"content":{"parts":[{"text":"{\"text\":\"ok\"}"}]}}]}`))}, nil
	})
	for i := 0; i < 10; i++ {
		if !g.limiter.Allow() {
			t.Fatalf("expected burst token %d allowed", i+1)
		}
	}
	var out struct{ Text string }
	if g.Generate(context.Background(), "instr", InsightSchema, Object{"title": "Test"}, &out) {
		t.Fatal("expected Generate to return false when rate limited")
	}
	if calls != 0 {
		t.Fatalf("expected 0 HTTP calls when limited, got %d", calls)
	}
}
