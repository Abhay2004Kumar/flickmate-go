package routes_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"flickmate-go/internal/controllers"
	"flickmate-go/internal/repository"
	"flickmate-go/internal/routes"
	"flickmate-go/internal/services"
	"go.mongodb.org/mongo-driver/v2/bson"
)

type quizFixture struct{ aiCalls int }

func (fixture *quizFixture) RoundTrip(r *http.Request) (*http.Response, error) {
	const movie = `{"id":11,"title":"Test movie","media_type":"movie","runtime":110,"release_date":"2020-10-10",
 "genres":[{"name":"Action"},{"name":"Drama"}],"production_countries":[{"name":"India"},{"name":"Canada"}],
 "credits":{"cast":[{"name":"Jo","character":"Sam"},{"name":"Sky"},{"name":"Alex"},{"name":"Mo"}]}}`
	const sparse = `{"id":12,"title":"Sparse","release_date":"2020-11-15"}`
	body := movie
	if r.URL.Host == "generativelanguage.googleapis.com" {
		fixture.aiCalls++
		count := 1
		if fixture.aiCalls == 2 {
			count = 5
		}
		questions := []map[string]any{}
		for i := 0; i < count; i++ {
			questions = append(questions, map[string]any{"question": fmt.Sprintf("Generated question %d", i), "options": []string{fmt.Sprintf("Choice %d", i), "Second", "Third", "Fourth"}, "correctAnswer": 0, "explanation": "Answer from the mock provider."})
		}
		result, _ := json.Marshal(map[string]any{"questions": questions})
		body = fmt.Sprintf(`{"candidates":[{"content":{"parts":[{"text":%q}]}}]}`, result)
	} else {
		switch r.URL.Path {
		case "/3/search/movie":
			if r.URL.Query().Get("query") == "Sparse" {
				body = sparse
			}
			body = `{"results":[` + body + `]}`
		case "/3/movie/12":
			body = sparse
		case "/3/discover/movie":
			body = `{"results":[` + movie + `]}`
		case "/3/movie/11":
		case "/3/search/person":
			body = `{"results":[{"name":"Jo","id":23}]}`
		case "/3/person/23":
			body = `{"id":23,"name":"Jo","combined_credits":{"cast":[` + movie + `]}}`
		default:
			return nil, fmt.Errorf("unexpected path %s", r.URL.Path)
		}
	}
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body)), Header: http.Header{}}, nil
}

func TestQuizGeneration(t *testing.T) {
	if os.Getenv("FLICKMATE_LOCAL_TEST") != "1" {
		t.Skip("requires local replica")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	db, err := repository.Connect("mongodb://127.0.0.1:27018/flickmate_test_" + bson.NewObjectID().Hex() + "?replicaSet=flickmate")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Client().Disconnect(context.Background())
	defer db.Drop(context.Background())
	old := http.DefaultTransport
	fixture := &quizFixture{}
	http.DefaultTransport = fixture
	defer func() { http.DefaultTransport = old }()
	catalog := services.NewCatalog("test")
	h := routes.New(&controllers.API{DB: db, Catalog: catalog}, "")
	token := ""
	call := func(method, path, body string, status int) map[string]any {
		t.Helper()
		w := httptest.NewRecorder()
		r := httptest.NewRequest(method, "/api/"+path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		if token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		h.ServeHTTP(w, r)
		var data map[string]any
		if w.Code != status || json.Unmarshal(w.Body.Bytes(), &data) != nil {
			t.Fatalf("%s %s got HTTP %d expected %d", method, path, w.Code, status)
		}
		return data
	}
	if insight := call("POST", "insight", "{\"id\":11,\"type\":\"movie\"}", 200); insight["source"] != "tmdb" {
		t.Fatal("catalog insight fallback missing")
	}
	if picks := call("POST", "recommendations", "{}", 200); len(picks["data"].(map[string]any)["recommendations"].([]any)) != 1 {
		t.Fatal("recommendation fallback missing")
	}
	token = call("POST", "auth/register", `{"name":"Test","username":"tester","email":"test@example.org","password":"local-only-1"}`, 200)["token"].(string)
	for i, input := range []string{`{"topic":"Test movie","type":"movie"}`, `{"topic":"Jo","type":"actor"}`} {
		if i == 1 {
			catalog.AI = services.NewGemini("mock", "test")
		}
		path := "quiz/" + call("POST", "quiz", input, 200)["quiz"].(map[string]any)["id"].(string)
		questions := call("GET", path, "", 200)["quiz"].(map[string]any)["questions"].([]any)
		if len(questions) != 5 {
			t.Fatalf("got %d questions", len(questions))
		}
		seen := map[string]bool{}
		answers := []int{}
		for i, item := range questions {
			q := item.(map[string]any)
			prompt := q["question"].(string)
			options := q["options"].([]any)
			if seen[prompt] || prompt == "" || len(options) != 4 || q["correctAnswer"] != nil || q["explanation"] != nil {
				t.Fatal("invalid public question")
			}
			seen[prompt] = true
			correct := -1
			choices := map[any]bool{}
			for j, v := range options {
				if choices[v] || v == "Drama" || v == "Canada" {
					t.Fatal("duplicate or ambiguous option")
				}
				choices[v] = true
				if v == []string{"2020", "Action", "110 min", "Jo", "India"}[i] {
					correct = j
				}
			}
			if correct < 0 {
				t.Fatal("missing answer")
			}
			answers = append(answers, correct)
		}
		call("POST", path, `{"answers":[0]}`, 400)
		payload, _ := json.Marshal(map[string]any{"answers": answers})
		for _, points := range []float64{100, 0} {
			res := call("POST", path, string(payload), 200)
			attempt := res["attempt"].(map[string]any)
			if attempt["score"] != float64(5) || attempt["maxScore"] != float64(5) || attempt["pointsEarned"] != points || len(res["results"].([]any)) != 5 {
				t.Fatalf("unexpected score: %v", attempt)
			}
		}
	}
	id := call("POST", "quiz", `{"topic":"Test movie","type":"movie"}`, 200)["quiz"].(map[string]any)["id"].(string)
	generated := call("GET", "quiz/"+id, "", 200)["quiz"].(map[string]any)["questions"].([]any)
	if fixture.aiCalls != 2 || len(generated) != 5 || generated[0].(map[string]any)["question"] != "Generated question 0" {
		t.Fatal("complete AI quiz was not retained")
	}
	catalog.AI = nil
	call("POST", "quiz", `{"topic":"Sparse","type":"movie"}`, 422)
	if n, e := db.Collection("Quiz").CountDocuments(ctx, bson.M{}); e != nil || n != 3 {
		t.Fatal("partial quiz saved")
	}
}
