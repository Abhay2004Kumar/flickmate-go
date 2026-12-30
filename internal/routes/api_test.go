package routes_test

import (
	"context"
	"encoding/json"
	"flickmate-go/internal/controllers"
	"flickmate-go/internal/repository"
	"flickmate-go/internal/routes"
	"flickmate-go/internal/services"
	"fmt"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

func TestHTTP(t *testing.T) {
	h := routes.New(&controllers.API{Catalog: services.NewCatalog("")}, "http://localhost:8082")
	for _, test := range []struct {
		path   string
		status int
	}{
		{"/health", 200}, {"/ready", 503}, {"/api/catalog?name=bad", 400}, {"/api/catalog?name=title&type=movie&id=0", 400}, {"/api/search?q=", 400}, {"/api/anime?genre=wrong", 400}, {"/api/discover?runtime=-1", 400}, {"/api/movies?category=garbage", 400}, {"/api/auth/config", 200}, {"/missing", 404}, {"/api/catalog?name=week", 503},
	} {
		w := httptest.NewRecorder()
		r := httptest.NewRequest("GET", test.path, nil)
		r.Header.Set("Origin", "http://localhost:8082")
		h.ServeHTTP(w, r)
		if w.Code != test.status || !json.Valid(w.Body.Bytes()) || w.Header().Get("Access-Control-Allow-Origin") != "http://localhost:8082" {
			t.Fatalf("%s %d %s", test.path, w.Code, w.Body.String())
		}
	}
}

type fixture struct{}

func (fixture) RoundTrip(r *http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"id":11,"title":"Test movie","genres":[],"release_date":"2020-10-10","vote_average":7}`)), Header: http.Header{}}, nil
}
func TestMobile(t *testing.T) {
	if os.Getenv("FLICKMATE_LOCAL_TEST") != "1" {
		t.Skip("set FLICKMATE_LOCAL_TEST=1 for the local replica set")
	}
	// Never accept a database URI from the environment. Only drop this run's unique database.
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	db, err := repository.Connect("mongodb://127.0.0.1:27018/flickmate_test_" + bson.NewObjectID().Hex() + "?replicaSet=flickmate")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Client().Disconnect(context.Background())
	defer func() {
		if err := db.Drop(context.Background()); err != nil {
			t.Error(err)
		}
	}()
	if err = repository.Indexes(ctx, db); err != nil {
		t.Fatal(err)
	}
	old := http.DefaultTransport
	http.DefaultTransport = fixture{}
	defer func() { http.DefaultTransport = old }()
	h := routes.New(&controllers.API{DB: db, Catalog: services.NewCatalog("test")}, "")
	call := func(method, path, token, body string, status int) map[string]any {
		t.Helper()
		w := httptest.NewRecorder()
		r := httptest.NewRequest(method, "/api/"+path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		if token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		h.ServeHTTP(w, r)
		if w.Code != status || !json.Valid(w.Body.Bytes()) {
			t.Fatalf("%s %s got %d expected %d", method, path, w.Code, status)
		}
		if strings.Contains(w.Body.String(), "password") && status == 200 {
			t.Fatal("password exposed")
		}
		var data map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &data)
		return data
	}
	const credentials = `{"name":"Test","username":"tester","email":"test@example.org","password":"local-only-1"}`
	call("GET", "watchlist", "", "", 401)
	a := call("POST", "auth/register", "", credentials, 200)["token"].(string)
	call("POST", "auth/register", "", credentials, 409)
	b := call("POST", "auth/register", "", strings.ReplaceAll(credentials, "test", "second"), 200)["token"].(string)
	call("POST", "auth/login", "", credentials, 200)
	for _, p := range []string{"auth/session", "settings", "profile", "user/progress", "user/activity", "streaming?mode=settings", "community/stats", "social?mode=reviews", "reminders"} {
		call("GET", p, a, "", 200)
	}
	call("PUT", "watchlist/11", a, `{"type":"movie","state":"watching"}`, 200)
	if len(call("GET", "watchlist", b, "", 200)["data"].([]any)) != 0 {
		t.Fatal("cross-account leak")
	}
	if len(call("GET", "watchlist", a, "", 200)["data"].([]any)) != 1 {
		t.Fatal("save failed")
	}
	call("PUT", "watchlist/11", a, `{"type":"movie","state":"watched"}`, 200)
	call("PUT", "watchlist/11", a, `{"type":"movie","state":"favorite"}`, 200)
	for _, p := range []string{"watched", "favorites"} {
		if len(call("GET", p, a, "", 200)["data"].([]any)) != 1 {
			t.Fatal(p)
		}
	}
	call("POST", "verdict", a, `{"key":"movie:11","choice":"9"}`, 400)
	member := call("GET", "auth/session", a, "", 200)["user"].(map[string]any)["id"].(string)
	shared := "collections?owner=" + member + "&list=watchlist"
	call("GET", shared, b, "", 403)
	settings := call("GET", "settings", a, "", 200)["data"].(map[string]any)
	privacy := settings["privacy"].(map[string]any)
	privacy["watchlistVisibility"] = "friends"
	payload, _ := json.Marshal(settings)
	call("PUT", "settings", a, string(payload), 200)
	second := call("GET", "auth/session", b, "", 200)["user"].(map[string]any)["id"].(string)
	call("POST", "social", a, `{"followingId":"`+second+`","follow":true}`, 200)
	call("GET", shared, b, "", 403)
	call("POST", "social", b, `{"followingId":"`+member+`","follow":true}`, 200)
	call("GET", shared, b, "", 200)
	call("GET", "user/activity", a, "", 200)
	_, err = db.Collection("Badge").InsertOne(ctx, bson.M{"name": "First verdict", "requirement": bson.M{"ratings": 1}, "category": "REVIEWER"})
	if err != nil {
		t.Fatal(err)
	}
	const review = `{"movieId":11,"content":"Excellent","verdict":"Masterpiece"}`
	rid := call("POST", "reviews", a, review, 200)["id"].(string)
	call("POST", "reviews", a, review, 409)
	if len(call("GET", "badges/user", a, "", 200)["earned"].([]any)) != 1 {
		t.Fatal("badge missing")
	}
	call("PUT", "reviews/"+rid, b, review, 404)
	call("POST", "verdict", a, `{"key":"movie:11","choice":"Skip"}`, 200)
	if call("GET", "verdict?key=movie:11", a, "", 200)["mine"] != "Skip" {
		t.Fatal("vote not updated")
	}
	call("POST", "reviews/"+rid+"/likes", b, "", 200)
	call("POST", "reviews/"+rid+"/comments", b, `{"content":"Hello"}`, 200)
	rows := call("GET", "reviews/movie/11", b, "", 200)["reviews"].([]any)
	row := rows[0].(map[string]any)
	if row["verdict"] != "Skip" || row["commentsCount"] != float64(1) || row["isLiked"] != true {
		t.Fatal("review state mismatch", row)
	}
	call("GET", "review-actions", b, "", 403)
	call("POST", "review-actions", b, `{"action":"report","reason":"Moderator test","reviewId":"`+rid+`"}`, 200)
	call("POST", "review-actions", b, `{"action":"hide","reviewId":"`+rid+`"}`, 403)
	if _, err = db.Collection("User").UpdateOne(ctx, bson.M{"username": "seconder"}, bson.M{"$set": bson.M{"role": "MODERATOR"}}); err != nil {
		t.Fatal(err)
	}
	call("GET", "review-actions", b, "", 200)
	call("POST", "review-actions", b, `{"action":"hide","reviewId":"`+rid+`"}`, 200)
	if len(call("GET", "reviews/movie/11", "", "", 200)["reviews"].([]any)) != 0 {
		t.Fatal("hidden review visible")
	}
	call("DELETE", "reviews/"+rid, b, "", 404)
	call("DELETE", "reviews/"+rid, a, "", 200)
	topic := call("POST", "discussions", a, `{"title":"Local testing","content":"Test"}`, 200)["data"].(map[string]any)["id"].(string)
	call("POST", "discussions/"+topic+"/replies", b, `{"content":"Sample reply"}`, 200)
	call("POST", "discussions/"+topic+"/like", b, "{}", 200)
	call("GET", "social?mode=discussions", b, "", 200)
	call("GET", "discussions/"+topic, b, "", 200)
	call("GET", "discussions/"+topic+"/replies", b, "", 200)
	call("DELETE", "discussions/"+topic, b, "", 404)
	call("DELETE", "discussions/"+topic, a, "", 200)
	poll := call("POST", "polls", a, `{"question":"Which movie?","options":["A","B"]}`, 200)["data"].(map[string]any)["id"].(string)
	call("POST", "polls/vote", b, `{"pollId":"`+poll+`","optionIndex":0}`, 200)
	call("POST", "polls/vote", b, `{"pollId":"`+poll+`","optionIndex":1}`, 409)
	call("GET", "polls?active=true", a, "", 200)
	cid := call("POST", "collections", a, `{"action":"create","name":"Library","key":"movie:11"}`, 200)["id"].(string)
	call("GET", "collections?id="+cid, b, "", 404)
	if len(call("GET", "collections?id="+cid, a, "", 200)["items"].([]any)) != 1 {
		t.Fatal("collection title missing")
	}
	call("GET", "social?mode=reviewers", b, "", 200)
	call("GET", "leaderboard", b, "", 200)
	call("GET", "badges", b, "", 200)
	call("GET", "quiz", b, "", 200)
	quiz, e := db.Collection("Quiz").InsertOne(ctx, bson.M{"questions": bson.A{bson.M{"question": "Pick", "options": bson.A{"one", "two"}, "correctAnswer": 1}}})
	if e != nil {
		t.Fatal(e)
	}
	qp := "quiz/" + quiz.InsertedID.(bson.ObjectID).Hex()
	for _, points := range []float64{10, 0} {
		result := call("POST", qp, a, `{"answers":[1]}`, 200)
		if result["attempt"].(map[string]any)["pointsEarned"] != points {
			t.Fatal("quiz points mismatch")
		}
	}
	rotated := call("POST", "auth/change-password", b, "{\"currentPassword\":\"local-only-1\",\"password\":\"local-only-2\"}", 200)["token"].(string)
	call("GET", "auth/session", b, "", 401)
	call("GET", "auth/session", rotated, "", 200)
	checkLeaderboardPages(t, ctx, db, call)
	call("POST", "auth/logout", a, "{}", 200)
	call("GET", "auth/session", a, "", 401)
}

func checkLeaderboardPages(t *testing.T, ctx context.Context, db *mongo.Database, call func(string, string, string, string, int) map[string]any) {
	t.Helper()
	var ids []bson.ObjectID
	for i := 0; i < 21; i++ {
		id := bson.NewObjectID()
		ids = append(ids, id)
		name := fmt.Sprintf("ranking%d", i)
		if _, err := db.Collection("User").InsertOne(ctx, bson.M{"_id": id, "name": name, "username": name, "email": name + "@example.org", "points": 100000}); err != nil {
			t.Fatal(err)
		}
	}
	for page := 1; page <= 2; page++ {
		rows := call("GET", fmt.Sprintf("leaderboard?page=%d", page), "", "", 200)["data"].([]any)
		want := min(20, 21-(page-1)*20)
		if len(rows) < want {
			t.Fatal("missing leaderboard rows")
		}
		for i := 0; i < want; i++ {
			if rows[i].(map[string]any)["id"] != ids[20-(page-1)*20-i].Hex() {
				t.Fatal("unstable tie order")
			}
		}
	}
}

func TestTrustedProxies(t *testing.T) {
	if got := routes.ParseTrustedProxies(" , 10.0.0.1 , 100.64.0.0/10, "); len(got) != 2 || got[0] != "10.0.0.1" || got[1] != "100.64.0.0/10" {
		t.Fatalf("unexpected parsed proxies: %#v", got)
	}
	if _, err := routes.NewWithProxies(&controllers.API{Catalog: services.NewCatalog("")}, "", []string{"not-a-cidr"}); err == nil {
		t.Fatal("expected invalid proxy CIDR error")
	}
	// With trusted proxy configured, two different X-Forwarded-For clients get independent buckets.
	h, err := routes.NewWithProxies(&controllers.API{Catalog: services.NewCatalog("")}, "", []string{"127.0.0.1"})
	if err != nil {
		t.Fatal(err)
	}
	send := func(xff string) int {
		w := httptest.NewRecorder()
		r := httptest.NewRequest("POST", "/api/contact", strings.NewReader("{}"))
		r.RemoteAddr = "127.0.0.1:4321"
		r.Header.Set("X-Forwarded-For", xff)
		h.ServeHTTP(w, r)
		return w.Code
	}
	for i := 0; i < 4; i++ {
		if code := send("198.51.100.10"); code == 429 {
			t.Fatalf("client A hit 429 early on attempt %d", i+1)
		}
	}
	if code := send("198.51.100.10"); code != 429 {
		t.Fatalf("expected client A limited, got %d", code)
	}
	if code := send("198.51.100.20"); code == 429 {
		t.Fatalf("expected client B unaffected by client A, got 429")
	}
}
