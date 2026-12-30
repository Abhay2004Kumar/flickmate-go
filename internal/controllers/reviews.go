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
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
)

var choices = []string{"Masterpiece", "Worth Watching", "Casual Watch", "Skip"}

func (a *API) saveVote(ctx context.Context, id ID, key, choice string, titles ...services.Object) error {
	fields := M{"mediaKey": key, "userId": id, "choice": choice, "updatedAt": time.Now()}
	if len(titles) > 0 {
		fields["genres"] = titles[0]["genres"]
		fields["title"] = titles[0]["title"]
	}
	_, e := a.DB.Collection("Verdict").UpdateOne(ctx, M{"_id": id.Hex() + ":" + key}, M{"$set": fields}, options.UpdateOne().SetUpsert(true))
	return e
}
func (a *API) Verdict(r *http.Request, id ID) (any, error) {
	ctx := r.Context()
	q := r.URL.Query()
	if r.Method == "POST" {
		var b struct{ Key, Choice string }
		if decode(r, &b) != nil || !services.KeyValid(b.Key) || !slices.Contains(choices, b.Choice) {
			return nil, bad
		}
		title, e := a.Catalog.Title(ctx, b.Key, "IN")
		if e != nil {
			return nil, e
		}
		return ok, a.saveVote(ctx, id, b.Key, b.Choice, title)
	}
	keys := []string{q.Get("key")}
	batch := q.Has("keys")
	if batch {
		keys = strings.Split(q.Get("keys"), ",")
	}
	if len(keys) > 60 {
		return nil, bad
	}
	for _, k := range keys {
		if !services.KeyValid(k) {
			return nil, bad
		}
	}
	votes := a.DB.Collection("Verdict")
	cur, e := votes.Aggregate(ctx, bson.A{
		M{"$match": M{"mediaKey": M{"$in": keys}, "choice": M{"$in": choices}}},
		M{"$group": M{"_id": M{"key": "$mediaKey", "choice": "$choice"}, "count": M{"$sum": 1}}},
	})
	if e != nil {
		return nil, e
	}
	defer cur.Close(ctx)
	counts := map[string]map[string]int{}
	for cur.Next(ctx) {
		var row struct {
			Group struct{ Key, Choice string } `bson:"_id"`
			Count int
		}
		if e = cur.Decode(&row); e != nil {
			return nil, e
		}
		if counts[row.Group.Key] == nil {
			counts[row.Group.Key] = map[string]int{}
		}
		counts[row.Group.Key][row.Group.Choice] = row.Count
	}
	if e = cur.Err(); e != nil {
		return nil, e
	}
	if batch {
		return counts, nil
	}
	result := M{"counts": M{}}
	if values := counts[keys[0]]; values != nil {
		result["counts"] = values
	}
	if !id.IsZero() {
		var mine struct{ Choice string }
		e = votes.FindOne(ctx, M{"_id": id.Hex() + ":" + keys[0]}).Decode(&mine)
		if e == nil {
			result["mine"] = mine.Choice
		} else if !errors.Is(e, mongo.ErrNoDocuments) {
			return nil, e
		}
	}
	return result, nil
}
func titleFields(kind string) (string, string) {
	if kind == "movie" {
		return "Movie", "movieId"
	}
	return "TVShow", "tvShowId"
}

