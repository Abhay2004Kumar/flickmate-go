package services

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"golang.org/x/sync/errgroup"
	"golang.org/x/sync/singleflight"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

var ErrInput = errors.New("invalid filters")
var ErrNotFound = errors.New("title not found")
var unavailable = errors.New("catalog unavailable")
var keyPattern = regexp.MustCompile("^(movie|tv):[1-9][0-9]{0,8}$")

func KeyValid(key string) bool { return keyPattern.MatchString(key) }

type entry struct {
	data    []byte
	expires time.Time
}
type Catalog struct {
	AI        *Gemini
	base, key string
	http      *http.Client
	mu        sync.Mutex
	cache     map[string]entry
	inflight  singleflight.Group
	slots     chan struct{}
}

func NewCatalog(key string) *Catalog {
	return &Catalog{base: "https://api.tmdb.org/3", key: key, http: &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}, cache: map[string]entry{}, slots: make(chan struct{}, 12)}
}
func (c *Catalog) Configured() bool { return c.key != "" }
func (c *Catalog) get(ctx context.Context, path string, q url.Values, out any) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if c.key == "" {
		return unavailable
	}
	id := path + "?" + q.Encode()
	c.mu.Lock()
	old, hit := c.cache[id]
	c.mu.Unlock()
	if hit && time.Now().Before(old.expires) {
		return json.Unmarshal(old.data, out)
	}
	ch := c.inflight.DoChan(id, func() (any, error) {
		// A cancelling phone must not cancel concurrent requests for the same page.
		timeout, cancel := context.WithTimeout(context.Background(), 12*time.Second)
		defer cancel()
		select {
		case c.slots <- struct{}{}:
			defer func() { <-c.slots }()
		case <-timeout.Done():
			return nil, unavailable
		}
		req, err := http.NewRequestWithContext(timeout, "GET", c.base+id, nil)
		if err != nil {
			return nil, unavailable
		}
		req.Header.Set("Accept", "application/json")
		if strings.Count(c.key, ".") == 2 {
			req.Header.Set("Authorization", "Bearer "+c.key)
		} else {
			v := req.URL.Query()
			v.Set("api_key", c.key)
			req.URL.RawQuery = v.Encode()
		}
		resp, err := c.http.Do(req)
		if err != nil {
			return nil, unavailable
		}
		defer resp.Body.Close()
		if resp.StatusCode == 404 {
			return nil, ErrNotFound
		}
		if resp.StatusCode != 200 {
			return nil, unavailable
		}
		b, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
		if err != nil || !json.Valid(b) {
			return nil, unavailable
		}
		if len(b) < 256<<10 && q.Get("query") == "" {
			c.mu.Lock()
			if len(c.cache) >= 256 {
				for k := range c.cache {
					delete(c.cache, k)
					break
				}
			}
			c.cache[id] = entry{b, time.Now().Add(5 * time.Minute)}
			c.mu.Unlock()
		}
		return b, nil
	})
	select {
	case <-ctx.Done():
		return ctx.Err()
	case result := <-ch:
		if result.Err != nil {
			return result.Err
		}
		return json.Unmarshal(result.Val.([]byte), out)
	}
}

type Object = map[string]any

