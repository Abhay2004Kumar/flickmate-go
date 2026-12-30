package controllers

import (
	"context"
	"flickmate-go/internal/repository"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"time"
)

func (a *API) Threads(r *http.Request, id ID) (any, error) {
	ctx := r.Context()
	pg, e := pageOf(r)
	if e != nil {
		return nil, e
	}
	path := r.URL.Path
	raw := r.PathValue("id")
	replies := strings.HasSuffix(path, "/replies") || strings.HasPrefix(path, "/api/replies/")
	coll, like, field := "Discussion", "DiscussionLike", "discussionId"
	if replies {
		coll, like, field = "Reply", "ReplyLike", "replyId"
	}
	posts := a.DB.Collection(coll)
	var target ID
	if raw != "" {
		target, e = bson.ObjectIDFromHex(raw)
		if e != nil {
			return nil, bad
		}
	}
	if r.Method == "GET" || r.Method == "HEAD" {
		filter := M{}
		single := raw != "" && !replies
		if single {
			filter["_id"] = target
		} else if replies {
			filter["discussionId"] = target
		} else if term := strings.TrimSpace(r.URL.Query().Get("search")); term != "" {
			if len(term) > 150 {
				return nil, bad
			}
			contains := M{"$regex": regexp.QuoteMeta(term), "$options": "i"}
			filter["$or"] = bson.A{M{"title": contains}, M{"content": contains}}
		}
		limit := 10
		ordering := bson.D{{Key: "isPinned", Value: -1}, {Key: "createdAt", Value: -1}, {Key: "_id", Value: -1}}
		if replies {
			limit = 200
			ordering = bson.D{{Key: "createdAt", Value: 1}, {Key: "_id", Value: 1}}
		}
		trending := path == "/api/social" && r.URL.Query().Get("mode") == "discussions"
		offset := (pg - 1) * limit
		if trending {
			limit = 100
			offset = 0
			filter["createdAt"] = M{"$gte": time.Now().AddDate(0, 0, -30)}
		}
		total, e := posts.CountDocuments(ctx, filter)
		if e != nil {
			return nil, e
		}
		rows, e := repository.Find[M](ctx, a.DB, coll, filter, options.Find().SetSort(ordering).SetSkip(int64(offset)).SetLimit(int64(limit)))
		if e != nil {
			return nil, e
		}
		if e = a.authors(ctx, rows); e != nil {
			return nil, e
		}
		byID := map[ID]M{}
		ids := []ID{}
		for _, row := range rows {
			rid := row["id"].(ID)
			ids = append(ids, rid)
			byID[rid] = row
			row["_count"] = M{"likes": 0, "replies": 0}
			row["children"] = []M{}
		}
		for _, n := range []string{like, "Reply"} {
			if replies && n == "Reply" {
				continue
			}
			label := "likes"
			if n == "Reply" {
				label = "replies"
			}
			cur, e := a.DB.Collection(n).Aggregate(ctx, bson.A{M{"$match": M{field: M{"$in": ids}}}, M{"$group": M{"_id": "$" + field, "count": M{"$sum": 1}, "mine": M{"$max": M{"$eq": bson.A{"$userId", id}}}}}})
			if e != nil {
				return nil, e
			}
			var groups []struct {
				ID    ID `bson:"_id"`
				Count int
				Mine  bool
			}
			if e = cur.All(ctx, &groups); e != nil {
				return nil, e
			}
			for _, g := range groups {
				row := byID[g.ID]
				row["_count"].(M)[label] = g.Count
				if n == like {
					row["isLikedByUser"] = g.Mine
				}
			}
		}
		if trending {
			score := func(m M) int { c := m["_count"].(M); return asInt(c["likes"]) + asInt(c["replies"]) }
			sort.SliceStable(rows, func(i, j int) bool { return score(rows[i]) > score(rows[j]) })
			return rows[min(len(rows), (pg-1)*12):min(len(rows), pg*12)], nil
		}
		if single {
			if len(rows) == 0 {
				return nil, missing
			}
			return M{"data": rows[0]}, nil
		}
		if replies {
			roots := []M{}
			for _, row := range rows {
				parent, _ := row["parentId"].(ID)
				if p := byID[parent]; p != nil && p["parentId"] == nil {
					p["children"] = append(p["children"].([]M), row)
				} else {
					roots = append(roots, row)
				}
			}
			rows = roots
		}
		return M{"data": rows, "pagination": M{"total": total, "limit": limit}}, nil
	}
	if strings.HasSuffix(path, "/like") {
		if e := posts.FindOne(ctx, M{"_id": target}).Err(); e != nil {
			return nil, e
		}
		likes := a.DB.Collection(like)
		m := M{"userId": id, field: target}
		deleted, e := likes.DeleteOne(ctx, m)
		if e != nil {
			return nil, e
		}
		if deleted.DeletedCount == 0 {
			m["createdAt"] = time.Now()
			_, e = likes.InsertOne(ctx, m)
		}
		return ok, e
	}
	if r.Method == "DELETE" {
		return ok, repository.Transaction(ctx, a.DB, func(tx context.Context) error {
			removed, e := posts.DeleteOne(tx, M{"_id": target, "userId": id})
			if e != nil {
				return e
			}
			if removed.DeletedCount == 0 {
				return missing
			}
			related := M{"discussionId": target}
			if replies {
				related = M{"parentId": target}
			}
			ids := []ID{}
			if e = a.DB.Collection("Reply").Distinct(tx, "_id", related).Decode(&ids); e != nil {
				return e
			}
			if replies {
				ids = append(ids, target)
			} else if _, e = a.DB.Collection("DiscussionLike").DeleteMany(tx, M{"discussionId": target}); e != nil {
				return e
			}
			if len(ids) > 0 {
				if _, e = a.DB.Collection("ReplyLike").DeleteMany(tx, M{"replyId": M{"$in": ids}}); e != nil {
					return e
				}
			}
			_, e = a.DB.Collection("Reply").DeleteMany(tx, related)
			return e
		})
	}
	var b struct {
		Title, Content string
		ParentID       *ID
	}
	if decode(r, &b) != nil || !valid(b.Content, 8000) || replies && !valid(b.Content, 4000) || !replies && !valid(b.Title, 220) {
		return nil, bad
	}
	fields := M{"content": strings.TrimSpace(b.Content), "updatedAt": time.Now()}
	if !replies {
		fields["title"] = strings.TrimSpace(b.Title)
	}
	if r.Method == "PATCH" {
		res, e := posts.UpdateOne(ctx, M{"_id": target, "userId": id, "isLocked": M{"$ne": true}}, M{"$set": fields})
		if e != nil {
			return nil, e
		}
		if res.MatchedCount == 0 {
			return nil, missing
		}
		return ok, nil
	}
	if replies {
		if e = a.DB.Collection("Discussion").FindOne(ctx, M{"_id": target, "isLocked": M{"$ne": true}}).Err(); e != nil {
			return nil, e
		}
		fields["discussionId"] = target
		if b.ParentID != nil {
			if e = posts.FindOne(ctx, M{"_id": *b.ParentID, "discussionId": target, "parentId": nil}).Err(); e != nil {
				return nil, e
			}
			fields["parentId"] = *b.ParentID
		}
	} else {
		fields["isPinned"] = false
		fields["isLocked"] = false
	}
	fields["userId"] = id
	fields["createdAt"] = time.Now()
	res, e := posts.InsertOne(ctx, fields)
	if e != nil {
		return nil, e
	}
	return M{"data": M{"id": res.InsertedID}}, nil
}
