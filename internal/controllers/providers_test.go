package controllers

import (
	"context"
	"encoding/json"
	"flickmate-go/internal/repository"
	"fmt"
	"github.com/stripe/stripe-go/v84/webhook"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"
)

func TestIntegrations(t *testing.T) {
	if os.Getenv("FLICKMATE_LOCAL_TEST") != "1" {
		t.Skip("requires local replica")
	}
	ctx := context.Background()
	db, e := repository.Connect("mongodb://127.0.0.1:27018/flickmate_provider_test_" + bson.NewObjectID().Hex() + "?replicaSet=flickmate")
	if e != nil {
		t.Fatal(e)
	}
	defer db.Client().Disconnect(ctx)
	defer db.Drop(ctx)
	if e = repository.Indexes(ctx, db); e != nil {
		t.Fatal(e)
	}
	api := &API{DB: db, Google: NewGoogle("local", "secret", "https://server.test/api/auth/google/callback")}
	start, e := api.OAuth(httptest.NewRequest("POST", "/api/auth/google/start", strings.NewReader(`{"returnTo":"flickmate://auth/google"}`)), ID{})
	if e != nil {
		t.Fatal(e)
	}
	target, _ := url.Parse(start.(M)["url"].(string))
	q := target.Query()
	if q.Get("nonce") == "" || q.Get("code_challenge_method") != "S256" || len(q.Get("state")) != 43 {
		t.Fatal("missing OAuth controls")
	}
	if _, e = api.OAuth(httptest.NewRequest("GET", "/api/auth/google/callback?state="+strings.Repeat("x", 43)+"&code=invalid", nil), ID{}); e == nil {
		t.Fatal("unknown state accepted")
	}
	ticket := start.(M)["ticket"].(string)
	claims := googleClaims{Subject: "fixture", Email: "test@example.org", Name: "Member", Verified: true}
	if _, e = api.OAuth(httptest.NewRequest("POST", "/api/auth/google/start", strings.NewReader(`{"returnTo":"https://untrusted.example"}`)), ID{}); e == nil {
		t.Fatal("untrusted redirect")
	}
	var attempt oauthAttempt
	if e = db.Collection("OAuthAttempt").FindOne(ctx, M{"_id": digest(q.Get("state"))}).Decode(&attempt); e != nil {
		t.Fatal(e)
	}
	result, e := api.completeGoogle(ctx, attempt, claims)
	if e != nil {
		t.Fatal(e)
	}
	dest, e := url.Parse(string(result.(googleReturn)))
	if e != nil || dest.Scheme != "flickmate" || dest.Host != "auth" || dest.Path != "/google" || strings.Contains(dest.String(), ticket) {
		t.Fatal("unexpected handoff")
	}
	proof := dest.Query().Get("proof")
	finish := func() (any, error) {
		return api.OAuth(httptest.NewRequest("POST", "/api/auth/google/finish", strings.NewReader(fmt.Sprintf(`{"ticket":"%s","proof":"%s"}`, ticket, proof))), ID{})
	}
	real := proof
	proof = strings.Repeat("z", 43)
	if _, e = finish(); e == nil {
		t.Fatal("wrong proof accepted")
	}
	proof = real
	session, e := finish()
	if e != nil {
		t.Fatal(e)
	}
	if _, e = finish(); e == nil {
		t.Fatal("ticket reused")
	}
	user := session.(M)["user"].(member)
	again, e := api.googleSession(ctx, claims)
	if e != nil || again.(M)["user"].(member).ID != user.ID {
		t.Fatal("Google identity linkage failed", e)
	}
	claims.Subject = "other"
	if _, e = api.googleSession(ctx, claims); e == nil {
		t.Fatal("email merged without proof of account linkage")
	}
	api.Delivery = Delivery{Host: "smtp.example.invalid", Port: 587, From: "app@example.org", User: "example", Password: "fixture", Contact: "help@example.org", Push: true}
	var receipt string
	contact := func(subject string) error {
		data, _ := json.Marshal(M{"name": "Local", "subject": subject, "email": "user@example.org", "message": "test"})
		result, e := api.Contact(httptest.NewRequest("POST", "/api/contact", strings.NewReader(string(data))), ID{})
		if e == nil {
			receipt = result.(M)["receipt"].(string)
		}
		return e
	}
	if contact("Hello\r\nCc: another@example.org") == nil || contact("Local check") != nil {
		t.Fatal("mail validation")
	}
	status := func(token string) (any, error) {
		body, _ := json.Marshal(M{"receipt": token})
		return api.ContactStatus(httptest.NewRequest("POST", "/api/contact/status", strings.NewReader(string(body))), ID{})
	}
	if _, e = status(strings.Repeat("a", 32)); e == nil {
		t.Fatal("other receipt accepted")
	}
	if v, e := status(receipt); e != nil || v.(M)["status"] != "queued" {
		t.Fatal("missing queued receipt", v, e)
	}
	jobs := db.Collection("DeliveryJob")
	jobID := M{"_id": "contact:" + digest(receipt)}
	if _, err := jobs.UpdateOne(ctx, jobID, M{"$set": M{"attempts": 1, "lease": bson.NewObjectID()}}); err != nil {
		t.Fatal(err)
	}
	if v, err := status(receipt); err != nil || v.(M)["status"] != "queued" {
		t.Fatal("first send is still in flight", v, err)
	}
	if _, err := jobs.UpdateOne(ctx, jobID, M{"$unset": M{"lease": ""}}); err != nil {
		t.Fatal(err)
	}
	if v, err := status(receipt); err != nil || v.(M)["status"] != "retrying" {
		t.Fatal("first retry", v, err)
	}
	for _, failed := range []bool{false, true} {
		_, e = db.Collection("DeliveryJob").UpdateOne(ctx, M{"_id": "contact:" + digest(receipt)}, M{"$set": M{"failed": failed}})
		if e != nil {
			t.Fatal(e)
		}
		want := "accepted"
		if failed {
			want = "failed"
		}
		if v, e := status(receipt); e != nil || v.(M)["status"] != want {
			t.Fatal("wrong status", v, e)
		}
	}
	api.Stripe = Stripe{Secret: "sk_test_local", Signing: "whsec_local", Origin: "http://localhost:4100"}
	const paid = `{"id":"cs_test_fixture","metadata":{"type":"donation","platform":"FlickMate"},"mode":"payment","currency":"inr","amount_total":5000,"customer_email":"donor@example.org","payment_status":"paid"}`
	api.Stripe.Client = &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		if r.Method == "GET" && r.URL.Path == "/v1/checkout/sessions/cs_test_fixture" {
			return response(paid), nil
		}
		if r.FormValue("line_items[0][price_data][unit_amount]") != "5000" || r.Header.Get("Idempotency-Key") == "" {
			t.Error("bad checkout form")
		}
		return response(`{"id":"cs_test_fixture","url":"https://checkout.stripe.com/c/pay/test"}`), nil
	})}
	if _, e = api.Checkout(httptest.NewRequest("POST", "/api/payments/checkout", strings.NewReader(`{"amount":5000,"donorEmail":"donor@example.org"}`)), ID{}); e != nil {
		t.Fatal(e)
	}
	raw := `{"type":"checkout.session.completed","data":{"object":` + paid + `}}`
	signed := webhook.GenerateTestSignedPayload(&webhook.UnsignedPayload{Payload: []byte(raw), Secret: api.Stripe.Signing})
	post := func(payload string) error {
		r := httptest.NewRequest("POST", "/api/payments/webhook", strings.NewReader(payload))
		r.Header.Set("Stripe-Signature", signed.Header)
		_, e := api.Webhook(r, ID{})
		return e
	}
	if post(raw+" ") == nil {
		t.Fatal("accepted tampered webhook")
	}
	for range 2 {
		if e = post(raw); e != nil {
			t.Fatal(e)
		}
	}
	count := func(coll string, n int64) {
		t.Helper()
		if got, e := db.Collection(coll).CountDocuments(ctx, M{}); e != nil || got != n {
			t.Fatal(coll, got, e)
		}
	}
	if conf, err := api.PaymentConfig(nil, ID{}); err != nil || conf.(M)["enabled"] != true || conf.(M)["test"] != true {
		t.Fatal("payment config", err)
	}
	if msg, err := api.PaymentReturn(httptest.NewRequest("GET", "/api/payments/return?session_id=cs_test_fixture", nil), ID{}); err != nil || !strings.Contains(string(msg.(BrowserText)), "Thank you") {
		t.Fatal("confirmation failed", err)
	}
	count("Donation", 1)
	count("DeliveryJob", 2)
	req := httptest.NewRequest("POST", "/api/devices", strings.NewReader(`{"token":"ExpoPushToken[fixture_token]"}`))
	req.Header.Set("Authorization", "Bearer "+session.(M)["token"].(string))
	if _, e = api.Devices(req, user.ID); e != nil {
		t.Fatal(e)
	}
	_, e = db.Collection("ReleaseReminder").InsertOne(ctx, M{"_id": "reminder", "title": "Local test", "userId": user.ID, "due": time.Now().Add(-time.Minute)})
	if e != nil {
		t.Fatal(e)
	}
	for range 2 {
		if e = api.schedule(ctx); e != nil {
			t.Fatal(e)
		}
	}
	count("DeliveryJob", 3)
	workerCtx, stopWorker := context.WithCancel(ctx)
	defer stopWorker()
	api.Delivery.HTTP = &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		if strings.HasSuffix(r.URL.Path, "/send") {
			stopWorker() // shutdown between the provider response and the lease write
			return response(`{"data":{"status":"ok","id":"receipt"}}`), nil
		}
		return response(`{"data":{"receipt":{"status":"error","details":{"error":"DeviceNotRegistered"}}}}`), nil
	})}
	if !api.work(workerCtx, []string{"push"}) {
		t.Fatal("push not claimed")
	}
	update, e := db.Collection("DeliveryJob").UpdateOne(ctx, M{"receipt": "receipt"}, M{"$set": M{"next": time.Now().Add(-time.Minute)}}, options.UpdateOne())
	if e != nil || update.MatchedCount != 1 {
		t.Fatal("receipt not stored", e)
	}
	if !api.work(ctx, []string{"push"}) {
		t.Fatal("receipt not checked")
	}
	count("PushDevice", 0)
	done := make(chan struct{})
	stopped, cancelWorker := context.WithCancel(ctx)
	cancelWorker()
	go func() { defer close(done); api.RunDelivery(stopped) }()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("delivery workers did not stop")
	}
	movieID, sid := bson.NewObjectID(), bson.NewObjectID()
	_, e = db.Collection("Movie").InsertOne(ctx, M{"_id": movieID, "tmdbId": 101, "title": "Upcoming"})
	if e != nil {
		t.Fatal(e)
	}
	_, e = db.Collection("StreamingAvailability").InsertOne(ctx, M{"_id": sid, "movieId": movieID, "platform": "NETFLIX", "region": "IN", "availableFrom": time.Now().UTC().Add(48 * time.Hour)})
	if e != nil {
		t.Fatal(e)
	}
	for _, tc := range []struct {
		query string
		want  int
	}{{"market=IN&services=8", 1}, {"market=US&services=8", 0}, {"market=IN&services=9", 0}} {
		page, e := api.schedulePage(httptest.NewRequest("GET", "/api/streaming?mode=ott&"+tc.query, nil))
		if e != nil || len(page.(M)["items"].([]M)) != tc.want {
			t.Fatal(tc.query, page, e)
		}
	}
	remind := func(region string) error {
		body := fmt.Sprintf(`{"key":"movie:101","kind":"ott-%s","region":"%s"}`, sid.Hex(), region)
		_, e := api.Reminders(httptest.NewRequest("POST", "/api/reminders", strings.NewReader(body)), user.ID)
		return e
	}
	if remind("US") == nil {
		t.Fatal("schedule accepted for incorrect region")
	}
	if e = remind("IN"); e != nil {
		t.Fatal(e)
	}
	count("ReleaseReminder", 2)
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func response(body string) *http.Response {
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body)), Header: http.Header{}}
}

