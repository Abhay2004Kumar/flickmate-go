package controllers

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"

	"golang.org/x/oauth2"
	"golang.org/x/oauth2/jwt"
)

type Firebase struct {
	endpoint string
	client   *http.Client
}

func NewFirebase(ctx context.Context, project, email, key string) *Firebase {
	if !regexp.MustCompile("^[a-z][a-z0-9-]{4,28}[a-z0-9]$").MatchString(project) || !validEmail(email) || !strings.Contains(key, "BEGIN PRIVATE KEY") {
		return nil
	}
	config := jwt.Config{Email: email, PrivateKey: []byte(strings.ReplaceAll(key, `\n`, "\n")), TokenURL: "https://oauth2.googleapis.com/token", Scopes: []string{"https://www.googleapis.com/auth/firebase.messaging"}}
	transport := &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	client := config.Client(context.WithValue(ctx, oauth2.HTTPClient, transport))
	return &Firebase{endpoint: "https://fcm.googleapis.com/v1/projects/" + project + "/messages:send", client: client}
}

var androidToken = regexp.MustCompile("^[a-zA-Z0-9_-]{8,256}:[a-zA-Z0-9_-]{40,1000}$")

func (f *Firebase) send(ctx context.Context, token string, j job) (expoResult, error) {
	if f == nil || !androidToken.MatchString(token) {
		return expoResult{}, errors.New("FCM unavailable")
	}
	body, _ := json.Marshal(M{"message": M{"token": token, "notification": M{"title": "FlickMate release reminder", "body": j.Body}, "android": M{"notification": M{"channel_id": "releases", "sound": "default"}}, "data": M{"screen": "Notifications", "body": `{"screen":"Notifications"}`, "channelId": "releases"}}})
	req, e := http.NewRequestWithContext(ctx, "POST", f.endpoint, bytes.NewReader(body))
	if e != nil {
		return expoResult{}, e
	}
	req.Header.Set("Content-Type", "application/json")
	res, e := f.client.Do(req)
	if e != nil {
		return expoResult{}, errors.New("FCM request failed")
	}
	defer res.Body.Close()
	var response struct {
		Name  string
		Error struct{ Details []struct{ ErrorCode string } }
	}
	if json.NewDecoder(io.LimitReader(res.Body, 65536)).Decode(&response) != nil {
		return expoResult{}, errors.New("FCM response invalid")
	}
	if res.StatusCode == 200 && response.Name != "" {
		return expoResult{Status: "ok"}, nil
	}
	for _, detail := range response.Error.Details {
		if detail.ErrorCode == "UNREGISTERED" {
			var result expoResult
			result.Details.Error = "DeviceNotRegistered"
			return result, nil
		}
	}
	return expoResult{}, errors.New("FCM rejected message")
}