// Only accept title metadata from the catalog, never a caller-supplied database ID.
func (a *API) record(ctx context.Context, key string, create bool) (ID, error) {
	if !services.KeyValid(key) {
		return ID{}, bad
	}
	kind, n, _ := strings.Cut(key, ":")
	tmdb, _ := strconv.Atoi(n)
	collection, _ := titleFields(kind)
	titles := a.DB.Collection(collection)
	var row struct {
		ID ID `bson:"_id"`
	}
	match := M{"tmdbId": tmdb}
	e := titles.FindOne(ctx, match).Decode(&row)
	if !create || !errors.Is(e, mongo.ErrNoDocuments) {
		return row.ID, e
	}
	m, e := a.Catalog.Title(ctx, key, "IN")
	if e != nil {
		return ID{}, e
	}
	now := time.Now()
	fields := M{"tmdbId": tmdb, "posterPath": m["posterPath"], "backdropPath": m["backdropPath"], "overview": m["overview"], "averageRating": m["voteAverage"], "totalRatings": 0, "totalReviews": 0, "popularity": 0, "genreIds": bson.A{}, "languages": m["languages"], "countries": m["countries"], "createdAt": now, "updatedAt": now}
	if m["imdbId"] != "" {
		fields["imdbId"] = m["imdbId"]
	}
	d, _ := m["releaseDate"].(string)
	date, err := time.Parse(time.DateOnly, d)
	if kind == "movie" {
		fields["title"] = m["title"]
		fields["status"] = "RELEASED"
		fields["runtime"] = m["runtime"]
		if err == nil {
			fields["releaseDate"] = date
		}
	} else {
		fields["name"] = m["title"]
		fields["status"] = "RETURNING_SERIES"
		fields["episodeRunTime"] = bson.A{}
		fields["networks"] = m["networks"]
		fields["numberOfSeasons"] = m["seasons"]
		fields["numberOfEpisodes"] = m["episodes"]
		if err == nil {
			fields["firstAirDate"] = date
		}
	}
	e = titles.FindOneAndUpdate(ctx, match, M{"$setOnInsert": fields}, options.FindOneAndUpdate().SetUpsert(true).SetReturnDocument(options.After)).Decode(&row)
	return row.ID, e
}
func (a *API) authors(ctx context.Context, rows []M) error {
	ids := []ID{}
	for _, row := range rows {
		if id, ok := row["userId"].(ID); ok {
			ids = append(ids, id)
		}
		row["id"] = row["_id"]
		delete(row, "_id")
	}
	if len(ids) == 0 {
		return nil
	}
	members, e := repository.Find[M](ctx, a.DB, "User", M{"_id": M{"$in": ids}}, options.Find().SetProjection(M{"name": 1, "username": 1, "image": 1}))
	if e != nil {
		return e
	}
	byID := map[ID]M{}
	for _, u := range members {
		id := u["_id"].(ID)
		u["id"] = id
		delete(u, "_id")
		byID[id] = u
	}
	for _, row := range rows {
		if uid, ok := row["userId"].(ID); ok {
			row["user"] = byID[uid]
		}
	}
	return nil
}
func (a *API) Reviews(r *http.Request, id ID) (any, error) {
	if r.PathValue("title") == "comments" {
		return a.Comments(r, id)
	}
	kind := r.PathValue("id")
	key := kind + ":" + r.PathValue("title")
	if !services.KeyValid(key) {
		return nil, bad
	}
	ctx := r.Context()
	target, e := a.record(ctx, key, false)
	if e != nil && !errors.Is(e, mongo.ErrNoDocuments) {
		return nil, e
	}
	_, field := titleFields(kind)
	return a.feed(r, id, M{field: target}, key)
}
func (a *API) feed(r *http.Request, id ID, filter M, key string) (any, error) {
	ctx := r.Context()
	pg, e := pageOf(r)
	if e != nil {
		return nil, e
	}
	limit := 10
	if key == "" {
		limit = 12
	}
	if raw := r.URL.Query().Get("limit"); raw != "" {
		limit, e = strconv.Atoi(raw)
		if e != nil || limit < 1 || limit > 50 {
			return nil, bad
		}
	}
	reviews := a.DB.Collection("Review")
	var mine any
	if !id.IsZero() && key != "" {
		var row M
		q := M{"userId": id}
		for k, v := range filter {
			q[k] = v
		}
		e = reviews.FindOne(ctx, q).Decode(&row)
		if e == nil {
			mine = M{"id": row["_id"], "title": row["title"], "content": row["content"], "isSpoiler": row["isSpoiler"]}
			if row["hidden"] == true {
				mine = M{"hidden": true}
			}
		} else if !errors.Is(e, mongo.ErrNoDocuments) {
			return nil, e
		}
	}
	filter["hidden"] = M{"$ne": true}
	total, e := reviews.CountDocuments(ctx, filter)
	if e != nil {
		return nil, e
	}
	rows, e := repository.Find[M](ctx, a.DB, "Review", filter, options.Find().SetSort(bson.D{{Key: "createdAt", Value: -1}, {Key: "_id", Value: -1}}).SetSkip(int64((pg-1)*limit)).SetLimit(int64(limit)))
	if e != nil {
		return nil, e
	}
	if e = a.authors(ctx, rows); e != nil {
		return nil, e
	}
	if len(rows) > 0 {
		if e = a.enrich(ctx, id, rows, key); e != nil {
			return nil, e
		}
	}
	if key == "" {
		return rows, nil
	}
	return M{"reviews": rows, "mine": mine, "pagination": M{"page": pg, "limit": limit, "total": total, "totalPages": (int(total) + limit - 1) / limit}, "stats": M{"totalReviews": total}}, nil
}
func (a *API) enrich(ctx context.Context, id ID, rows []M, key string) error {
	keys := map[ID]string{}
	if key == "" {
		for _, kind := range []string{"movie", "tv"} {
			name, field := titleFields(kind)
			ids := []ID{}
			for _, r := range rows {
				if v, ok := r[field].(ID); ok {
					ids = append(ids, v)
				}
			}
			if len(ids) == 0 {
				continue
			}
			titles, e := repository.Find[M](ctx, a.DB, name, M{"_id": M{"$in": ids}}, options.Find().SetProjection(M{"tmdbId": 1, "name": 1, "title": 1}))
			if e != nil {
				return e
			}
			for _, t := range titles {
				for _, r := range rows {
					if r[field] == t["_id"] {
						r[strings.TrimSuffix(field, "Id")] = t
						keys[r["id"].(ID)] = kind + ":" + fmt.Sprint(t["tmdbId"])
					}
				}
			}
		}
	}
	votes := []string{}
	ids := []ID{}
	byID := map[ID]M{}
	for _, r := range rows {
		rid := r["id"].(ID)
		ids = append(ids, rid)
		byID[rid] = r
		if key != "" {
			keys[rid] = key
		}
		uid, _ := r["userId"].(ID)
		votes = append(votes, uid.Hex()+":"+keys[rid])
		r["helpfulCount"] = 0
		r["likesCount"] = 0
		r["commentsCount"] = 0
		r["isLiked"] = false
		r["helpful"] = false
	}
	vs, e := repository.Find[M](ctx, a.DB, "Verdict", M{"_id": M{"$in": votes}})
	if e != nil {
		return e
	}
	for i, k := range votes {
		for _, v := range vs {
			if v["_id"] == k {
				rows[i]["verdict"] = v["choice"]
			}
		}
	}
	for name, field := range map[string]string{"Comment": "commentsCount", "Like": "likesCount", "HelpfulVote": "helpfulCount"} {
		cursor, e := a.DB.Collection(name).Aggregate(ctx, bson.A{M{"$match": M{"reviewId": M{"$in": ids}}}, M{"$group": M{"_id": "$reviewId", "count": M{"$sum": 1}, "mine": M{"$max": M{"$eq": bson.A{"$userId", id}}}}}})
		if e != nil {
			return e
		}
		var groups []struct {
			ID    ID `bson:"_id"`
			Count int
			Mine  bool
		}
		if e = cursor.All(ctx, &groups); e != nil {
			return e
		}
		for _, g := range groups {
			r := byID[g.ID]
			r[field] = g.Count
			if name == "Like" {
				r["isLiked"] = g.Mine
			}
			if name == "HelpfulVote" {
				r["helpful"] = g.Mine
			}
		}
	}
	return nil
}
func (a *API) WriteReview(r *http.Request, id ID) (any, error) {
	ctx := r.Context()
	reviews := a.DB.Collection("Review")
	var b struct {
		MovieID, TVShowID       int
		Title, Content, Verdict string
		IsSpoiler               bool
	}
	rid := bson.NewObjectID()
	if r.Method != "POST" {
		var e error
		rid, e = bson.ObjectIDFromHex(r.PathValue("id"))
		if e != nil {
			return nil, bad
		}
	}
	if r.Method == "DELETE" {
		return ok, repository.Transaction(ctx, a.DB, func(tx context.Context) error {
			res, e := reviews.DeleteOne(tx, M{"_id": rid, "userId": id})
			if e != nil {
				return e
			}
			if res.DeletedCount == 0 {
				return missing
			}
			for _, n := range []string{"Comment", "Like", "HelpfulVote", "ReviewReport"} {
				if _, e = a.DB.Collection(n).DeleteMany(tx, M{"reviewId": rid}); e != nil {
					return e
				}
			}
			return nil
		})
	}
	if decode(r, &b) != nil || !valid(b.Content, 4000) || len([]rune(b.Title)) > 220 || b.Verdict != "" && !slices.Contains(choices, b.Verdict) || (b.MovieID == 0) == (b.TVShowID == 0) {
		return nil, bad
	}
	kind, n := "movie", b.MovieID
	if b.TVShowID != 0 {
		kind, n = "tv", b.TVShowID
	}
	key := kind + ":" + strconv.Itoa(n)
	target, e := a.record(ctx, key, true)
	if e != nil {
		return nil, e
	}
	_, field := titleFields(kind)
	match := M{field: target, "userId": id}
	now := time.Now()
	fields := M{"title": strings.TrimSpace(b.Title), "content": strings.TrimSpace(b.Content), "isSpoiler": b.IsSpoiler, "updatedAt": now}
	e = repository.Transaction(ctx, a.DB, func(tx context.Context) error {
		if r.Method == "POST" {
			// Serialize competing first reviews for this member even on a Prisma database without a unique review index.
			if _, err := a.DB.Collection("User").UpdateOne(tx, M{"_id": id}, M{"$currentDate": M{"lastActive": true}}); err != nil {
				return err
			}
			err := reviews.FindOne(tx, match).Err()
			if err == nil {
				return problem{409, "You already reviewed this title."}
			}
			if !errors.Is(err, mongo.ErrNoDocuments) {
				return err
			}
			row := M{"_id": rid, "userId": id, field: target, "createdAt": now, "isVerified": false, "isCritic": false, "likesCount": 0, "commentsCount": 0}
			for k, v := range fields {
				row[k] = v
			}
			if _, err = reviews.InsertOne(tx, row); err != nil {
				return err
			}
		} else {
			match["_id"] = rid
			match["hidden"] = M{"$ne": true}
			res, err := reviews.UpdateOne(tx, match, M{"$set": fields})
			if err != nil {
				return err
			}
			if res.MatchedCount == 0 {
				return missing
			}
		}
		if b.Verdict != "" {
			return a.saveVote(tx, id, key, b.Verdict)
		}
		return nil
	})
	return M{"id": rid, "success": true}, e
}
func (a *API) Comments(r *http.Request, id ID) (any, error) {
	rid, e := bson.ObjectIDFromHex(r.PathValue("id"))
	if e != nil {
		return nil, bad
	}
	ctx := r.Context()
	if e = a.DB.Collection("Review").FindOne(ctx, M{"_id": rid, "hidden": M{"$ne": true}}).Err(); e != nil {
		return nil, e
	}
	if r.Method == "POST" {
		var b struct{ Content string }
		if decode(r, &b) != nil || !valid(b.Content, 1000) {
			return nil, bad
		}
		_, e = a.DB.Collection("Comment").InsertOne(ctx, M{"reviewId": rid, "userId": id, "content": strings.TrimSpace(b.Content), "createdAt": time.Now(), "updatedAt": time.Now()})
		return ok, e
	}
	rows, e := repository.Find[M](ctx, a.DB, "Comment", M{"reviewId": rid}, options.Find().SetSort(bson.D{{Key: "createdAt", Value: -1}, {Key: "_id", Value: -1}}).SetLimit(50))
	if e != nil {
		return nil, e
	}
	return M{"comments": rows}, a.authors(ctx, rows)
}
func (a *API) React(r *http.Request, id ID) (any, error) {
	var b struct{ ReviewID, Action, Reason string }
	likes := r.PathValue("id") != ""
	if likes {
		b.ReviewID = r.PathValue("id")
	} else if decode(r, &b) != nil {
		return nil, bad
	}
	rid, e := bson.ObjectIDFromHex(b.ReviewID)
	if e != nil {
		return nil, bad
	}
	ctx := r.Context()
	if b.Action == "hide" || b.Action == "dismiss" {
		return a.moderate(ctx, id, rid, b.Action)
	}
	if e = a.DB.Collection("Review").FindOne(ctx, M{"_id": rid, "hidden": M{"$ne": true}, "userId": M{"$ne": id}}).Err(); e != nil {
		return nil, e
	}
	fields := M{"userId": id, "reviewId": rid}
	filter := M{"_id": id.Hex() + ":" + rid.Hex()}
	name := "HelpfulVote"
	if likes {
		name = "Like"
		filter = M{"reviewId": rid, "userId": id}
		fields["createdAt"] = time.Now()
	} else if b.Action == "report" {
		if !valid(b.Reason, 500) || len([]rune(strings.TrimSpace(b.Reason))) < 3 {
			return nil, bad
		}
		name = "ReviewReport"
		fields["reason"] = b.Reason
		fields["createdAt"] = time.Now()
	} else if b.Action != "helpful" && b.Action != "undo" {
		return nil, bad
	}
	if r.Method == "DELETE" || b.Action == "undo" {
		_, e = a.DB.Collection(name).DeleteOne(ctx, filter)
	} else {
		_, e = a.DB.Collection(name).UpdateOne(ctx, filter, M{"$setOnInsert": fields}, options.UpdateOne().SetUpsert(true))
	}
	return ok, e
}
