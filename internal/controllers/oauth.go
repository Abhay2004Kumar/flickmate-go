package controllers

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"flickmate-go/internal/repository"
	"github.com/coreos/go-oidc/v3/oidc"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"golang.org/x/oauth2"
)

const LocalGoogleCallback = "http://localhost:3000/api/auth/callback/google"

type Google struct {
	Config oauth2.Config
	Verify func(context.Context, string) (*oidc.IDToken, error)
}

func NewGoogle(client, secret, redirect string) *Google {
	u, e := url.Parse(redirect)
	if e != nil || client == "" || secret == "" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "/api/auth/google/callback" && redirect != LocalGoogleCallback) || u.Scheme != "https" && !(u.Scheme == "http" && (u.Hostname() == "localhost" || u.Hostname() == "127.0.0.1")) {
		return nil
	}
	const issuer = "https://accounts.google.com"
	keys := oidc.NewRemoteKeySet(context.Background(), "https://www.googleapis.com/oauth2/v3/certs")
	verifier := oidc.NewVerifier(issuer, keys, &oidc.Config{ClientID: client})
	return &Google{Config: oauth2.Config{ClientID: client, ClientSecret: secret, RedirectURL: redirect, Scopes: []string{"openid", "email", "profile"}, Endpoint: oauth2.Endpoint{AuthURL: issuer + "/o/oauth2/v2/auth", TokenURL: "https://oauth2.googleapis.com/token", AuthStyle: oauth2.AuthStyleInParams}}, Verify: verifier.Verify}
}
func (a *API) AuthConfig(_ *http.Request, _ ID) (any, error) {
	return M{"google": a.Google != nil && a.DB != nil}, nil
}

type googleClaims struct {
	Subject  string `json:"sub"`
	Email    string `json:"email"`
	Verified bool   `json:"email_verified"`
	Name     string `json:"name"`
	Image    string `json:"picture"`
}
type googleReturn string

// Only the native app or an explicitly configured local preview may receive a handoff.
func (g *Google) validReturn(target string) bool {
	if target == "flickmate://auth/google" {
		return true
	}
	if g.Config.RedirectURL != LocalGoogleCallback {
		return false
	}
	switch target {
	case "exp://127.0.0.1:8081/--/auth/google", "exp://localhost:8081/--/auth/google", "http://localhost:8081/", "http://127.0.0.1:8081/",
		"exp://127.0.0.1:8082/--/auth/google", "exp://localhost:8082/--/auth/google", "http://localhost:8082/", "http://127.0.0.1:8082/":
		return true
	}
	return false
}

type oauthAttempt struct {
	ReturnTo string
	Ticket   string
	Nonce    string
	Verifier string
	Claims   googleClaims
	Expires  time.Time
}