func arr(v any) []any {
	s, _ := v.([]any)
	if s == nil {
		return []any{}
	}
	return s
}
func obj(v any) Object { o, _ := v.(Object); return o }
func str(v any) string { s, _ := v.(string); return s }
func num(v any) int    { n, _ := v.(float64); return int(n) }
func first(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}
func img(size string, v any) any {
	if p := str(v); strings.HasPrefix(p, "/") {
		return "https://image.tmdb.org/t/p/" + size + p
	}
	return nil
}
func normalize(v Object, kind string) Object {
	kind = first(str(v["media_type"]), kind)
	if (kind != "movie" && kind != "tv") || num(v["id"]) <= 0 || v["adult"] == true {
		return nil
	}
	date := first(str(v["release_date"]), str(v["first_air_date"]))
	var year, release any
	if parsed, err := time.Parse(time.DateOnly, date); err == nil {
		year = parsed.Year()
		release = date
	}
	genres := arr(v["genre_ids"])
	if len(genres) == 0 {
		for _, g := range arr(v["genres"]) {
			genres = append(genres, obj(g)["id"])
		}
	}
	return Object{"id": v["id"], "title": first(str(v["title"]), str(v["name"]), "Untitled"), "mediaType": kind, "overview": str(v["overview"]), "releaseDate": release, "year": year, "posterPath": v["poster_path"], "backdropPath": v["backdrop_path"], "posterUrl": img("w342", v["poster_path"]), "backdropUrl": img("w1280", v["backdrop_path"]), "voteAverage": v["vote_average"], "genreIds": genres}
}
func names(v any) []string {
	out := []string{}
	for _, i := range arr(v) {
		if name := str(obj(i)["name"]); name != "" {
			out = append(out, name)
		}
	}
	return out
}
func (c *Catalog) Title(ctx context.Context, key, region string) (Object, error) {
	if !KeyValid(key) {
		return nil, ErrInput
	}
	kind, id, _ := strings.Cut(key, ":")
	var raw Object
	err := c.get(ctx, "/"+kind+"/"+id, url.Values{"append_to_response": {"credits,videos,watch/providers,recommendations,similar,release_dates,content_ratings,external_ids"}}, &raw)
	if err != nil {
		return nil, err
	}
	m := normalize(raw, kind)
	if m == nil || strconv.Itoa(num(raw["id"])) != id {
		return nil, ErrNotFound
	}
	m["region"] = region
	for k, from := range map[string]string{"status": "status", "runtime": "runtime", "tagline": "tagline", "seasons": "number_of_seasons", "episodes": "number_of_episodes", "budget": "budget", "revenue": "revenue"} {
		m[k] = raw[from]
	}
	m["genres"] = names(raw["genres"])
	m["languages"] = names(raw["spoken_languages"])
	m["countries"] = names(raw["production_countries"])
	m["networks"] = names(raw["networks"])
	m["seasonList"] = arr(raw["seasons"])
	m["imdbId"] = first(str(raw["imdb_id"]), str(obj(raw["external_ids"])["imdb_id"]))
	if times := arr(raw["episode_run_time"]); len(times) > 0 {
		m["runtime"] = times[0]
	}
	for _, v := range arr(obj(raw["videos"])["results"]) {
		video := obj(v)
		if video["site"] == "YouTube" && video["type"] == "Trailer" {
			m["trailer"] = video["key"]
			break
		}
	}
	offer := obj(obj(obj(raw["watch/providers"])["results"])[region])
	m["providers"] = arr(offer["flatrate"])
	m["rent"] = arr(offer["rent"])
	m["watchLink"] = offer["link"]
	for _, k := range []string{"cast", "crew"} {
		list := arr(obj(raw["credits"])[k])
		m[k] = list[:min(30, len(list))]
	}
	for _, country := range []string{region, "US"} {
		for _, v := range arr(obj(raw["content_ratings"])["results"]) {
			if obj(v)["iso_3166_1"] == country && str(obj(v)["rating"]) != "" {
				m["certificate"] = obj(v)["rating"]
			}
		}
		for _, v := range arr(obj(raw["release_dates"])["results"]) {
			if obj(v)["iso_3166_1"] != country {
				continue
			}
			for _, release := range arr(obj(v)["release_dates"]) {
				row := obj(release)
				if cert := str(row["certification"]); cert != "" {
					m["certificate"] = cert
				}
				if d := str(row["release_date"]); country == region && len(d) >= 10 {
					switch num(row["type"]) {
					case 2, 3:
						if x := str(m["theatricalDate"]); x == "" || x < day(0) && d[:10] >= day(0) || d[:10] >= day(0) && d[:10] < x {
							m["theatricalDate"] = d[:10]
						}
					case 4:
						if x := str(m["digitalDate"]); x == "" || x < day(0) && d[:10] >= day(0) || d[:10] >= day(0) && d[:10] < x {
							m["digitalDate"] = d[:10]
						}
					}
				}
			}
		}
		if m["certificate"] != nil {
			break
		}
	}
	seen := map[int]bool{num(raw["id"]): true}
	similar := []Object{}
	for _, src := range []string{"recommendations", "similar"} {
		for _, row := range arr(obj(raw[src])["results"]) {
			n := num(obj(row)["id"])
			if item := normalize(obj(row), kind); item != nil && !seen[n] && len(similar) < 20 {
				seen[n] = true
				similar = append(similar, item)
			}
		}
	}
	m["similar"] = similar
	return m, nil
}

