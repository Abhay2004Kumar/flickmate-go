package controllers

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"flickmate-go/internal/repository"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"golang.org/x/sync/errgroup"
)

type visibility struct{ Profile, List, Watched, Following bool }

func (a *API) visibility(ctx context.Context, viewer, owner ID, p preferences) (visibility, error) {
	if owner.IsZero() {
		return visibility{}, bad
	}
	if owner == viewer {
		return visibility{Profile: true, List: true, Watched: true}, nil
	}
	var follows, reverse bool
	if !viewer.IsZero() {
		rows, e := repository.Find[M](ctx, a.DB, "Follow", M{"$or": bson.A{M{"followerId": viewer, "followingId": owner}, M{"followerId": owner, "followingId": viewer}}})
		if e != nil {
			return visibility{}, e
		}
		for _, row := range rows {
			if row["followerId"] == viewer {
				follows = true
			} else {
				reverse = true
			}
		}
	}
	can := func(level string) bool { return level == "public" || level == "friends" && follows && reverse }
	visible := can(p.Mood.Privacy.Profile)
	return visibility{visible, visible && can(p.Mood.Privacy.List), visible && p.Mood.Privacy.History, follows}, nil
}
func (a *API) sharedList(r *http.Request, id ID) (any, error) {
	ctx := r.Context()
	q := r.URL.Query()
	owner, e := bson.ObjectIDFromHex(q.Get("owner"))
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
	name := q.Get("list")
	if !(name == "watchlist" && access.List || name == "watched" && access.Watched) {
		return nil, forbidden
	}
	local := r.Clone(ctx)
	local.URL.Path = "/api/" + name
	local.Method = "GET"
	result, e := a.Library(local, owner)
	if e != nil {
		return nil, e
	}
	rows := result.(M)["data"].([]M)
	pg, e := pageOf(r)
	if e != nil {
		return nil, e
	}
	out := []M{}
	for _, row := range rows[min((pg-1)*12, len(rows)):min(pg*12, len(rows))] {
		m := M{"id": row["id"], "title": row["title"], "mediaType": row["media_type"], "posterPath": row["poster_path"], "backdropPath": row["backdrop_path"], "genreIds": row["genre_ids"], "overview": row["overview"], "releaseDate": row["release_date"]}
		if poster, ok := row["poster_path"].(string); ok && poster != "" {
			m["posterUrl"] = "https://image.tmdb.org/t/p/w342" + poster
		}
		if backdrop, ok := row["backdrop_path"].(string); ok && backdrop != "" {
			m["backdropUrl"] = "https://image.tmdb.org/t/p/w1280" + backdrop
		}
		out = append(out, m)
	}
	return M{"data": out, "pagination": M{"total": len(rows), "limit": 12}}, nil
}
func (a *API) activity(ctx context.Context, id ID) (any, error) {
	var events []M
	var mu sync.Mutex
	g, child := errgroup.WithContext(ctx)
	g.SetLimit(4)
	for name, kind := range map[string]string{"Review": "reviewed", "Rating": "rated", "Verdict": "verdict", "WatchHistoryEntry": "watched", "Discussion": "discussed", "Quiz": "createdQuiz", "Poll": "createdPoll"} {
		g.Go(func() error {
			field := "createdAt"
			if name == "Verdict" {
				field = "updatedAt"
			} else if name == "WatchHistoryEntry" {
				field = "watchedAt"
			}
			rows, e := repository.Find[M](child, a.DB, name, M{"userId": id}, options.Find().SetProjection(M{"title": 1, "question": 1, "movieId": 1, "tvShowId": 1, "mediaKey": 1, "choice": 1, field: 1}).SetSort(M{field: -1}).SetLimit(20))
			if e != nil {
				return e
			}
			mu.Lock()
			defer mu.Unlock()
			for _, row := range rows {
				row["type"] = kind
				row["timestamp"] = row[field]
				if row["question"] != nil {
					row["title"] = row["question"]
				}
				if row["mediaKey"] != nil {
					row["verdict"] = row["choice"]
					if row["title"] == nil {
						row["title"] = row["mediaKey"]
					}
				}
				events = append(events, row)
			}
			return nil
		})
	}
	if e := g.Wait(); e != nil {
		return nil, e
	}
	sort.SliceStable(events, func(i, j int) bool {
		x, _ := events[i]["timestamp"].(bson.DateTime)
		y, _ := events[j]["timestamp"].(bson.DateTime)
		return x > y
	})
	events = events[:min(len(events), 20)]
	for _, kind := range []string{"movie", "tv"} {
		name, field := titleFields(kind)
		ids := []ID{}
		nums := []int{}
		for _, row := range events {
			if v, ok := row[field].(ID); ok {
				ids = append(ids, v)
			}
			if key, ok := row["mediaKey"].(string); ok && strings.HasPrefix(key, kind+":") {
				n, _ := strconv.Atoi(strings.TrimPrefix(key, kind+":"))
				nums = append(nums, n)
			}
		}
		if len(ids)+len(nums) == 0 {
			continue
		}
		titles, e := repository.Find[M](ctx, a.DB, name, M{"$or": bson.A{M{"_id": M{"$in": ids}}, M{"tmdbId": M{"$in": nums}}}}, options.Find().SetProjection(M{"title": 1, "name": 1, "tmdbId": 1}))
		if e != nil {
			return nil, e
		}
		for _, t := range titles {
			key := kind + ":" + fmt.Sprint(t["tmdbId"])
			label := t["title"]
			if kind == "tv" {
				label = t["name"]
			}
			for _, row := range events {
				if row[field] == t["_id"] || row["mediaKey"] == key {
					row["title"] = label
					row["mediaKey"] = key
				}
			}
		}
	}
	out := []M{}
	for _, row := range events {
		out = append(out, M{"id": row["_id"], "timestamp": row["timestamp"], "title": row["title"], "verdict": row["verdict"], "type": row["type"]})
	}
	return M{"data": out}, nil
}