func (a *API) OAuth(r *http.Request, _ ID) (any, error) {
	if a.Google == nil {
		return nil, problem{503, "Google sign-in is not configured."}
	}
	ctx := r.Context()
	cfg := a.Google.Config
	attempts := a.DB.Collection("OAuthAttempt")
	switch r.URL.Path {
	case "/api/auth/google/start":
		var start struct{ ReturnTo string }
		if decode(r, &start) != nil {
			return nil, problem{400, "Could not start Google sign-in. Please try again."}
		}
		if !a.Google.validReturn(start.ReturnTo) {
			if a.Google.Config.RedirectURL == LocalGoogleCallback {
				return nil, problem{400, "For local Google sign-in, open Expo on localhost port 8081 or 8082."}
			}
			return nil, problem{400, "This server requires the installed FlickMate app for Google sign-in."}
		}
		if n, e := attempts.CountDocuments(ctx, M{}, options.Count().SetLimit(500)); e != nil {
			return nil, e
		} else if n >= 500 {
			return nil, retryProblem{problem: problem{429, "Too many sign-in attempts. Try again later."}, retryAfter: 10}
		}
		state, ticket, nonce, verifier := oauth2.GenerateVerifier(), oauth2.GenerateVerifier(), oauth2.GenerateVerifier(), oauth2.GenerateVerifier()
		_, e := attempts.InsertOne(ctx, M{"_id": digest(state), "ticket": digest(ticket), "returnto": start.ReturnTo, "nonce": nonce, "verifier": verifier, "expires": time.Now().Add(5 * time.Minute)})
		if e != nil {
			return nil, e
		}
		return M{"ticket": ticket, "url": cfg.AuthCodeURL(state, oidc.Nonce(nonce), oauth2.S256ChallengeOption(verifier), oauth2.SetAuthURLParam("prompt", "select_account"))}, nil
	case "/api/auth/google/callback", "/api/auth/callback/google":
		state, code := r.URL.Query().Get("state"), r.URL.Query().Get("code")
		if len(state) != 43 {
			return nil, bad
		}
		var row oauthAttempt
		// Consume the state before exchanging the code. The app retains a separate secret ticket.
		e := attempts.FindOneAndDelete(ctx, M{"_id": digest(state), "expires": M{"$gt": time.Now()}}).Decode(&row)
		if e != nil {
			return nil, unauthorized
		}
		if !a.Google.validReturn(row.ReturnTo) {
			return nil, bad
		}
		if code == "" {
			return googleReturn(row.ReturnTo + "?cancelled=1"), nil
		}
		ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
		defer cancel()
		tokens, e := cfg.Exchange(ctx, code, oauth2.VerifierOption(row.Verifier))
		if e != nil {
			return nil, unauthorized
		}
		raw, _ := tokens.Extra("id_token").(string)
		token, e := a.Google.Verify(ctx, raw)
		if e != nil || token.Nonce != row.Nonce {
			return nil, unauthorized
		}
		var claims googleClaims
		if token.Claims(&claims) != nil || claims.Subject == "" || !claims.Verified || !validEmail(claims.Email) {
			return nil, unauthorized
		}
		return a.completeGoogle(ctx, row, claims)
	default:
		var b struct{ Ticket, Proof string }
		if decode(r, &b) != nil || len(b.Ticket) != 43 || len(b.Proof) != 43 {
			return nil, bad
		}
		var completed oauthAttempt
		e := attempts.FindOneAndDelete(ctx, M{"_id": digest(b.Ticket), "proof": digest(b.Proof), "expires": M{"$gt": time.Now()}}).Decode(&completed)
		if e != nil {
			return nil, problem{401, "Google sign-in expired. Please try again."}
		}
		return a.googleSession(ctx, completed.Claims)
	}
}

// The redirect carries only a short-lived proof. The separate ticket stays in the app.
func (a *API) completeGoogle(ctx context.Context, row oauthAttempt, claims googleClaims) (any, error) {
	if !a.Google.validReturn(row.ReturnTo) {
		return nil, bad
	}
	proof := oauth2.GenerateVerifier()
	expires := time.Now().Add(90 * time.Second)
	if row.Expires.Before(expires) {
		expires = row.Expires
	}
	_, e := a.DB.Collection("OAuthAttempt").InsertOne(ctx, M{"_id": row.Ticket, "proof": digest(proof), "claims": claims, "expires": expires})
	if e != nil {
		return nil, e
	}
	return googleReturn(row.ReturnTo + "?proof=" + proof), nil
}

func (a *API) googleSession(ctx context.Context, claims googleClaims) (any, error) {
	var result any
	e := repository.Transaction(ctx, a.DB, func(tx context.Context) error {
		var user member
		accounts, users := a.DB.Collection("Account"), a.DB.Collection("User")
		key := M{"provider": "google", "providerAccountId": claims.Subject}
		var linked struct {
			User ID `bson:"userId"`
		}
		e := accounts.FindOne(tx, key).Decode(&linked)
		switch {
		case errors.Is(e, mongo.ErrNoDocuments):
			// Do not merge an existing password account solely by matching its email.
			user = member{ID: bson.NewObjectID(), Email: strings.ToLower(claims.Email), Username: "member_" + bson.NewObjectID().Hex(), Name: claims.Name, Role: "USER", Image: claims.Image}
			if user.Name == "" {
				user.Name = user.Username
			}
			now := time.Now()
			_, e = users.InsertOne(tx, M{"_id": user.ID, "name": user.Name, "email": user.Email, "image": user.Image, "username": user.Username, "role": "USER", "emailVerified": now, "isVerified": false, "points": 0, "level": 1, "streak": 0, "createdAt": now, "updatedAt": now, "lastActive": now})
			if mongo.IsDuplicateKeyError(e) {
				return problem{409, "An account already exists. Sign in with your original method."}
			}
			if e != nil {
				return e
			}
			key["userId"] = user.ID
			key["type"] = "oauth"
			_, e = accounts.InsertOne(tx, key)
		case e == nil:
			e = users.FindOne(tx, M{"_id": linked.User}, options.FindOne().SetProjection(M{"password": 0})).Decode(&user)
		}
		if e != nil {
			return e
		}
		result, e = a.issue(tx, user)
		return e
	})
	return result, e
}
