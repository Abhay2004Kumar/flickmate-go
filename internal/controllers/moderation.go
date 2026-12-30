package controllers

import (
	"context"
	"flickmate-go/internal/repository"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"net/http"
)

func (a *API) moderator(ctx context.Context, id ID) error {
	n, e := a.DB.Collection("User").CountDocuments(ctx, M{"_id": id, "role": M{"$in": bson.A{"ADMIN", "MODERATOR"}}})
	if e != nil {
		return e
	}
	if n != 1 {
		return forbidden
	}
	return nil
}
func (a *API) Reports(r *http.Request, id ID) (any, error) {
	ctx := r.Context()
	if e := a.moderator(ctx, id); e != nil {
		return nil, e
	}
	pg, e := pageOf(r)
	if e != nil {
		return nil, e
	}
	reports, e := repository.Find[M](ctx, a.DB, "ReviewReport", M{}, options.Find().SetSort(bson.D{{Key: "createdAt", Value: -1}, {Key: "_id", Value: -1}}).SetSkip(int64(pg-1)*20).SetLimit(20))
	if e != nil {
		return nil, e
	}
	ids := []ID{}
	for _, r := range reports {
		ids = append(ids, r["reviewId"].(ID))
	}
	rows, e := repository.Find[M](ctx, a.DB, "Review", M{"_id": M{"$in": ids}}, options.Find().SetProjection(M{"content": 1}))
	if e != nil {
		return nil, e
	}
	data := []M{}
	for _, report := range reports {
		for _, row := range rows {
			if row["_id"] == report["reviewId"] {
				data = append(data, M{"id": report["_id"], "reviewId": row["_id"], "review": row, "reason": report["reason"]})
			}
		}
	}
	return data, nil
}
func (a *API) moderate(ctx context.Context, id, rid ID, action string) (any, error) {
	if e := a.moderator(ctx, id); e != nil {
		return nil, e
	}
	return ok, repository.Transaction(ctx, a.DB, func(tx context.Context) error {
		result, e := a.DB.Collection("ReviewReport").DeleteMany(tx, M{"reviewId": rid})
		if e != nil {
			return e
		}
		if result.DeletedCount == 0 {
			return missing
		}
		if action == "hide" {
			_, e = a.DB.Collection("Review").UpdateOne(tx, M{"_id": rid}, M{"$set": M{"hidden": true}})
		}
		return e
	})
}