func TestGoogleRedirect(t *testing.T) {
	if NewGoogle("a", "b", LocalGoogleCallback) == nil {
		t.Fatal("local callback unavailable")
	}
	for _, invalid := range []string{"http://localhost:3001/api/auth/callback/google", "http://example.org/api/auth/google/callback", "https://example.org/api/auth/callback/google"} {
		if NewGoogle("a", "b", invalid) != nil {
			t.Fatal("unexpected callback", invalid)
		}
	}
}

func TestGoogleExpoReturns(t *testing.T) {
	local := NewGoogle("client", "secret", LocalGoogleCallback)
	hosted := NewGoogle("client", "secret", "https://server.test/api/auth/google/callback")
	for _, host := range []string{"localhost", "127.0.0.1"} {
		for _, port := range []string{"8081", "8082"} {
			origin := host + ":" + port
			for _, target := range []string{"exp://" + origin + "/--/auth/google", "http://" + origin + "/"} {
				if !local.validReturn(target) || hosted.validReturn(target) {
					t.Errorf("wrong preview access for %s", target)
				}
			}
		}
	}
	for _, g := range []*Google{local, hosted} {
		if !g.validReturn("flickmate://auth/google") {
			t.Error("native handoff rejected")
		}
		for _, target := range []string{"http://localhost:8081/other", "http://localhost:8081/?next=example", "exp://localhost:8083/--/auth/google", "http://localhost.example:8081/", "exp://127.0.0.1:8081/--/auth/google#preview"} {
			if g.validReturn(target) {
				t.Errorf("unexpected handoff %s", target)
			}
		}
	}
}
