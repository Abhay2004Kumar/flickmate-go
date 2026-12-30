package controllers

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"flickmate-go/internal/repository"
	"fmt"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"golang.org/x/crypto/bcrypt"
	"net/http"
	"net/mail"
	"regexp"
	"strings"
	"time"
)

type member struct {
	ID       ID     `bson:"_id" json:"id"`
	Name     string `json:"name"`
	Email    string `json:"email"`
	Username string `json:"username"`
	Role     string `json:"role"`
	Image    string `json:"image"`
	Password string `json:"-"`
}

var bearer = regexp.MustCompile("^Bearer [a-zA-Z0-9_-]{43}$")
var username = regexp.MustCompile("^[a-z0-9_]{3,30}$")

func digest(s string) string { return fmt.Sprintf("mobile:%x", sha256.Sum256([]byte(s))) }
func (a *API) authenticate(r *http.Request) (ID, error) {
	header := r.Header.Get("Authorization")
	if !bearer.MatchString(header) {
		return ID{}, unauthorized
	}
	var s struct {
		User ID `bson:"userId"`
	}
	e := a.DB.Collection("Session").FindOne(r.Context(), M{"sessionToken": digest(header[7:]), "expires": M{"$gt": time.Now()}}, options.FindOne().SetProjection(M{"userId": 1, "_id": 0})).Decode(&s)
	if e == nil {
		e = a.DB.Collection("User").FindOne(r.Context(), M{"_id": s.User}, options.FindOne().SetProjection(M{"_id": 1})).Err()
	}
	if errors.Is(e, mongo.ErrNoDocuments) {
		return ID{}, unauthorized
	}
	return s.User, e
}
func (a *API) issue(ctx context.Context, user member) (any, error) {
	var bytes [32]byte
	rand.Read(bytes[:])
	token := base64.RawURLEncoding.EncodeToString(bytes[:])
	expires := time.Now().Add(30 * 24 * time.Hour)
	_, e := a.DB.Collection("Session").InsertOne(ctx, M{"userId": user.ID, "sessionToken": digest(token), "expires": expires})
	return M{"token": token, "user": user, "expires": expires}, e
}
func (a *API) Auth(r *http.Request, id ID) (any, error) {
	ctx := r.Context()
	users := a.DB.Collection("User")
	var user member
	action := strings.TrimPrefix(r.URL.Path, "/api/auth/")
	switch action {
	case "session":
		e := users.FindOne(ctx, M{"_id": id}, options.FindOne().SetProjection(M{"name": 1, "username": 1, "email": 1, "role": 1, "image": 1})).Decode(&user)
		return M{"user": user}, e
	case "logout":
		session := digest(r.Header.Get("Authorization")[7:])
		_, e := a.DB.Collection("Session").DeleteOne(ctx, M{"sessionToken": session})
		if e == nil {
			_, e = a.DB.Collection("PushDevice").DeleteMany(ctx, M{"session": session, "owner": id})
		}
		return ok, e
	}
	var b struct{ Name, Username, Email, Password, CurrentPassword string }
	if decode(r, &b) != nil || len(b.Password) > 72 || len(b.Password) == 0 {
		return nil, bad
	}
	b.Email = strings.ToLower(strings.TrimSpace(b.Email))
	b.Username = strings.ToLower(strings.TrimSpace(b.Username))
	b.Name = strings.TrimSpace(b.Name)
	if action != "change-password" {
		parsed, e := mail.ParseAddress(b.Email)
		if e != nil || parsed.Address != b.Email || len(b.Email) > 254 {
			return nil, bad
		}
	}
	if action == "login" {
		failKey := "email:" + b.Email
		if blocked, wait := a.rateLimiters().authFail.Blocked(failKey); blocked {
			return nil, tooMany(wait)
		}
		e := users.FindOne(ctx, M{"email": b.Email}).Decode(&user)
		if e != nil && !errors.Is(e, mongo.ErrNoDocuments) {
			return nil, e
		}
		hash := user.Password
		if hash == "" {
			hash = "$2b$12$X7nLdZKPqYFScmslwtKU4.BB6hTu0oA1PLjQY7YOSTrgHCVPuzKuK"
		}
		if bcrypt.CompareHashAndPassword([]byte(hash), []byte(b.Password)) != nil || user.Password == "" {
			a.rateLimiters().authFail.Allow(failKey)
			return nil, problem{401, "Incorrect email or password."}
		}
		a.rateLimiters().authFail.Reset(failKey)
		return a.issue(ctx, user)
	}
	if len([]rune(b.Password)) < 8 {
		return nil, problem{400, "Use at least eight characters for your password."}
	}
	if action == "register" && (!username.MatchString(b.Username) || !valid(b.Name, 100)) {
		return nil, problem{400, "Enter a name and a username with 3-30 letters, digits or underscores."}
	}
	if action == "change-password" {
		failKey := "pw:" + id.Hex()
		if blocked, wait := a.rateLimiters().authFail.Blocked(failKey); blocked {
			return nil, tooMany(wait)
		}
		if e := users.FindOne(ctx, M{"_id": id}).Decode(&user); e != nil {
			return nil, e
		}
		if bcrypt.CompareHashAndPassword([]byte(user.Password), []byte(b.CurrentPassword)) != nil {
			a.rateLimiters().authFail.Allow(failKey)
			return nil, problem{403, "Current password does not match."}
		}
		a.rateLimiters().authFail.Reset(failKey)
	}
	hash, e := bcrypt.GenerateFromPassword([]byte(b.Password), 12)
	if e != nil {
		return nil, e
	}
	var result any
	e = repository.Transaction(ctx, a.DB, func(tx context.Context) error {
		now := time.Now()
		if action == "register" {
			user = member{ID: bson.NewObjectID(), Name: b.Name, Username: b.Username, Email: b.Email, Role: "USER"}
			_, err := users.InsertOne(tx, M{"_id": user.ID, "name": b.Name, "username": b.Username, "email": b.Email, "role": "USER", "password": string(hash), "isVerified": false, "level": 1, "points": 0, "streak": 0, "lastActive": now, "createdAt": now, "updatedAt": now})
			if mongo.IsDuplicateKeyError(err) {
				return problem{409, "Email or username already registered."}
			}
			if err != nil {
				return err
			}
		} else {
			update, err := users.UpdateOne(tx, M{"_id": id, "password": user.Password}, M{"$set": M{"password": string(hash), "updatedAt": now}})
			if err != nil {
				return err
			}
			if update.MatchedCount != 1 {
				return unauthorized
			}
			if _, err = a.DB.Collection("Session").DeleteMany(tx, M{"userId": id, "sessionToken": M{"$regex": "^mobile:"}}); err != nil {
				return err
			}
		}
		var err error
		result, err = a.issue(tx, user)
		return err
	})
	return result, e
}
