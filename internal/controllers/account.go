package controllers

import (
	"context"
	"errors"
	"flickmate-go/internal/repository"
	"flickmate-go/internal/services"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"golang.org/x/sync/errgroup"
	"net/http"
	"net/url"
	"slices"
	"sync"
	"time"
)

func regionOK(s string) bool {
	return slices.Contains([]string{"IN", "US", "CA", "GB", "AU", "DE", "FR", "ES", "IT", "JP", "BR"}, s)
}

type preferences struct {
	Region        string
	Subscriptions []int
	Favorite      []string `bson:"favoriteGenres"`
	Disliked      []string `bson:"dislikedGenres"`
	Languages     []string `bson:"preferredLanguages"`
	Mood          struct {
		Location      string
		Quality       string `bson:"preferredQuality"`
		Autoplay      bool
		Notifications bool `bson:"enableNotifications"`
		Email         bool `bson:"emailNotifications"`
		Maturity      bool `bson:"maturityFilter"`
		Privacy       struct {
			Profile string `bson:"profileVisibility"`
			List    string `bson:"watchlistVisibility"`
			History bool   `bson:"showWatchHistory"`
			Allow   bool   `bson:"allowRecommendations"`
		} `bson:"privacy"`
		Alerts map[string]bool `bson:"notificationSettings"`
	} `bson:"moodPreferences"`
}

