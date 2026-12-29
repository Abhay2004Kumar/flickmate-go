package services

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync/atomic"
	"testing"
)

func TestCatalog(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		switch r.URL.Path {
		case "/trending/all/week":
			io.WriteString(w, `{"results":[{"id":1,"media_type":"movie","title":"One"},{"id":2,"media_type":"person"},{"id":3,"media_type":"tv","adult":true}],"total_pages":900}`)
		case "/search/tv":
			io.WriteString(w, `{"results":[{"id":2,"name":"Series","original_language":"ja","genre_ids":[16,10759]},{"id":3,"original_language":"en","genre_ids":[16,10759]}],"total_pages":1}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	c := NewCatalog("test")
	c.base = srv.URL
	for range 2 {
		v, e := c.Browse(context.Background(), "catalog", url.Values{"name": {"week"}})
		if e != nil {
			t.Fatal(e)
		}
		if len(v.(Object)["items"].([]Object)) != 1 || v.(Object)["pages"] != 500 {
			t.Fatal(v)
		}
	}
	if calls.Load() != 1 {
		t.Fatal("cache miss")
	}
	v, e := c.Browse(context.Background(), "anime", url.Values{"type": {"tv"}, "genre": {"Action"}, "q": {"series"}})
	if e != nil || len(v.(Object)["items"].([]Object)) != 1 {
		t.Fatal(v, e)
	}
}