type result struct {
	Results []Object
	Total   int `json:"total_pages"`
}

func day(delta int) string              { return time.Now().UTC().AddDate(0, 0, delta).Format(time.DateOnly) }
func in(s string, items ...string) bool { return slices.Contains(items, s) }
func number(s string, lo, hi int) bool {
	v, e := strconv.Atoi(s)
	return e == nil && v >= lo && v <= hi
}

var countryCode = regexp.MustCompile("^[A-Z]{2}$")
var languageCode = regexp.MustCompile("^[a-z]{2}$")

func (c *Catalog) Browse(ctx context.Context, action string, q url.Values) (any, error) {
	kind := q.Get("type")
	page := first(q.Get("page"), "1")
	region := first(q.Get("market"), q.Get("region"), "IN")
	term := strings.TrimSpace(q.Get("q"))
	year := q.Get("year")
	genre := q.Get("genre")
	if !number(page, 1, 500) || !countryCode.MatchString(region) || !in(kind, "", "movie", "tv", "multi", "all") || len([]rune(term)) > 120 || year != "" && !number(year, 1880, 2100) {
		return nil, ErrInput
	}
	if action == "catalog" {
		action = q.Get("name")
		if !in(action, "week", "india", "top", "new", "gems", "tv", "anime", "soon", "picks", "providers", "title") {
			return nil, ErrInput
		}
		if action == "tv" {
			action = "tvShelf"
		}
	}
	if action == "title" {
		return c.Title(ctx, kind+":"+q.Get("id"), region)
	}
	if action == "anime" {
		return c.anime(ctx, q)
	}
	if genre != "" && !number(genre, 1, 99999) {
		return nil, ErrInput
	}
	v := url.Values{"page": {page}, "include_adult": {"false"}}
	path := "/discover/movie"
	switch action {
	case "week", "trending":
		period := first(q.Get("time"), "week")
		if !in(period, "week", "day") {
			return nil, ErrInput
		}
		path = "/trending/" + first(kind, "all") + "/" + period
	case "india":
		kind = "movie"
		v.Set("with_origin_country", "IN")
		v.Set("primary_release_date.lte", day(0))
	case "top":
		kind = "movie"
		path = "/movie/top_rated"
	case "new":
		kind = "movie"
		v.Set("primary_release_date.gte", day(-40))
		v.Set("primary_release_date.lte", day(0))
	case "gems":
		kind = "movie"
		v.Set("vote_count.gte", "100")
		v.Set("vote_count.lte", "850")
		v.Set("vote_average.gte", "7.3")
	case "soon":
		kind = "movie"
		v.Set("region", region)
		v.Set("with_release_type", "2|3")
		v.Set("release_date.gte", day(1))
		v.Set("release_date.lte", day(120))
	case "picks":
		kind = "movie"
		v.Set("vote_count.gte", "1200")
		v.Set("vote_average.gte", "7.6")
		v.Set("sort_by", "vote_average.desc")
		v.Set("primary_release_date.gte", day(-1825))
	case "movies", "tv", "tvShelf":
		kind = "movie"
		if action != "movies" {
			kind = "tv"
		}
		category := first(q.Get("category"), "popular")
		if !in(category, "popular", "top_rated") && !(kind == "movie" && in(category, "now_playing", "upcoming") || kind == "tv" && in(category, "airing_today", "on_the_air")) {
			return nil, ErrInput
		}
		path = "/" + kind + "/" + category
		if kind == "movie" {
			v.Set("region", region)
		}
	case "providers":
		if !in(kind, "", "movie", "tv") {
			return nil, ErrInput
		}
		var data result
		if e := c.get(ctx, "/watch/providers/"+first(kind, "movie"), url.Values{"watch_region": {region}}, &data); e != nil {
			return nil, e
		}
		if data.Results == nil {
			return []Object{}, nil
		}
		return data.Results, nil
	case "search", "people":
		if term == "" {
			return nil, ErrInput
		}
		kind = first(kind, "multi")
		if action == "people" {
			kind = "person"
		}
		path = "/search/" + kind
		v.Set("query", term)
	case "discover":
		kind = first(kind, "movie")
		if !in(kind, "movie", "tv") {
			return nil, ErrInput
		}
		path = "/discover/" + kind
		date := "primary_release_date"
		if kind == "tv" {
			date = "first_air_date"
		}
		sort := map[string]string{"popular": "popularity.desc", "latest": date + ".desc", "top": "vote_average.desc"}[first(q.Get("sort"), "popular")]
		if sort == "" {
			return nil, ErrInput
		}
		v.Set("sort_by", sort)
		if q.Get("sort") == "top" {
			v.Set("vote_count.gte", "100")
		}
		if q.Get("sort") == "latest" {
			v.Set(date+".lte", day(0))
		}
		if year != "" {
			v.Set(map[string]string{"movie": "primary_release_year", "tv": "first_air_date_year"}[kind], year)
		}
		for field, param := range map[string]string{"genre": "with_genres", "language": "with_original_language", "country": "with_origin_country", "runtime": "with_runtime.lte", "provider": "with_watch_providers"} {
			if x := q.Get(field); x != "" {
				if field == "language" && !languageCode.MatchString(x) || field == "country" && !countryCode.MatchString(x) || field == "runtime" && !number(x, 1, 600) || field == "provider" && !number(x, 1, 999999) {
					return nil, ErrInput
				}
				v.Set(param, x)
			}
		}
		if q.Get("provider") != "" {
			v.Set("watch_region", region)
		}
		if err := c.refine(ctx, q, v, region, kind, date); err != nil {
			return nil, err
		}
	case "streaming":
		mode := first(q.Get("mode"), "popular")
		if !in(mode, "popular", "week", "shows", "theatre", "digital", "tv", "ott") {
			return nil, ErrInput
		}
		kind = "movie"
		if in(mode, "tv", "shows") {
			kind = "tv"
		}
		path = "/discover/" + kind
		if in(mode, "popular", "shows", "week", "ott") {
			v.Set("watch_region", region)
			v.Set("with_watch_monetization_types", "flatrate")
			if ids := q.Get("services"); ids != "" {
				services := strings.Split(ids, ",")
				if len(services) > 25 {
					return nil, ErrInput
				}
				for _, s := range services {
					if !number(s, 1, 999999) {
						return nil, ErrInput
					}
				}
				v.Set("with_watch_providers", strings.Join(services, "|"))
			}
		}
		if !in(mode, "popular", "shows") {
			start, end := day(1), day(120)
			if month := q.Get("month"); month != "" {
				d, e := time.Parse("2006-01", month)
				if e != nil {
					return nil, ErrInput
				}
				start = d.Format(time.DateOnly)
				end = d.AddDate(0, 1, -1).Format(time.DateOnly)
			}
			if mode == "week" {
				start, end = day(-6), day(0)
			}
			field := "release_date"
			if kind == "tv" {
				field = "first_air_date"
			} else {
				v.Set("region", region)
				v.Set("with_release_type", "4")
				if mode == "theatre" {
					v.Set("with_release_type", "2|3")
				}
			}
			v.Set(field+".gte", start)
			v.Set(field+".lte", end)
			v.Set("sort_by", field+".asc")
		}
	default:
		return nil, ErrInput
	}
	var data result
	if err := c.get(ctx, path, v, &data); err != nil {
		return nil, err
	}
	items := []Object{}
	for _, row := range data.Results {
		if action == "people" {
			if row["adult"] != true {
				items = append(items, Object{"id": row["id"], "name": row["name"], "department": row["known_for_department"], "profileUrl": img("w185", row["profile_path"])})
			}
			continue
		}
		m := normalize(row, kind)
		if m == nil {
			continue
		}
		if action == "search" && (year != "" && fmt.Sprint(m["year"]) != year || genre != "" && !hasGenre(row, genre)) {
			continue
		}
		items = append(items, m)
	}
	if action == "streaming" && in(q.Get("mode"), "digital", "theatre", "week") {
		var err error
		items, err = c.regional(ctx, items, region, q.Get("mode"), v.Get("release_date.gte"), v.Get("release_date.lte"))
		if err != nil {
			return nil, err
		}
	}
	return Object{"items": items, "pages": max(1, min(500, data.Total))}, nil
}
func hasGenre(row Object, g string) bool {
	for _, v := range arr(row["genre_ids"]) {
		if fmt.Sprint(v) == g {
			return true
		}
	}
	return false
}
func (c *Catalog) anime(ctx context.Context, q url.Values) (any, error) {
	genres := map[string][2]string{"Action": {"28", "10759"}, "Adventure": {"12", "10759"}, "Comedy": {"35", "35"}, "Crime": {"80", "80"}, "Drama": {"18", "18"}, "Family": {"10751", "10751"}, "Fantasy": {"14", "10765"}, "Mystery": {"9648", "9648"}, "Sci-Fi": {"878", "10765"}}
	term := strings.TrimSpace(q.Get("q"))
	genre := q.Get("genre")
	year := q.Get("year")
	pg, _ := strconv.Atoi(first(q.Get("page"), "1"))
	span := 1
	if term != "" {
		span = 2
	}
	if !in(q.Get("type"), "", "tv", "movie") || genre != "" && genres[genre][0] == "" || pg*span > 500 {
		return nil, ErrInput
	}
	var groups [2][]Object
	var totals [2]int
	group, child := errgroup.WithContext(ctx)
	for i, kind := range []string{"movie", "tv"} {
		if q.Get("type") != "" && q.Get("type") != kind {
			continue
		}
		group.Go(func() error {
			g := genres[genre][i]
			params := url.Values{"include_adult": {"false"}}
			path := "/discover/" + kind
			if term != "" {
				path = "/search/" + kind
				params.Set("query", term)
			} else {
				params.Set("with_original_language", "ja")
				params.Set("with_genres", "16")
				if g != "" && g != "16" {
					params.Set("with_genres", "16,"+g)
				}
			}
			if year != "" {
				params.Set([]string{"primary_release_year", "first_air_date_year"}[i], year)
			}
			for offset := 1; offset <= span; offset++ {
				pos := (pg-1)*span + offset
				params.Set("page", strconv.Itoa(pos))
				var data result
				if e := c.get(child, path, params, &data); e != nil {
					return e
				}
				totals[i] = max(totals[i], (min(500, data.Total)+span-1)/span)
				for _, row := range data.Results {
					if row["original_language"] != "ja" || !hasGenre(row, "16") || g != "" && !hasGenre(row, g) {
						continue
					}
					if m := normalize(row, kind); m != nil && (year == "" || fmt.Sprint(m["year"]) == year) {
						groups[i] = append(groups[i], m)
					}
				}
				if pos >= data.Total {
					break
				}
			}
			return nil
		})
	}
	if err := group.Wait(); err != nil {
		return nil, err
	}
	pages := max(1, totals[0], totals[1])
	items := []Object{}
	seen := map[string]bool{}
	for i := 0; i < max(len(groups[0]), len(groups[1])); i++ {
		for _, rows := range groups {
			if i < len(rows) {
				m := rows[i]
				key := fmt.Sprint(m["mediaType"], m["id"])
				if !seen[key] {
					items = append(items, m)
					seen[key] = true
				}
			}
		}
	}
	return Object{"items": items, "pages": pages}, nil
}
func (c *Catalog) Person(ctx context.Context, id string, page int) (Object, error) {
	if !number(id, 1, 999999999) {
		return nil, ErrInput
	}
	var data Object
	if e := c.get(ctx, "/person/"+id, url.Values{"append_to_response": {"combined_credits"}}, &data); e != nil {
		return nil, e
	}
	if data["adult"] == true {
		return nil, ErrNotFound
	}
	items := []Object{}
	seen := map[string]bool{}
	for _, group := range []string{"cast", "crew"} {
		for _, v := range arr(obj(data["combined_credits"])[group]) {
			if m := normalize(obj(v), ""); m != nil {
				key := fmt.Sprint(m["mediaType"], m["id"])
				if !seen[key] {
					seen[key] = true
					items = append(items, m)
				}
			}
		}
	}
	return Object{"id": data["id"], "name": data["name"], "profileUrl": img("w185", data["profile_path"]), "department": data["known_for_department"], "pages": (len(items) + 19) / 20, "items": items[min(len(items), (page-1)*20):min(len(items), page*20)]}, nil
}
