package controllers

import (
	"context"
	"flickmate-go/internal/repository"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"net/http"
	"strconv"
	"strings"
	"time"
)

var platforms = map[string]string{"8": "NETFLIX", "1796": "NETFLIX", "9": "AMAZON_PRIME", "119": "AMAZON_PRIME", "2100": "AMAZON_PRIME", "337": "DISNEY_PLUS", "122": "DISNEY_PLUS", "15": "HULU", "384": "HBO_MAX", "1899": "HBO_MAX", "350": "APPLE_TV", "531": "PARAMOUNT_PLUS", "386": "PEACOCK", "387": "PEACOCK"}

func (a *API) schedulePage(r *http.Request) (any, error) {
	ctx := r.Context()
	q := r.URL.Query()
	pg, e := pageOf(r)
	if e != nil {
		return nil, e
	}
	region := q.Get("market")
	if region == "" {
		region = "IN"
	}
	if !regionOK(region) {
		return nil, bad
	}
	today := time.Now().UTC().Truncate(24 * time.Hour)
	start, end := today.AddDate(0, 0, 1), today.AddDate(0, 0, 121)
	if month := q.Get("month"); month != "" {
		start, e = time.Parse("2006-01", month)
		if e != nil {
			return nil, bad
		}
		end = start.AddDate(0, 1, 0)
	}
	where := M{"region": region, "availableFrom": M{"$gte": start, "$lt": end}}
	if services := q.Get("services"); services != "" {
		ids := strings.Split(services, ",")
		if len(ids) > 25 {
			return nil, bad
		}
		names := []string{}
		for _, v := range ids {
			if _, e := strconv.Atoi(v); e != nil {
				return nil, bad
			}
			if platforms[v] != "" {
				names = append(names, platforms[v])
			}
		}
		where["platform"] = M{"$in": names}
	}
	total, e := a.DB.Collection("StreamingAvailability").CountDocuments(ctx, where)
	if e != nil {
		return nil, e
	}
	if total == 0 {
		return M{"items": []M{}, "pages": 0}, nil
	}
	rows, e := repository.Find[M](ctx, a.DB, "StreamingAvailability", where, options.Find().SetSort(bson.D{{Key: "availableFrom", Value: 1}, {Key: "_id", Value: 1}}).SetSkip(int64(pg-1)*20).SetLimit(20))
	if e != nil {
		return nil, e
	}
	indexed := map[ID]M{}
	for _, kind := range []string{"movie", "tv"} {
		coll, field := titleFields(kind)
		ids := []ID{}
		for _, row := range rows {
			if v, ok := row[field].(ID); ok {
				ids = append(ids, v)
			}
		}
		if len(ids) == 0 {
			continue
		}
		titles, e := repository.Find[M](ctx, a.DB, coll, M{"_id": M{"$in": ids}})
		if e != nil {
			return nil, e
		}
		for _, t := range titles {
			title := t["title"]
			if kind == "tv" {
				title = t["name"]
			}
			for _, row := range rows {
				if row[field] != t["_id"] || t["tmdbId"] == nil {
					continue
				}
				provider, _ := row["platform"].(string)
				d, ok := row["availableFrom"].(bson.DateTime)
				if !ok {
					continue
				}
				indexed[row["_id"].(ID)] = M{"scheduleId": row["_id"], "provider": strings.ReplaceAll(provider, "_", " "), "title": title, "id": t["tmdbId"], "mediaType": kind, "genreIds": []int{}, "releaseDate": d.Time().UTC().Format(time.DateOnly)}
			}
		}
	}
	items := []M{}
	for _, r := range rows {
		if m := indexed[r["_id"].(ID)]; m != nil {
			items = append(items, m)
		}
	}
	return M{"items": items, "pages": (total + 19) / 20}, nil
}
func (a *API) due(ctx context.Context, kind, key, region string) (string, time.Time, error) {
	if strings.HasPrefix(kind, "ott-") {
		sid, e := bson.ObjectIDFromHex(strings.TrimPrefix(kind, "ott-"))
		if e != nil {
			return "", time.Time{}, bad
		}
		target, e := a.record(ctx, key, false)
		if e != nil {
			return "", time.Time{}, e
		}
		media, _, _ := strings.Cut(key, ":")
		coll, field := titleFields(media)
		var schedule struct {
			Due time.Time `bson:"availableFrom"`
		}
		if e = a.DB.Collection("StreamingAvailability").FindOne(ctx, M{"_id": sid, field: target, "region": region}).Decode(&schedule); e != nil {
			return "", time.Time{}, e
		}
		var t struct{ Title, Name string }
		if e = a.DB.Collection(coll).FindOne(ctx, M{"_id": target}).Decode(&t); e != nil {
			return "", time.Time{}, e
		}
		if media == "tv" {
			t.Title = t.Name
		}
		return t.Title, schedule.Due, nil
	}
	if kind == "tv" && !strings.HasPrefix(key, "tv:") {
		return "", time.Time{}, bad
	}
	m, e := a.Catalog.Title(ctx, key, region)
	if e != nil {
		return "", time.Time{}, e
	}
	field := "releaseDate"
	if kind == "digital" || kind == "ott" {
		field = "digitalDate"
	} else if kind == "theatre" {
		field = "theatricalDate"
	}
	date, _ := m[field].(string)
	d, e := time.Parse(time.DateOnly, date)
	if e != nil {
		return "", time.Time{}, problem{400, "No upcoming date confirmed for this release."}
	}
	return m["title"].(string), d, nil
}
