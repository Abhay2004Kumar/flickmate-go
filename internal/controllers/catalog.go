package controllers

import (
	"flickmate-go/internal/services"
	"net/http"
	"strconv"
	"strings"
)

func (a *API) Browse(r *http.Request, _ ID) (any, error) {
	action := strings.TrimPrefix(r.URL.Path, "/api/")
	if id := r.PathValue("id"); id != "" {
		if strings.HasPrefix(action, "people/") {
			p, e := pageOf(r)
			if e != nil {
				return nil, e
			}
			return a.Catalog.Person(r.Context(), id, p)
		}
		kind := "tv"
		if strings.HasPrefix(action, "movies/") {
			kind = "movie"
		}
		region := r.URL.Query().Get("region")
		if region == "" {
			region = "IN"
		}
		return a.Catalog.Title(r.Context(), kind+":"+id, region)
	}
	return a.Catalog.Browse(r.Context(), action, r.URL.Query())
}
func (a *API) Insight(r *http.Request, _ ID) (any, error) {
	var b struct {
		Type string
		ID   int
	}
	if decode(r, &b) != nil {
		return nil, bad
	}
	m, e := a.Catalog.Title(r.Context(), b.Type+":"+strconv.Itoa(b.ID), "IN")
	if e != nil {
		return nil, e
	}
	var answer struct{ Text string }
	if a.Catalog.AI.Generate(r.Context(), "Write a spoiler-free viewing insight in two sentences focused on style and audience fit. Avoid spoilers, invented facts and ratings. Return text.", services.InsightSchema, services.Object{"title": m["title"], "overview": m["overview"], "genres": m["genres"], "year": m["year"]}, &answer) && valid(answer.Text, 800) {
		return M{"text": answer.Text, "source": "gemini"}, nil
	}
	parts := []string{}
	if s, _ := m["tagline"].(string); s != "" {
		parts = append(parts, s)
	}
	if genres, ok := m["genres"].([]string); ok && len(genres) > 0 {
		parts = append(parts, "Genres: "+strings.Join(genres, ", ")+".")
	}
	names := []string{}
	for _, actor := range m["cast"].([]any) {
		if row, ok := actor.(services.Object); ok {
			if s, ok := row["name"].(string); ok {
				names = append(names, s)
			}
		}
		if len(names) == 3 {
			break
		}
	}
	if len(names) > 0 {
		parts = append(parts, "Featuring "+strings.Join(names, ", ")+".")
	}
	if len(parts) == 0 {
		return nil, problem{404, "No insight available for this title."}
	}
	return M{"text": strings.Join(parts, " "), "source": "tmdb"}, nil
}
