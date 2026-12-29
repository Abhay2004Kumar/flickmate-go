package controllers

import (
	"context"
	"fmt"
	"math/rand/v2"
	"strconv"
	"strings"
	"time"

	"flickmate-go/internal/services"
)

const quizSize = 5

func quizKey(s string) string {
	return strings.ToLower(strings.Join(strings.Fields(s), " "))
}

// Build the fallback from verified catalog fields. Actor credits can supply
// several titles, while a movie needs multiple facts about the same title.
func (a *API) catalogQuiz(ctx context.Context, items []services.Object) ([]question, error) {
	questions := make([]question, 0, quizSize)
	seen := map[string]bool{}
	add := func(prompt, answer string, alternatives []string, explanation string) {
		key := quizKey(prompt)
		if len(questions) == quizSize || seen[key] || !valid(prompt, 300) || !valid(answer, 180) || !valid(explanation, 500) {
			return
		}
		used := map[string]bool{quizKey(answer): true}
		opts := []string{answer}
		for _, v := range alternatives {
			if valid(v, 180) && !used[quizKey(v)] {
				used[quizKey(v)] = true
				opts = append(opts, v)
			}
		}
		if len(opts) < 4 {
			return
		}
		rand.Shuffle(len(opts)-1, func(i, j int) { opts[i+1], opts[j+1] = opts[j+1], opts[i+1] })
		correct := rand.IntN(4)
		opts[0], opts[correct] = opts[correct], opts[0]
		questions = append(questions, question{prompt, opts[:4], correct, explanation})
		seen[key] = true
	}
	for _, item := range items {
		year, _ := item["year"].(int)
		title, _ := item["title"].(string)
		if year == 0 || title == "" || title == "Untitled" {
			continue
		}
		add("Which year was "+title+" first released?", strconv.Itoa(year),
			[]string{strconv.Itoa(year - 2), strconv.Itoa(year + 2), strconv.Itoa(year - 1), strconv.Itoa(year + 1)},
			fmt.Sprintf("%s first came out in %d.", title, year))
		if len(questions) == quizSize {
			return questions, nil
		}
	}
	if len(items) == 0 {
		return nil, nil
	}
	key := fmt.Sprintf("%s:%.0f", items[0]["mediaType"], items[0]["id"])
	m, err := a.Catalog.Title(ctx, key, "IN")
	if err != nil {
		return nil, err
	}
	title, _ := m["title"].(string)
	if title == "" || title == "Untitled" {
		return questions, nil
	}

	// Exclude every other true answer from the distractors.
	category := func(field, prompt, explanation string, pool []string) {
		values, _ := m[field].([]string)
		if len(values) == 0 {
			return
		}
		correct := map[string]bool{}
		for _, v := range values {
			correct[quizKey(v)] = true
		}
		var others []string
		for _, v := range pool {
			if !correct[quizKey(v)] {
				others = append(others, v)
			}
		}
		add(prompt, values[0], others, fmt.Sprintf(explanation, values[0], title))
	}
	category("genres", "Which genre is listed for "+title+"?", "%s is a listed genre for %s.",
		[]string{"Action", "Animation", "Comedy", "Documentary", "Drama", "Fantasy", "Horror", "Romance", "Thriller", "Western"})
	if runtime, _ := m["runtime"].(float64); runtime > 0 && m["mediaType"] == "movie" {
		minutes := func(n int) string { return fmt.Sprintf("%d min", n) }
		n := int(runtime)
		delta := max(1, n/10)
		add("What is the listed runtime of "+title+"?", minutes(n),
			[]string{minutes(max(1, n-delta)), minutes(n + delta), minutes(n + 2*delta), minutes(n + 3*delta)}, title+" runs for "+minutes(n)+".")
	}
	cast, _ := m["cast"].([]any)
	var actors []string
	roles := map[string]int{}
	for _, v := range cast {
		credit, _ := v.(services.Object)
		actor, _ := credit["name"].(string)
		role, _ := credit["character"].(string)
		actors = append(actors, actor)
		roles[quizKey(role)]++
	}
	addRole := func(i int, v any) {
		credit, _ := v.(services.Object)
		role, _ := credit["character"].(string)
		if !valid(role, 100) || roles[quizKey(role)] != 1 || strings.Contains(strings.ToLower(role), "self") {
			return
		}
		add("Who plays "+role+" in "+title+"?", actors[i], actors, actors[i]+" plays "+role+" in "+title+".")
	}
	if len(cast) > 0 {
		addRole(0, cast[0])
	}
	category("countries", "Which country is listed as a production country for "+title+"?", "%s is a production country for %s.",
		[]string{"Canada", "Japan", "France", "India", "United Kingdom", "Australia", "Germany", "United States of America"})
	category("languages", "Which language is spoken in "+title+"?", "%s is spoken in %s.",
		[]string{"English", "French", "Hindi", "Italian", "Korean", "Spanish", "Swedish", "Japanese"})
	for i := 1; i < len(cast) && len(questions) < quizSize; i++ {
		addRole(i, cast[i])
	}
	date, _ := m["releaseDate"].(string)
	if d, err := time.Parse(time.DateOnly, date); err == nil {
		add("In which month was "+title+" first released?", d.Month().String(),
			[]string{"January", "March", "May", "July", "September", "November"}, title+" was first released in "+d.Format("January 2006")+".")
	}
	return questions, nil
}
