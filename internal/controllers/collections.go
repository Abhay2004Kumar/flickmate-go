package controllers

import (
	"flickmate-go/internal/repository"
	"flickmate-go/internal/services"
	"fmt"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

func (a *API) Collections(r *http.Request, id ID) (any, error) {
	ctx := r.Context()
	coll := a.DB.Collection("Collection")
	q := r.URL.Query()
	if r.Method == "POST" {
		var b struct {
			Action, Key, Name string
			ID                ID
			IsPublic          bool
			Keys              []string
		}
		if decode(r, &b) != nil {
			return nil, bad
		}
		filter := M{"userId": id, "_id": b.ID}
		fields := M{"updatedAt": time.Now()}
		if b.Action == "create" || b.Action == "update" {
			if !valid(b.Name, 90) {
				return nil, bad
			}
			fields["name"] = strings.TrimSpace(b.Name)
			fields["isPublic"] = b.IsPublic
		}
		switch b.Action {
		case "create":
			keys := []string{}
			if b.Key != "" {
				if _, e := a.record(ctx, b.Key, true); e != nil {
					return nil, e
				}
				keys = append(keys, b.Key)
			}
			fields["userId"] = id
			fields["mediaKeys"] = keys
			res, e := coll.InsertOne(ctx, fields)
			if e != nil {
				return nil, e
			}
			return M{"id": res.InsertedID}, nil
		case "delete":
			res, e := coll.DeleteOne(ctx, filter)
			if e != nil {
				return nil, e
			}
			if res.DeletedCount == 0 {
				return nil, missing
			}
			return ok, nil
		case "add", "remove", "order":
			var row struct {
				Keys []string `bson:"mediaKeys"`
			}
			if e := coll.FindOne(ctx, filter).Decode(&row); e != nil {
				return nil, e
			}
			filter["mediaKeys"] = row.Keys
			if b.Action == "order" {
				left, right := slices.Clone(row.Keys), slices.Clone(b.Keys)
				slices.Sort(left)
				slices.Sort(right)
				if b.Keys == nil || !slices.Equal(left, right) {
					return nil, bad
				}
				fields["mediaKeys"] = b.Keys
			} else {
				if !services.KeyValid(b.Key) {
					return nil, bad
				}
				if b.Action == "add" {
					if len(row.Keys) >= 200 {
						return nil, bad
					}
					if _, e := a.record(ctx, b.Key, true); e != nil {
						return nil, e
					}
				}
				fields["mediaKeys"] = change(row.Keys, b.Key, b.Action == "add")
			}
		case "update":
		default:
			return nil, bad
		}
		res, e := coll.UpdateOne(ctx, filter, M{"$set": fields})
		if e != nil {
			return nil, e
		}
		if res.MatchedCount == 0 {
			return nil, missing
		}
		return ok, nil
	}
	if q.Has("list") {
		return a.sharedList(r, id)
	}
	pg, e := pageOf(r)
	if e != nil {
		return nil, e
	}
	filter := M{"isPublic": true}
	if q.Has("owner") {
		owner, e := bson.ObjectIDFromHex(q.Get("owner"))
		if e != nil {
			return nil, bad
		}
		filter["userId"] = owner
		if owner == id && !id.IsZero() {
			delete(filter, "isPublic")
		}
	}
	if term := q.Get("q"); term != "" {
		if len(term) > 150 {
			return nil, bad
		}
		filter["name"] = M{"$regex": regexp.QuoteMeta(term), "$options": "i"}
	}
	if q.Has("id") {
		cid, e := bson.ObjectIDFromHex(q.Get("id"))
		if e != nil {
			return nil, bad
		}
		filter = M{"_id": cid, "$or": bson.A{M{"isPublic": true}, M{"userId": id}}}
	}
	rows, e := repository.Find[M](ctx, a.DB, "Collection", filter, options.Find().SetSort(bson.D{{Key: "updatedAt", Value: -1}, {Key: "_id", Value: -1}}).SetSkip(int64(pg-1)*24).SetLimit(24))
	if e != nil {
		return nil, e
	}
	if e = a.authors(ctx, rows); e != nil {
		return nil, e
	}
	if !q.Has("id") {
		return rows, nil
	}
	if len(rows) == 0 {
		return nil, missing
	}
	row := rows[0]
	keys, _ := row["mediaKeys"].(bson.A)
	items := []M{}
	byKey := map[string]M{}
	for _, kind := range []string{"movie", "tv"} {
		ids := []int{}
		for _, key := range keys {
			v, _ := key.(string)
			k, n, _ := strings.Cut(v, ":")
			if k == kind {
				number, _ := strconv.Atoi(n)
				ids = append(ids, number)
			}
		}
		if len(ids) == 0 {
			continue
		}
		name, _ := titleFields(kind)
		titles, e := repository.Find[M](ctx, a.DB, name, M{"tmdbId": M{"$in": ids}})
		if e != nil {
			return nil, e
		}
		for _, t := range titles {
			title := t["title"]
			if kind == "tv" {
				title = t["name"]
			}
			byKey[kind+":"+fmt.Sprint(t["tmdbId"])] = M{"id": t["tmdbId"], "title": title, "mediaType": kind, "genreIds": []int{}, "overview": t["overview"], "posterPath": t["posterPath"], "backdropPath": t["backdropPath"]}
		}
	}
	for _, k := range keys {
		if m := byKey[fmt.Sprint(k)]; m != nil {
			items = append(items, m)
		}
	}
	row["items"] = items
	return row, nil
}