type badge struct {
	ID          ID     `bson:"_id" json:"id"`
	Name        string `json:"name"`
	Category    string `json:"category"`
	Description string `json:"description"`
	Requirement M      `json:"-"`
}

func asInt(n any) int { v, _ := strconv.Atoi(fmt.Sprint(n)); return v }
func (a *API) badges(ctx context.Context, id ID, award bool) (M, error) {
	all, e := repository.Find[badge](ctx, a.DB, "Badge", M{})
	if e != nil {
		return nil, e
	}
	earned, progress, added := []badge{}, []M{}, []string{}
	result := M{"earned": earned, "progress": progress, "newBadges": added}
	if len(all) == 0 {
		return result, nil
	}
	var ids []ID
	if e = a.DB.Collection("UserBadge").Distinct(ctx, "badgeId", M{"userId": id}).Decode(&ids); e != nil {
		return nil, e
	}
	var user struct {
		Points, Streak int
		Created        time.Time `bson:"createdAt"`
	}
	if e = a.DB.Collection("User").FindOne(ctx, M{"_id": id}, options.FindOne().SetProjection(M{"points": 1, "streak": 1, "createdAt": 1})).Decode(&user); e != nil {
		return nil, e
	}
	counts := map[string]int{"points": user.Points, "streak": user.Streak}
	need := map[string]bool{}
	for _, b := range all {
		if slices.Contains(ids, b.ID) {
			earned = append(earned, b)
		} else {
			for k := range b.Requirement {
				need[k] = true
			}
		}
	}
	var mu sync.Mutex
	g, child := errgroup.WithContext(ctx)
	g.SetLimit(3)
	for key, name := range map[string]string{"reviews": "Review", "movieReviews": "Review", "tvReviews": "Review", "discussions": "Discussion", "replies": "Reply", "polls": "Poll", "quizzes": "Quiz", "quizAttempts": "QuizAttempt", "perfectQuizzes": "QuizAttempt", "ratings": "Verdict", "leaderboard": "User", "likes": "DiscussionLike"} {
		if !need[key] {
			continue
		}
		g.Go(func() error {
			match := M{"userId": id}
			switch key {
			case "leaderboard":
				match = M{"points": M{"$gt": user.Points}}
			case "movieReviews":
				match["movieId"] = M{"$ne": nil}
			case "tvReviews":
				match["tvShowId"] = M{"$ne": nil}
			case "perfectQuizzes":
				match["$expr"] = M{"$eq": bson.A{"$score", "$maxScore"}}
			}
			count, e := a.DB.Collection(name).CountDocuments(child, match)
			if e != nil {
				return e
			}
			if extra := map[string]string{"ratings": "Rating", "likes": "ReplyLike"}[key]; extra != "" {
				n, e := a.DB.Collection(extra).CountDocuments(child, match)
				if e != nil {
					return e
				}
				count += n
			}
			mu.Lock()
			counts[key] = int(count)
			mu.Unlock()
			return nil
		})
	}
	if e = g.Wait(); e != nil {
		return nil, e
	}
	if need["watchlist"] {
		l, e := a.list(ctx, id, "WatchlistEntry")
		if e != nil {
			return nil, e
		}
		counts["watchlist"] = len(l.Movies) + len(l.TV)
	}
	if need["genres"] {
		var genres []string
		if e = a.DB.Collection("Verdict").Distinct(ctx, "genres", M{"userId": id}).Decode(&genres); e != nil {
			return nil, e
		}
		counts["genres"] = len(genres)
	}
	for _, b := range all {
		if slices.Contains(ids, b.ID) {
			continue
		}
		met := false
		var item M
		for k, raw := range b.Requirement {
			value, target := counts[k], asInt(raw)
			if k == "special" && raw == "beta" && !user.Created.IsZero() && user.Created.Year() < 2024 {
				met = true
				break
			}
			if target < 1 {
				continue
			}
			if k == "leaderboard" {
				met = value+1 <= target
			} else {
				met = value >= target
			}
			if met {
				break
			}
			item = M{"badge": b, "progress": value, "total": target, "progressText": fmt.Sprintf("%d/%d %s", value, target, k)}
		}
		if !met || !award {
			if item != nil {
				progress = append(progress, item)
			}
			continue
		}
		granted := false
		e = repository.Transaction(ctx, a.DB, func(tx context.Context) error {
			ins, e := a.DB.Collection("UserBadge").UpdateOne(tx, M{"userId": id, "badgeId": b.ID}, M{"$setOnInsert": M{"earnedAt": time.Now()}}, options.UpdateOne().SetUpsert(true))
			if e != nil {
				return e
			}
			granted = ins.UpsertedCount != 0
			if granted && b.Requirement["points"] == nil {
				points := map[string]int{"REVIEWER": 25, "SOCIAL": 20, "DISCOVERY": 15, "STREAK": 30, "SPECIAL": 50}[b.Category]
				_, e = a.DB.Collection("User").UpdateOne(tx, M{"_id": id}, M{"$inc": M{"points": points}})
			}
			return e
		})
		if e != nil {
			return nil, e
		}
		if granted {
			added = append(added, b.Name)
		}
		earned = append(earned, b)
	}
	return M{"earned": earned, "progress": progress, "newBadges": added}, nil
}
func (a *API) Badges(r *http.Request, id ID) (any, error) {
	return a.badges(r.Context(), id, r.Method == "POST")
}
