package controllers

import (
	"context"
	"flickmate-go/internal/repository"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"net/http"
	"strings"
	"time"
)

func (a *API) Polls(r *http.Request, id ID) (any, error) {
	ctx := r.Context()
	polls := a.DB.Collection("Poll")
	votes := a.DB.Collection("PollVote")
	if r.Method == "GET" || r.Method == "HEAD" {
		pg, e := pageOf(r)
		if e != nil {
			return nil, e
		}
		filter := M{}
		if r.URL.Query().Get("active") == "true" {
			filter = M{"$or": bson.A{M{"endsAt": nil}, M{"endsAt": M{"$gt": time.Now()}}}}
		}
		total, e := polls.CountDocuments(ctx, filter)
		if e != nil {
			return nil, e
		}
		rows, e := repository.Find[M](ctx, a.DB, "Poll", filter, options.Find().SetSort(bson.D{{Key: "createdAt", Value: -1}, {Key: "_id", Value: -1}}).SetSkip(int64(pg-1)*10).SetLimit(10))
		if e != nil {
			return nil, e
		}
		if e = a.authors(ctx, rows); e != nil {
			return nil, e
		}
		ids := []ID{}
		byID := map[ID]M{}
		for _, p := range rows {
			pid := p["id"].(ID)
			ids = append(ids, pid)
			p["votes"] = []M{}
			byID[pid] = p
		}
		list, e := repository.Find[M](ctx, a.DB, "PollVote", M{"pollId": M{"$in": ids}})
		if e != nil {
			return nil, e
		}
		for _, v := range list {
			p := byID[v["pollId"].(ID)]
			p["votes"] = append(p["votes"].([]M), M{"mine": v["userId"] == id, "optionIndex": v["optionIndex"]})
		}
		return M{"data": rows, "pagination": M{"total": total, "limit": 10}}, nil
	}
	var b struct {
		Question       string
		Options        []string
		MultipleChoice bool
		EndsAt         *time.Time
		PollID         ID
		OptionIndex    *int
	}
	if r.Method != "DELETE" && decode(r, &b) != nil {
		return nil, bad
	}
	if r.URL.Path == "/api/polls/vote" {
		if b.PollID.IsZero() || b.OptionIndex == nil || *b.OptionIndex < 0 {
			return nil, bad
		}
		return ok, repository.Transaction(ctx, a.DB, func(tx context.Context) error {
			var p struct {
				Options []string
				Multi   bool       `bson:"multipleChoice"`
				End     *time.Time `bson:"endsAt"`
			}
			// Competing votes and edits on this poll must observe the same option list.
			if e := polls.FindOneAndUpdate(tx, M{"_id": b.PollID}, M{"$inc": M{"voteVersion": 1}}).Decode(&p); e != nil {
				return e
			}
			if p.End != nil && !p.End.After(time.Now()) || *b.OptionIndex >= len(p.Options) {
				return bad
			}
			where := M{"pollId": b.PollID, "userId": id}
			if p.Multi {
				where["optionIndex"] = *b.OptionIndex
			}
			n, e := votes.CountDocuments(tx, where)
			if e != nil {
				return e
			}
			if n != 0 {
				return problem{409, "Already voted."}
			}
			where["optionIndex"] = *b.OptionIndex
			where["createdAt"] = time.Now()
			_, e = votes.InsertOne(tx, where)
			return e
		})
	}
	if r.Method != "DELETE" {
		if !valid(b.Question, 300) || len(b.Options) < 2 || len(b.Options) > 10 || b.EndsAt != nil && !b.EndsAt.After(time.Now()) {
			return nil, bad
		}
		seen := map[string]bool{}
		for i, v := range b.Options {
			v = strings.TrimSpace(v)
			if !valid(v, 120) || seen[v] {
				return nil, bad
			}
			b.Options[i] = v
			seen[v] = true
		}
	}
	if r.Method == "POST" {
		res, e := polls.InsertOne(ctx, M{"userId": id, "question": strings.TrimSpace(b.Question), "options": b.Options, "multipleChoice": b.MultipleChoice, "endsAt": b.EndsAt, "createdAt": time.Now()})
		if e != nil {
			return nil, e
		}
		return M{"data": M{"id": res.InsertedID}}, nil
	}
	pid, e := bson.ObjectIDFromHex(r.PathValue("id"))
	if e != nil {
		return nil, bad
	}
	return ok, repository.Transaction(ctx, a.DB, func(tx context.Context) error {
		filter := M{"_id": pid, "userId": id}
		if r.Method == "DELETE" {
			res, e := polls.DeleteOne(tx, filter)
			if e != nil {
				return e
			}
			if res.DeletedCount == 0 {
				return missing
			}
			_, e = votes.DeleteMany(tx, M{"pollId": pid})
			return e
		}
		n, e := votes.CountDocuments(tx, M{"pollId": pid})
		if e != nil {
			return e
		}
		if n > 0 {
			return problem{409, "A poll with votes cannot be edited."}
		}
		res, e := polls.UpdateOne(tx, filter, M{"$set": M{"question": b.Question, "options": b.Options}})
		if e != nil {
			return e
		}
		if res.MatchedCount == 0 {
			return missing
		}
		return nil
	})
}
func (a *API) Community(r *http.Request, id ID) (any, error) {
	pg, e := pageOf(r)
	if e != nil {
		return nil, e
	}
	ctx := r.Context()
	name := "Badge"
	filter := M{}
	opt := options.Find().SetSort(bson.D{{Key: "name", Value: 1}, {Key: "_id", Value: 1}}).SetLimit(20).SetSkip(int64(pg-1) * 20)
	switch r.URL.Path {
	case "/api/leaderboard":
		name = "User"
		opt.SetProjection(M{"username": 1, "image": 1, "name": 1, "points": 1, "level": 1}).SetSort(bson.D{{Key: "points", Value: -1}, {Key: "_id", Value: -1}})
		if days := map[string]int{"week": 7, "month": 30}[r.URL.Query().Get("timeframe")]; days > 0 {
			filter["lastActive"] = M{"$gte": time.Now().AddDate(0, 0, -days)}
		}
	case "/api/quiz":
		name = "Quiz"
		opt.SetProjection(M{"title": 1, "topic": 1, "createdAt": 1}).SetSort(bson.D{{Key: "createdAt", Value: -1}, {Key: "_id", Value: -1}})
	}
	total, e := a.DB.Collection(name).CountDocuments(ctx, filter)
	if e != nil {
		return nil, e
	}
	rows, e := repository.Find[M](ctx, a.DB, name, filter, opt)
	if e != nil {
		return nil, e
	}
	// Aggregate engagement for the whole page in a single query.
	ids := []ID{}
	for _, row := range rows {
		row["id"] = row["_id"]
		ids = append(ids, row["_id"].(ID))
	}
	if name != "User" && len(ids) > 0 {

		key, ref, collection := "userBadges", "badgeId", "UserBadge"
		if name == "Quiz" {
			key, ref, collection = "attempts", "quizId", "QuizAttempt"
		}
		cur, e := a.DB.Collection(collection).Aggregate(ctx, bson.A{M{"$match": M{ref: M{"$in": ids}}}, M{"$group": M{"_id": "$" + ref, "total": M{"$sum": 1}}}})
		if e != nil {
			return nil, e
		}
		var grouped []struct {
			ID    ID `bson:"_id"`
			Total int
		}
		if e = cur.All(ctx, &grouped); e != nil {
			return nil, e
		}
		counts := map[ID]int{}
		for _, group := range grouped {
			counts[group.ID] = group.Total
		}
		for _, row := range rows {
			row["_count"] = M{key: counts[row["id"].(ID)]}
		}
	}
	return M{"data": rows, "pagination": M{"total": total, "limit": 20}}, nil
}
