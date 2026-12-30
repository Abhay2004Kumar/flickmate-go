package controllers

import (
	"flickmate-go/internal/repository"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"golang.org/x/sync/errgroup"
	"net/http"
	"sync"
	"time"
)

func (a *API) Stats(r *http.Request, _ ID) (any, error) {
	result := M{}
	var mu sync.Mutex
	g, ctx := errgroup.WithContext(r.Context())
	g.SetLimit(3)
	for key, name := range map[string]string{"discussions": "Discussion", "members": "User", "activePolls": "Poll", "totalPolls": "Poll", "quizzes": "Quiz", "badgesEarned": "UserBadge"} {
		match := M{}
		if key == "activePolls" {
			match = M{"$or": bson.A{M{"endsAt": nil}, M{"endsAt": M{"$gt": time.Now()}}}}
		}
		g.Go(func() error {
			n, e := a.DB.Collection(name).CountDocuments(ctx, match)
			if e != nil {
				return e
			}
			mu.Lock()
			result[key] = n
			mu.Unlock()
			return nil
		})
	}
	return M{"data": result}, g.Wait()
}
func (a *API) Social(r *http.Request, id ID) (any, error) {
	ctx := r.Context()
	q := r.URL.Query()
	mode := q.Get("mode")
	if mode == "discussions" && r.Method == "GET" {
		return a.Threads(r, id)
	}
	users := a.DB.Collection("User")
	follows := a.DB.Collection("Follow")
	if r.Method == "POST" {
		var b struct {
			FollowingID ID
			Follow      bool
		}
		if decode(r, &b) != nil || b.FollowingID.IsZero() || b.FollowingID == id {
			return nil, bad
		}
		if e := users.FindOne(ctx, M{"_id": b.FollowingID}).Err(); e != nil {
			return nil, e
		}
		m := M{"followingId": b.FollowingID, "followerId": id}
		if !b.Follow {
			_, e := follows.DeleteOne(ctx, m)
			return ok, e
		}
		_, e := follows.UpdateOne(ctx, m, M{"$setOnInsert": M{"createdAt": time.Now()}}, options.UpdateOne().SetUpsert(true))
		return ok, e
	}
	pg, e := pageOf(r)
	if e != nil {
		return nil, e
	}
	projection := M{"name": 1, "image": 1, "username": 1}
	if mode == "reviews" && !q.Has("id") {
		return a.feed(r, id, M{}, "")
	}
	if mode == "friends" {
		if id.IsZero() {
			return nil, unauthorized
		}
		ids := []ID{}
		if e = follows.Distinct(ctx, "followingId", M{"followerId": id}).Decode(&ids); e != nil {
			return nil, e
		}
		if len(ids) == 0 {
			return []M{}, nil
		}
		return a.feed(r, id, M{"userId": M{"$in": ids}}, "")
	}
	if mode == "reviewers" {
		cur, e := a.DB.Collection("Review").Aggregate(ctx, bson.A{M{"$match": M{"hidden": M{"$ne": true}, "userId": M{"$ne": id}}}, M{"$group": M{"_id": "$userId", "reviews": M{"$sum": 1}, "latest": M{"$max": "$createdAt"}}}, M{"$sort": M{"latest": -1}}, M{"$lookup": M{"from": "UserPreferences", "localField": "_id", "foreignField": "userId", "as": "prefs"}}, M{"$match": M{"prefs.moodPreferences.privacy.profileVisibility": M{"$nin": bson.A{"friends", "private"}}}}, M{"$skip": (pg - 1) * 12}, M{"$limit": 12}})
		if e != nil {
			return nil, e
		}
		var rows []M
		if e = cur.All(ctx, &rows); e != nil {
			return nil, e
		}
		for _, v := range rows {
			v["userId"] = v["_id"]
		}
		if e = a.authors(ctx, rows); e != nil {
			return nil, e
		}
		result := []M{}
		for _, v := range rows {
			if u, ok := v["user"].(M); ok && u != nil {
				u["reviews"] = v["reviews"]
				result = append(result, u)
			}
		}
		return result, nil
	}
	owner, e := bson.ObjectIDFromHex(q.Get("id"))
	if e != nil {
		return nil, bad
	}
	p, e := a.prefs(ctx, owner)
	if e != nil {
		return nil, e
	}
	access, e := a.visibility(ctx, id, owner, p)
	if e != nil {
		return nil, e
	}
	visible := access.Profile
	if mode == "member" {
		var u M
		if visible {
			projection["bio"] = 1
		}
		if e = users.FindOne(ctx, M{"_id": owner}, options.FindOne().SetProjection(projection)).Decode(&u); e != nil {
			return nil, e
		}
		u["id"] = owner
		out := M{"user": u, "private": !visible, "following": access.Following, "watchlist": access.List, "watched": access.Watched}
		if visible {
			fans, e := follows.CountDocuments(ctx, M{"followingId": owner})
			if e != nil {
				return nil, e
			}
			count, e := follows.CountDocuments(ctx, M{"followerId": owner})
			if e != nil {
				return nil, e
			}
			u["_count"] = M{"followers": fans, "following": count}
			out["genres"] = p.Favorite
		}
		return out, nil
	}
	if !visible {
		return nil, forbidden
	}
	if mode == "reviews" {
		return a.feed(r, id, M{"userId": owner}, "")
	}
	if mode != "followers" && mode != "following" {
		return nil, bad
	}
	from, to := "followingId", "followerId"
	if mode == "following" {
		from, to = to, from
	}
	rows, e := repository.Find[M](ctx, a.DB, "Follow", M{from: owner}, options.Find().SetSort(bson.D{{Key: "createdAt", Value: -1}, {Key: "_id", Value: -1}}).SetSkip(int64(pg-1)*12).SetLimit(12))
	if e != nil {
		return nil, e
	}
	ids := []ID{}
	for _, v := range rows {
		ids = append(ids, v[to].(ID))
	}
	result, e := repository.Find[M](ctx, a.DB, "User", M{"_id": M{"$in": ids}}, options.Find().SetProjection(projection))
	for _, v := range result {
		v["id"] = v["_id"]
	}
	return result, e
}
