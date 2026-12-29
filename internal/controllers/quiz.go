package controllers

import (
	"context"
	"flickmate-go/internal/repository"
	"flickmate-go/internal/services"
	"go.mongodb.org/mongo-driver/v2/bson"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

type question struct {
	Text        string `bson:"question"`
	Options     []string
	Correct     int `bson:"correctAnswer"`
	Explanation string
}

func (a *API) createQuiz(r *http.Request, id ID) (any, error) {
	var b struct{ Topic, Type string }
	if decode(r, &b) != nil || !valid(b.Topic, 100) || b.Type != "movie" && b.Type != "actor" {
		return nil, bad
	}
	source := "search"
	if b.Type == "actor" {
		source = "people"
	}
	ctx := r.Context()
	data, e := a.Catalog.Browse(ctx, source, url.Values{"type": {"movie"}, "q": {b.Topic}})
	if e != nil {
		return nil, e
	}
	items := data.(services.Object)["items"].([]services.Object)
	if len(items) == 0 {
		return nil, missing
	}
	name, _ := items[0]["title"].(string)
	if b.Type == "actor" {
		name, _ = items[0]["name"].(string)
		person, e := a.Catalog.Person(ctx, strconv.Itoa(int(items[0]["id"].(float64))), 1)
		if e != nil {
			return nil, e
		}
		items = person["items"].([]services.Object)
	} else {
		items = items[:1]
	}
	var questions []question
	ai := false
	var generated struct {
		Questions []struct {
			Question      string
			Options       []string
			CorrectAnswer *int
			Explanation   string
		}
	}
	if a.Catalog.AI.Generate(ctx, "Create five distinct factual, spoiler-free quiz questions about this verified movie or actor. Use the supplied details. Return questions as an array with question, options (4 distinct strings), correctAnswer (integer 0 to 3), explanation (one sentence).", services.QuizSchema, services.Object{"subject": name, "type": b.Type, "titles": items[:min(len(items), 6)]}, &generated) && len(generated.Questions) == quizSize {
		validated := []question{}
		seen := map[string]bool{}
		for _, q := range generated.Questions {
			if !valid(q.Question, 300) || seen[quizKey(q.Question)] || len(q.Options) != 4 || q.CorrectAnswer == nil || *q.CorrectAnswer < 0 || *q.CorrectAnswer > 3 || !valid(q.Explanation, 500) {
				break
			}
			seen[quizKey(q.Question)] = true
			values := map[string]bool{}
			for _, v := range q.Options {
				if valid(v, 180) {
					values[quizKey(v)] = true
				}
			}
			if len(values) != 4 {
				break
			}
			validated = append(validated, question{q.Question, q.Options, *q.CorrectAnswer, q.Explanation})
		}
		if len(validated) == quizSize {
			questions = validated
			ai = true
		}
	}
	if !ai {
		questions, e = a.catalogQuiz(ctx, items)
		if e != nil {
			return nil, e
		}
	}
	if len(questions) != quizSize {
		return nil, problem{422, "There aren't enough facts for five questions. Try another movie or actor."}
	}
	title := name + " · Trivia"
	res, e := a.DB.Collection("Quiz").InsertOne(ctx, M{"title": title, "userId": id, "questions": questions, "topic": b.Topic, "topicType": b.Type, "isAIGenerated": ai, "createdAt": time.Now(), "updatedAt": time.Now()})
	if e != nil {
		return nil, e
	}
	return M{"quiz": M{"id": res.InsertedID}}, nil
}
func (a *API) Quiz(r *http.Request, id ID) (any, error) {
	if r.PathValue("id") == "" {
		return a.createQuiz(r, id)
	}
	qid, e := bson.ObjectIDFromHex(r.PathValue("id"))
	if e != nil {
		return nil, bad
	}
	ctx := r.Context()
	var quiz struct {
		Title     string
		Questions []question
	}
	if e = a.DB.Collection("Quiz").FindOne(ctx, M{"_id": qid}).Decode(&quiz); e != nil {
		return nil, e
	}
	if r.Method != "POST" {
		out := []M{}
		for _, q := range quiz.Questions {
			out = append(out, M{"question": q.Text, "options": q.Options})
		}
		return M{"quiz": M{"id": qid, "title": quiz.Title, "questions": out}}, nil
	}
	var b struct {
		Answers   []*int
		TimeSpent int
	}
	if decode(r, &b) != nil || len(b.Answers) != len(quiz.Questions) || len(b.Answers) == 0 || b.TimeSpent < 0 || b.TimeSpent > 86400 {
		return nil, bad
	}
	score, points := 0, 0
	results := []M{}
	for i, v := range b.Answers {
		q := quiz.Questions[i]
		if v == nil || *v < 0 || *v >= len(q.Options) {
			return nil, bad
		}
		if q.Correct == *v {
			score++
		}
		results = append(results, M{"correctAnswer": q.Correct, "explanation": q.Explanation})
	}
	e = repository.Transaction(ctx, a.DB, func(tx context.Context) error {
		user := a.DB.Collection("User")
		filter := M{"_id": id}
		if _, e := user.UpdateOne(tx, filter, M{"$inc": M{"attemptVersion": 1}}); e != nil {
			return e
		}
		attempts := a.DB.Collection("QuizAttempt")
		n, e := attempts.CountDocuments(tx, M{"userId": id, "quizId": qid})
		if e != nil {
			return e
		}
		points = 0
		if n == 0 {
			points = score * 10
			if score == len(b.Answers) {
				if len(b.Answers) >= 5 {
					points += 50
				}
			}
			if _, e = user.UpdateOne(tx, filter, M{"$inc": M{"points": points}, "$set": M{"lastActive": time.Now()}}); e != nil {
				return e
			}
		}
		_, e = attempts.InsertOne(tx, M{"quizId": qid, "userId": id, "answers": b.Answers, "timeSpent": b.TimeSpent, "score": score, "maxScore": len(b.Answers), "createdAt": time.Now()})
		return e
	})
	return M{"attempt": M{"score": score, "maxScore": len(b.Answers), "pointsEarned": points}, "results": results}, e
}
