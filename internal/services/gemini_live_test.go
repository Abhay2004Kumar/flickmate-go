package services

import (
	"context"
	"github.com/joho/godotenv"
	"os"
	"testing"
)

func TestGeminiOptIn(t *testing.T) {
	if os.Getenv("FLICKMATE_GEMINI_TEST") != "1" {
		t.Skip("live opt-in only")
	}
	if e := godotenv.Load("../../.env"); e != nil {
		t.Fatal("configuration missing")
	}
	c := NewCatalog(os.Getenv("TMDB_API_KEY"))
	g := NewGemini(os.Getenv("GEMINI_API_KEY"), os.Getenv("GEMINI_MODEL"))
	if g == nil {
		t.Fatal("Gemini disabled")
	}
	c.AI = g

	var answer struct{ Text string }
	ctx := context.Background()
	ok := g.Generate(ctx, "Write a spoiler-free viewing insight in two sentences focused on style and audience fit. Avoid spoilers, invented facts and ratings. Return text.", InsightSchema, Object{"title": "Star Wars", "genres": []string{"Adventure"}, "year": 1977}, &answer)
	t.Log("answer", ok, len(answer.Text))
	d, e := c.Recommend(ctx, Preferences{History: []string{"Recommend upbeat animated films under two hours"}, Region: "IN", Page: 1})
	if e != nil {
		t.Fatal("recommend failed")
	}
	rows := d["data"].(Object)["recommendations"].([]Object)
	n := 0
	for _, r := range rows {
		if r["reason"] != nil {
			n++
		}
	}
	t.Log("reasons", n)
	if !ok || answer.Text == "" || n == 0 {
		t.Fail()
	}
}
