package services

import (
	"context"
	"fmt"
	"maps"
	"net/url"
	"strconv"
	"strings"
)

var genres = map[string]string{"action": "28", "adventure": "12", "animation": "16", "comedy": "35", "crime": "80", "documentary": "99", "drama": "18", "family": "10751", "fantasy": "14", "history": "36", "horror": "27", "music": "10402", "mystery": "9648", "romance": "10749", "science fiction": "878", "thriller": "53", "war": "10752", "western": "37", "action & adventure": "10759", "sci-fi & fantasy": "10765"}

func Genre(name string) string { return genres[strings.ToLower(name)] }

type Preferences struct {
	Filters         Object
	Moods, History  []string
	Region          string
	Page            int
	UserPreferences struct{ FavoriteActors, FavoriteDirectors, PreferredDecades []string }
}

func (c *Catalog) Recommend(ctx context.Context, p Preferences) (Object, error) {
	return c.recommend(ctx, p, c.AI)
}
func (c *Catalog) recommend(ctx context.Context, p Preferences, ai *Gemini) (Object, error) {
	if p.Page < 0 || p.Page > 500 || len(p.History) > 8 {
		return nil, ErrInput
	}
	if p.Filters == nil {
		p.Filters = Object{}
	}
	original := maps.Clone(p.Filters)
	p.Filters = maps.Clone(original)
	inferred := ai.interpret(ctx, p)
	q := url.Values{"region": {first(p.Region, "IN")}, "page": {strconv.Itoa(max(p.Page, 1))}}
	for _, k := range []string{"type", "year", "genre", "country", "language", "runtime", "provider", "certificate", "similar", "actor", "director", "decade"} {
		if v := str(p.Filters[k]); v != "" {
			q.Set(k, v)
		}
	}
	for _, k := range []string{"hidden", "gentler"} {
		if p.Filters[k] == true {
			q.Set(k, "true")
		}
	}
	if len(p.UserPreferences.PreferredDecades) > 0 {
		q.Set("decade", p.UserPreferences.PreferredDecades[0])
	}
	for key, list := range map[string][]string{"actor": p.UserPreferences.FavoriteActors, "director": p.UserPreferences.FavoriteDirectors} {
		if len(list) > 0 {
			q.Set(key, list[0])
		}
	}
	if len(p.History) > 0 && !inferred {
		phrase := strings.ToLower(p.History[len(p.History)-1])
		if q.Get("runtime") == "" && strings.Contains(phrase, "under two hours") {
			q.Set("runtime", "120")
		}
		for _, word := range strings.Fields(phrase) {
			if g := Genre(word); g != "" && q.Get("genre") == "" {
				q.Set("genre", g)
				break
			}
		}
	}
	if q.Get("genre") == "" {
		for _, mood := range p.Moods {
			if genre := map[string]string{"Happy": "35", "Sad": "18", "Excited": "28", "Relaxed": "16", "Adventurous": "12", "Romantic": "10749", "Thrilled": "53", "Nostalgic": "18", "Curious": "99"}[mood]; genre != "" {
				q.Set("genre", genre)
				break
			}
		}
	}
	if q.Get("type") == "tv" {
		switch q.Get("genre") {
		case "28", "12":
			q.Set("genre", "10759")
		case "14", "878":
			q.Set("genre", "10765")
		case "10749":
			q.Set("genre", "18")
		}
	}
	data, e := c.Browse(ctx, "discover", q)
	if inferred && (e == ErrNotFound || e == ErrInput || e == nil && len(data.(Object)["items"].([]Object)) == 0) {
		p.Filters = original
		p.Page = 1
		return c.basic(ctx, p)
	}
	if e != nil {
		return nil, e
	}
	for _, k := range []string{"genre", "runtime"} {
		if q.Get(k) != "" {
			p.Filters[k] = q.Get(k)
		}
	}
	result := data.(Object)
	result["items"] = ai.rank(ctx, p, result["items"].([]Object))
	return Object{"data": Object{"recommendations": result["items"], "filters": p.Filters, "pages": result["pages"]}}, nil
}

func (c *Catalog) basic(ctx context.Context, p Preferences) (Object, error) {
	return c.recommend(ctx, p, nil)
}
func (c *Catalog) refine(ctx context.Context, q, v url.Values, region, kind, date string) error {
	if q.Get("hidden") == "true" {
		v.Set("vote_count.gte", "100")
		v.Set("vote_count.lte", "850")
		v.Set("vote_average.gte", "7")
	}
	if q.Get("gentler") == "true" {
		v.Set("without_genres", "27,53,10752")
	}
	if cert := q.Get("certificate"); cert != "" && len(cert) <= 15 {
		v.Set("certification_country", region)
		v.Set("certification", cert)
	}
	if decade := q.Get("decade"); decade != "" {
		if !number(decade, 1880, 2100) {
			return ErrInput
		}
		y, _ := strconv.Atoi(decade)
		y -= y % 10
		v.Set(date+".gte", strconv.Itoa(y)+"-01-01")
		v.Set(date+".lte", strconv.Itoa(y+9)+"-12-31")
	}
	for field, param := range map[string]string{"actor": "with_cast", "director": "with_crew", "similar": "with_genres"} {
		name := q.Get(field)
		if name == "" {
			continue
		}
		if len(name) > 120 {
			return ErrInput
		}
		category := "person"
		if field == "similar" {
			category = kind
		}
		var data result
		if err := c.get(ctx, "/search/"+category, url.Values{"query": {name}, "include_adult": {"false"}}, &data); err != nil {
			return err
		}
		if len(data.Results) == 0 {
			return ErrNotFound
		}
		row := data.Results[0]
		if field == "similar" {
			if v.Get("with_genres") == "" {
				ids := []string{}
				for _, g := range arr(row["genre_ids"]) {
					ids = append(ids, fmt.Sprint(g))
				}
				v.Set(param, strings.Join(ids, "|"))
			}
		} else {
			v.Set(param, fmt.Sprint(row["id"]))
		}
	}
	return nil
}
