package controllers

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

func TestNativeDelivery(t *testing.T) {
	token := strings.Repeat("a", 22) + ":" + strings.Repeat("b", 130)
	for _, tc := range []struct {
		code int
		body string
		want string
	}{
		{200, `{"name":"projects/fake/messages/sent"}`, "ok"},
		{404, `{"error":{"details":[{"errorCode":"UNREGISTERED"}]}}`, "DeviceNotRegistered"},
		{403, `{"error":{"status":"PERMISSION_DENIED"}}`, "retry"},
	} {
		f := Firebase{endpoint: "https://local.test/messages:send", client: &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
			var payload struct {
				Message struct {
					Token string
					Data  map[string]string
				}
			}
			if json.NewDecoder(r.Body).Decode(&payload) != nil || payload.Message.Token != token || payload.Message.Data["screen"] != "Notifications" {
				t.Fatal("invalid message")
			}
			res := response(tc.body)
			res.StatusCode = tc.code
			return res, nil
		})}}
		got, e := f.send(context.Background(), token, job{Body: "Fixture"})
		if tc.want == "retry" && e == nil || tc.want != "retry" && (e != nil || got.Status != tc.want && got.Details.Error != tc.want) {
			t.Fatal(tc.want, got, e)
		}
	}
}