func (a *API) prefs(ctx context.Context, id ID) (preferences, error) {
	p := preferences{Region: "IN", Subscriptions: []int{}, Favorite: []string{}, Disliked: []string{}}
	p.Mood.Quality = "hd"
	p.Mood.Autoplay = true
	p.Mood.Notifications = true
	p.Mood.Privacy.Profile = "public"
	p.Mood.Privacy.List = "private"
	p.Mood.Privacy.Allow = true
	p.Mood.Alerts = map[string]bool{"newReleases": true, "watchlistUpdates": true, "friendActivity": false, "systemUpdates": true, "emailDigest": false, "pushNotifications": true}
	if id.IsZero() {
		return p, nil
	}
	e := a.DB.Collection("UserPreferences").FindOne(ctx, M{"userId": id}).Decode(&p)
	if errors.Is(e, mongo.ErrNoDocuments) {
		e = nil
	}
	if !regionOK(p.Region) {
		p.Region = "IN"
	}
	if p.Subscriptions == nil {
		p.Subscriptions = []int{}
	}
	if p.Favorite == nil {
		p.Favorite = []string{}
	}
	if p.Disliked == nil {
		p.Disliked = []string{}
	}
	return p, e
}
func (a *API) storePrefs(ctx context.Context, id ID, fields M) error {
	fields["updatedAt"] = time.Now()
	insert := M{"createdAt": time.Now(), "contentTypes": bson.A{}}
	for _, k := range []string{"favoriteGenres", "dislikedGenres", "preferredLanguages", "subscriptions"} {
		if _, ok := fields[k]; !ok {
			insert[k] = bson.A{}
		}
	}
	_, e := a.DB.Collection("UserPreferences").UpdateOne(ctx, M{"userId": id}, M{"$set": fields, "$setOnInsert": insert}, options.UpdateOne().SetUpsert(true))
	return e
}
func (a *API) Streaming(r *http.Request, id ID) (any, error) {
	if r.Method == "POST" {
		var b struct {
			Market        string
			Subscriptions []int
		}
		if decode(r, &b) != nil || !regionOK(b.Market) || len(b.Subscriptions) > 25 {
			return nil, bad
		}
		for _, n := range b.Subscriptions {
			if n < 1 || n > 999999 {
				return nil, bad
			}
		}
		return ok, a.storePrefs(r.Context(), id, M{"region": b.Market, "subscriptions": b.Subscriptions})
	}
	if r.URL.Query().Get("mode") == "ott" && a.DB != nil {
		return a.schedulePage(r)
	}
	if r.URL.Query().Get("mode") != "settings" {
		return a.Browse(r, id)
	}
	if r.Header.Get("Authorization") != "" {
		if a.DB == nil {
			return nil, problem{503, "Database is not configured."}
		}
		var e error
		id, e = a.authenticate(r)
		if e != nil {
			return nil, e
		}
	}
	p, e := a.prefs(r.Context(), id)
	return M{"region": p.Region, "subscriptions": p.Subscriptions}, e
}
func (a *API) edit(r *http.Request, id ID) (any, error) {
	var s struct {
		Profile     struct{ Name, Bio, Location string }
		Preferences struct {
			Language, Region, PreferredQuality                          string
			FavoriteGenres, DislikedGenres                              []string
			Autoplay, Notifications, EmailNotifications, MaturityFilter bool
		}
		Privacy struct {
			ProfileVisibility, WatchlistVisibility string
			ShowWatchHistory, AllowRecommendations bool
		}
		Notifications map[string]bool
	}
	if decode(r, &s) != nil {
		return nil, bad
	}
	p := s.Preferences
	v := s.Privacy
	levels := []string{"public", "friends", "private"}
	if !valid(s.Profile.Name, 100) || len(s.Profile.Bio) > 2000 || len(s.Profile.Location) > 150 || !regionOK(p.Region) || len(p.Language) != 2 || !slices.Contains(levels, v.ProfileVisibility) || !slices.Contains(levels, v.WatchlistVisibility) || !slices.Contains([]string{"sd", "hd", "4k"}, p.PreferredQuality) || len(p.FavoriteGenres) > 40 || len(p.DislikedGenres) > 40 {
		return nil, bad
	}
	for k := range s.Notifications {
		if !slices.Contains([]string{"newReleases", "watchlistUpdates", "friendActivity", "systemUpdates", "emailDigest", "pushNotifications"}, k) {
			return nil, bad
		}
	}
	mood := M{"location": s.Profile.Location, "preferredQuality": p.PreferredQuality, "autoplay": p.Autoplay, "enableNotifications": p.Notifications, "emailNotifications": p.EmailNotifications, "maturityFilter": p.MaturityFilter, "privacy": M{"profileVisibility": v.ProfileVisibility, "watchlistVisibility": v.WatchlistVisibility, "showWatchHistory": v.ShowWatchHistory, "allowRecommendations": v.AllowRecommendations}, "notificationSettings": s.Notifications}
	return ok, repository.Transaction(r.Context(), a.DB, func(tx context.Context) error {
		_, e := a.DB.Collection("User").UpdateOne(tx, M{"_id": id}, M{"$set": M{"name": s.Profile.Name, "bio": s.Profile.Bio, "updatedAt": time.Now()}})
		if e != nil {
			return e
		}
		return a.storePrefs(tx, id, M{"moodPreferences": mood, "region": p.Region, "preferredLanguages": []string{p.Language}, "favoriteGenres": p.FavoriteGenres, "dislikedGenres": p.DislikedGenres})
	})
}
func (a *API) Account(r *http.Request, id ID) (any, error) {
	if r.URL.Path == "/api/user/activity" {
		return a.activity(r.Context(), id)
	}
	if r.Method == "PUT" {
		return a.edit(r, id)
	}
	ctx := r.Context()
	var u M
	if e := a.DB.Collection("User").FindOne(ctx, M{"_id": id}, options.FindOne().SetProjection(M{"email": 1, "name": 1, "username": 1, "image": 1, "bio": 1, "level": 1, "points": 1, "createdAt": 1})).Decode(&u); e != nil {
		return nil, e
	}
	if r.URL.Path == "/api/user/progress" {
		stats := M{}
		var mu sync.Mutex
		g, child := errgroup.WithContext(ctx)
		g.SetLimit(3)
		for key, coll := range map[string]string{"totalReviews": "Review", "totalVerdicts": "Verdict", "totalQuizzes": "QuizAttempt", "totalDiscussions": "Discussion"} {
			g.Go(func() error {
				n, e := a.DB.Collection(coll).CountDocuments(child, M{"userId": id})
				if e != nil {
					return e
				}
				mu.Lock()
				stats[key] = n
				mu.Unlock()
				return nil
			})
		}
		if err := g.Wait(); err != nil {
			return nil, err
		}
		state, e := a.badges(ctx, id, false)
		if e != nil {
			return nil, e
		}
		return M{"data": M{"points": M{"level": u["level"], "totalPoints": u["points"], "statistics": stats}, "badges": state}}, nil
	}
	p, e := a.prefs(ctx, id)
	if e != nil {
		return nil, e
	}
	switch r.URL.Path {
	case "/api/settings":
		language := "en"
		if len(p.Languages) > 0 {
			language = p.Languages[0]
		}
		v := p.Mood.Privacy
		return M{"data": M{"profile": M{"name": u["name"], "email": u["email"], "bio": u["bio"], "location": p.Mood.Location}, "preferences": M{"region": p.Region, "language": language, "preferredQuality": p.Mood.Quality, "autoplay": p.Mood.Autoplay, "notifications": p.Mood.Notifications, "emailNotifications": p.Mood.Email, "maturityFilter": p.Mood.Maturity, "favoriteGenres": p.Favorite, "dislikedGenres": p.Disliked}, "privacy": M{"profileVisibility": v.Profile, "watchlistVisibility": v.List, "showWatchHistory": v.History, "allowRecommendations": v.Allow}, "notifications": p.Mood.Alerts}}, nil
	case "/api/profile":
		list, e := a.list(ctx, id, "WatchlistEntry")
		if e != nil {
			return nil, e
		}
		w, e := a.list(ctx, id, "WatchedEntry")
		if e != nil {
			return nil, e
		}
		u["id"] = id
		u["location"] = p.Mood.Location
		u["joinedAt"] = u["createdAt"]
		u["stats"] = M{"moviesWatched": len(w.Movies), "showsWatched": len(w.TV), "watchlistCount": len(list.Movies) + len(list.TV)}
		return M{"data": u}, nil
	case "/api/personal":
		if !p.Mood.Privacy.Allow {
			return M{"picks": []M{}}, nil
		}
		params := url.Values{"region": {p.Region}}
		if len(p.Languages) > 0 {
			params.Set("language", p.Languages[0])
		}
		if len(p.Favorite) > 0 {
			if g := services.Genre(p.Favorite[0]); g != "" {
				params.Set("genre", g)
			}
		}
		data, e := a.Catalog.Browse(ctx, "discover", params)
		if e != nil {
			return nil, e
		}
		return M{"picks": data.(services.Object)["items"]}, nil
	}
	return nil, missing
}
