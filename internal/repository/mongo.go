package repository

import (
	"context"
	"errors"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"net/url"
	"strings"
	"time"
)

func Connect(raw string) (*mongo.Database, error) {
	if raw == "" {
		return nil, nil
	}
	u, e := url.Parse(raw)
	if e != nil || len(u.Path) < 2 || strings.Contains(u.Path[1:], "/") {
		return nil, errors.New("invalid database")
	}
	client, e := mongo.Connect(options.Client().ApplyURI(raw).SetServerSelectionTimeout(4 * time.Second).SetMaxPoolSize(30))
	if e != nil {
		return nil, e
	}
	return client.Database(u.Path[1:]), nil
}

// Only for a new, explicitly selected database. Existing Prisma installations own their indexes.
func Indexes(ctx context.Context, db *mongo.Database) error {
	for name, fields := range map[string][]string{"UserBadge": {"userId,badgeId"}, "Account": {"provider,providerAccountId"}, "User": {"email", "username"}, "Session": {"sessionToken"}, "Movie": {"tmdbId"}, "TVShow": {"tmdbId"}, "WatchlistEntry": {"userId"}, "WatchedEntry": {"userId"}, "FavoriteEntry": {"userId"}, "UserPreferences": {"userId"}, "Like": {"userId,reviewId"}, "Follow": {"followerId,followingId"}, "DiscussionLike": {"userId,discussionId"}, "ReplyLike": {"userId,replyId"}, "PollVote": {"userId,pollId,optionIndex"}} {
		for _, keys := range fields {
			index := bson.D{}
			for _, k := range strings.Split(keys, ",") {
				index = append(index, bson.E{Key: k, Value: 1})
			}
			if _, err := db.Collection(name).Indexes().CreateOne(ctx, mongo.IndexModel{Keys: index, Options: options.Index().SetUnique(true)}); err != nil {
				return err
			}
		}
	}
	for _, name := range []string{"OAuthAttempt", "DeliveryJob"} {
		if _, err := db.Collection(name).Indexes().CreateOne(ctx, mongo.IndexModel{Keys: bson.D{{Key: "expires", Value: 1}}, Options: options.Index().SetExpireAfterSeconds(0)}); err != nil {
			return err
		}
	}
	for name, fields := range map[string][]string{"DeliveryJob": {"next"}, "PushDevice": {"owner", "session"}, "ReleaseReminder": {"due"}, "Review": {"movieId", "tvShowId", "userId"}, "Verdict": {"userId"}, "Reply": {"discussionId"}, "Comment": {"reviewId"}, "Like": {"reviewId"}, "HelpfulVote": {"reviewId"}} {
		for _, field := range fields {
			if _, err := db.Collection(name).Indexes().CreateOne(ctx, mongo.IndexModel{Keys: bson.D{{Key: field, Value: 1}}}); err != nil {
				return err
			}
		}
	}
	_, err := db.Collection("Verdict").Indexes().CreateOne(ctx, mongo.IndexModel{Keys: bson.D{{Key: "mediaKey", Value: 1}, {Key: "choice", Value: 1}}})
	return err
}
func Transaction(ctx context.Context, db *mongo.Database, fn func(context.Context) error) error {
	s, err := db.Client().StartSession()
	if err != nil {
		return err
	}
	defer s.EndSession(ctx)
	_, err = s.WithTransaction(ctx, func(tx context.Context) (any, error) { return nil, fn(tx) })
	return err
}
func Find[T any](ctx context.Context, db *mongo.Database, name string, filter bson.M, opts ...options.Lister[options.FindOptions]) ([]T, error) {
	out := []T{}
	cur, e := db.Collection(name).Find(ctx, filter, opts...)
	if e != nil {
		return nil, e
	}
	defer cur.Close(ctx)
	e = cur.All(ctx, &out)
	return out, e
}
