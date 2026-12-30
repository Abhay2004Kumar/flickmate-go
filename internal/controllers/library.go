package controllers

import (
	"context"
	"errors"
	"flickmate-go/internal/repository"
	"flickmate-go/internal/services"
	"fmt"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"math/rand/v2"
	"net/http"
	"slices"
	"strings"
	"time"
)

type list struct {
	Movies            []ID `bson:"movieIds"`
	TV                []ID `bson:"tvShowIds"`
	Watching, Dropped []string
	Dates             map[string]string `bson:"addedDates"`
	Created           time.Time         `bson:"createdAt"`
}

func (a *API) list(ctx context.Context, user ID, name string) (list, error) {
	l := list{Movies: []ID{}, TV: []ID{}, Watching: []string{}, Dropped: []string{}, Dates: map[string]string{}}
	e := a.DB.Collection(name).FindOne(ctx, M{"userId": user}).Decode(&l)
	if errors.Is(e, mongo.ErrNoDocuments) {
		e = nil
	}
	if l.Dates == nil {
		l.Dates = map[string]string{}
	}
	return l, e
}
func change[T comparable](items []T, value T, add bool) []T {
	out := []T{}
	for _, v := range items {
		if v != value {
			out = append(out, v)
		}
	}
	if add {
		out = append(out, value)
	}
	return out
}
func (a *API) saveList(ctx context.Context, user ID, name string, l list, kind string, target ID, include bool) error {
	if kind == "movie" {
		l.Movies = change(l.Movies, target, include)
	} else {
		l.TV = change(l.TV, target, include)
	}
	fields := M{"movieIds": l.Movies, "tvShowIds": l.TV, "updatedAt": time.Now()}
	if name == "WatchlistEntry" {
		fields["watching"] = l.Watching
		fields["dropped"] = l.Dropped
		fields["addedDates"] = l.Dates
	}
	_, e := a.DB.Collection(name).UpdateOne(ctx, M{"userId": user}, M{"$set": fields, "$setOnInsert": M{"createdAt": time.Now()}}, options.UpdateOne().SetUpsert(true))
	return e
}
func (a *API) setState(ctx context.Context, id ID, key, state string) error {
	if !slices.Contains([]string{"save", "want", "watching", "dropped", "watched", "remove", "unwatch", "favorite", "unfavorite"}, state) {
		return bad
	}
	target, e := a.record(ctx, key, true)
	if e != nil {
		return e
	}
	kind, _, _ := strings.Cut(key, ":")
	return repository.Transaction(ctx, a.DB, func(tx context.Context) error {
		if state == "favorite" || state == "unfavorite" {
			l, e := a.list(tx, id, "FavoriteEntry")
			if e != nil {
				return e
			}
			return a.saveList(tx, id, "FavoriteEntry", l, kind, target, state == "favorite")
		}
		l, e := a.list(tx, id, "WatchlistEntry")
		if e != nil {
			return e
		}
		saved := slices.Contains(l.Movies, target) && kind == "movie" || slices.Contains(l.TV, target) && kind == "tv"
		if state == "save" && saved {
			return nil
		}
		include := state != "remove" && (saved || state != "watched" && state != "unwatch")
		if include && !saved {
			l.Dates[key] = time.Now().UTC().Format(time.RFC3339Nano)
		} else if !include {
			delete(l.Dates, key)
		}
		l.Watching = change(l.Watching, key, state == "watching")
		l.Dropped = change(l.Dropped, key, state == "dropped")
		if e = a.saveList(tx, id, "WatchlistEntry", l, kind, target, include); e != nil {
			return e
		}
		if state == "remove" || state == "save" {
			return nil
		}
		w, e := a.list(tx, id, "WatchedEntry")
		if e != nil {
			return e
		}
		if state == "watched" && !(kind == "movie" && slices.Contains(w.Movies, target) || kind == "tv" && slices.Contains(w.TV, target)) {
			_, field := titleFields(kind)
			if _, e = a.DB.Collection("WatchHistoryEntry").InsertOne(tx, M{"userId": id, field: target, "watchedAt": time.Now(), "progress": 100}); e != nil {
				return e
			}
		}
		return a.saveList(tx, id, "WatchedEntry", w, kind, target, state == "watched")
	})
}
func (a *API) Library(r *http.Request, id ID) (any, error) {
	ctx := r.Context()
	if r.Method == "PUT" {
		var b struct{ Type, State string }
		if decode(r, &b) != nil {
			return nil, bad
		}
		return ok, a.setState(ctx, id, b.Type+":"+r.PathValue("id"), b.State)
	}
	if r.Method == "POST" {
		var b struct{ Keys []string }
		if decode(r, &b) != nil || len(b.Keys) == 0 || len(b.Keys) > 500 {
			return nil, bad
		}
		for _, k := range b.Keys {
			if !services.KeyValid(k) {
				return nil, bad
			}
		}
		kind, n, _ := strings.Cut(b.Keys[rand.IntN(len(b.Keys))], ":")
		if kind == "movie" {
			kind = "movies"
		}
		return M{"url": "/" + kind + "/" + n}, nil
	}
	name := map[string]string{"/api/watchlist": "WatchlistEntry", "/api/watched": "WatchedEntry", "/api/favorites": "FavoriteEntry"}[r.URL.Path]
	l, e := a.list(ctx, id, name)
	if e != nil {
		return nil, e
	}
	w, e := a.list(ctx, id, "WatchedEntry")
	if e != nil {
		return nil, e
	}
	rows := []M{}
	for _, kind := range []string{"movie", "tv"} {
		coll, _ := titleFields(kind)
		ids, seen, title, date := l.Movies, w.Movies, "title", "releaseDate"
		if kind == "tv" {
			ids, seen, title, date = l.TV, w.TV, "name", "firstAirDate"
		}
		if len(ids) == 0 {
			continue
		}
		titles, e := repository.Find[M](ctx, a.DB, coll, M{"_id": M{"$in": ids}})
		if e != nil {
			return nil, e
		}
		for _, t := range titles {
			key := kind + ":" + fmt.Sprint(t["tmdbId"])
			state := "want"
			if slices.Contains(seen, t["_id"].(ID)) {
				state = "watched"
			} else if slices.Contains(l.Watching, key) {
				state = "watching"
			} else if slices.Contains(l.Dropped, key) {
				state = "dropped"
			}
			row := M{"id": t["tmdbId"], "databaseId": t["_id"], "media_type": kind, "title": t[title], "overview": t["overview"], "poster_path": t["posterPath"], "backdrop_path": t["backdropPath"], "genre_ids": bson.A{}, "state": state, "watched": state == "watched", "addedAt": l.Created}
			if d, ok := t[date].(bson.DateTime); ok {
				row["release_date"] = d.Time().UTC().Format(time.DateOnly)
			}
			if d := l.Dates[key]; d != "" {
				row["addedAt"] = d
			}
			rows = append(rows, row)
		}
	}
	return M{"data": rows, "success": true}, nil
}
func (a *API) Reminders(r *http.Request, id ID) (any, error) {
	ctx := r.Context()
	if r.Method == "GET" {
		rows, e := repository.Find[M](ctx, a.DB, "ReleaseReminder", M{"userId": id}, options.Find().SetSort(bson.D{{Key: "due", Value: 1}, {Key: "_id", Value: 1}}).SetLimit(200))
		for _, row := range rows {
			row["id"] = row["_id"]
		}
		return rows, e
	}
	var b struct {
		Key, Kind, Region string
		Remove            bool
	}
	if decode(r, &b) != nil || !services.KeyValid(b.Key) || !strings.HasPrefix(b.Kind, "ott-") && !slices.Contains([]string{"premiere", "tv", "digital", "theatre", "ott"}, b.Kind) || !regionOK(b.Region) {
		return nil, bad
	}
	filter := M{"_id": strings.Join([]string{id.Hex(), b.Key, b.Kind, b.Region}, ":"), "userId": id}
	coll := a.DB.Collection("ReleaseReminder")
	if b.Remove {
		_, e := coll.DeleteOne(ctx, filter)
		return ok, e
	}
	title, due, e := a.due(ctx, b.Kind, b.Key, b.Region)
	if e != nil {
		return nil, e
	}
	if due.Before(time.Now().UTC().Truncate(24 * time.Hour)) {
		return nil, problem{400, "No upcoming date confirmed for this release."}
	}
	_, e = coll.UpdateOne(ctx, filter, M{"$set": M{"title": title, "scheduled": false, "mediaKey": b.Key, "region": b.Region, "kind": b.Kind, "due": due}}, options.UpdateOne().SetUpsert(true))
	return ok, e
}
