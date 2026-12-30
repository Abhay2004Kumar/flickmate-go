package controllers

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/mail"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"flickmate-go/internal/repository"
	"github.com/stripe/stripe-go/v84/webhook"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

type Stripe struct {
	Secret, Signing, Origin string
	Live                    bool
	Client                  *http.Client
}

func (s Stripe) enabled() bool {
	u, e := url.Parse(s.Origin)
	if e != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Path != "" {
		return false
	}
	if s.Live {
		return strings.HasPrefix(s.Secret, "sk_live_") && u.Scheme == "https" && strings.HasPrefix(s.Signing, "whsec_")
	}
	return strings.HasPrefix(s.Secret, "sk_test_") && (u.Scheme == "https" || u.Scheme == "http")
}
func validEmail(v string) bool {
	email, e := mail.ParseAddress(v)
	return e == nil && email.Address == v && len(v) <= 254 && !strings.ContainsAny(v, "\r\n")
}
func (a *API) PaymentConfig(*http.Request, ID) (any, error) {
	return M{"enabled": a.DB != nil && a.Stripe.enabled(), "test": !a.Stripe.Live && a.Stripe.enabled()}, nil
}

type checkout struct {
	ID, URL, Currency, Mode string
	Paid                    string                 `json:"payment_status"`
	Email                   string                 `json:"customer_email"`
	Details                 struct{ Email string } `json:"customer_details"`
	Amount                  int                    `json:"amount_total"`
	Live                    bool                   `json:"livemode"`
	Metadata                map[string]string
}

var sessionPattern = regexp.MustCompile("^cs_(test|live)_[a-zA-Z0-9]{1,200}$")

func (s Stripe) call(ctx context.Context, path string, form url.Values, key string) (checkout, error) {
	var out checkout
	method := "GET"
	if form != nil {
		method = "POST"
	}
	req, e := http.NewRequestWithContext(ctx, method, "https://api.stripe.com/v1/checkout/sessions"+path, strings.NewReader(form.Encode()))
	if e != nil {
		return out, e
	}
	req.SetBasicAuth(s.Secret, "")
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Idempotency-Key", key)
	}
	client := s.Client
	if client == nil {
		client = &http.Client{Timeout: 12 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	}
	res, e := client.Do(req)
	if e != nil {
		return out, e
	}
	defer res.Body.Close()
	if res.StatusCode != 200 || json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&out) != nil {
		return out, problem{503, "Checkout unavailable. Try again later."}
	}
	return out, nil
}
func (a *API) Checkout(r *http.Request, _ ID) (any, error) {
	s := a.Stripe
	if !s.enabled() {
		return nil, problem{503, "Donations are unavailable."}
	}
	var b struct {
		Amount                           int
		DonorEmail, DonorName, RequestID string
	}
	if decode(r, &b) != nil || b.Amount < 5000 || b.Amount > 99999900 || b.Amount%100 != 0 || !validEmail(b.DonorEmail) || len(b.DonorName) > 100 || strings.ContainsAny(b.DonorName, "\r\n") || len(b.RequestID) > 100 {
		return nil, problem{400, "Enter your email and a whole rupee amount of at least 50."}
	}
	if ok, wait := a.rateLimiters().checkoutGlobal.Allow("global"); !ok {
		return nil, tooMany(wait)
	}
	if ok, wait := a.rateLimiters().checkoutMail.Allow(strings.ToLower(b.DonorEmail)); !ok {
		return nil, tooMany(wait)
	}
	if b.RequestID == "" {
		b.RequestID = bson.NewObjectID().Hex()
	}
	key := digest(fmt.Sprintf("checkout:%s:%s:%d", b.RequestID, b.DonorEmail, b.Amount))
	back := s.Origin + "/api/payments/return"
	form := url.Values{"mode": {"payment"}, "submit_type": {"donate"}, "success_url": {back + "?session_id={CHECKOUT_SESSION_ID}"}, "cancel_url": {back}, "customer_email": {b.DonorEmail}, "metadata[platform]": {"FlickMate"}, "metadata[type]": {"donation"}, "payment_intent_data[receipt_email]": {b.DonorEmail}, "line_items[0][quantity]": {"1"}, "line_items[0][price_data][currency]": {"inr"}, "line_items[0][price_data][unit_amount]": {strconv.Itoa(b.Amount)}, "line_items[0][price_data][product_data][name]": {"Support FlickMate"}}
	session, e := s.call(r.Context(), "", form, key)
	if e != nil {
		return nil, e
	}
	if !strings.HasPrefix(session.URL, "https://checkout.stripe.com/") || !sessionPattern.MatchString(session.ID) || session.Live != s.Live {
		return nil, bad
	}
	return M{"url": session.URL}, nil
}
func (a *API) confirm(ctx context.Context, c checkout) error {
	if !sessionPattern.MatchString(c.ID) || c.Live != a.Stripe.Live || c.Mode != "payment" || c.Metadata["platform"] != "FlickMate" || c.Metadata["type"] != "donation" || c.Currency != "inr" || c.Paid != "paid" || c.Amount < 5000 || c.Amount%100 != 0 {
		return bad
	}
	if c.Email == "" {
		c.Email = c.Details.Email
	}
	return repository.Transaction(ctx, a.DB, func(tx context.Context) error {
		res, e := a.DB.Collection("Donation").UpdateOne(tx, M{"_id": c.ID}, M{"$setOnInsert": M{"amount": c.Amount, "currency": c.Currency, "live": c.Live, "createdAt": time.Now()}}, options.UpdateOne().SetUpsert(true))
		if e != nil || res.UpsertedCount == 0 || !a.Delivery.MailEnabled() || !validEmail(c.Email) {
			return e
		}
		return a.enqueueMail(tx, "donation:"+c.ID, c.Email, "", "Thank you for supporting FlickMate", fmt.Sprintf("Thank you for your contribution of INR %d to FlickMate. Your payment receipt is provided by Stripe.", c.Amount/100))
	})
}
func (a *API) PaymentReturn(r *http.Request, _ ID) (any, error) {
	id := r.URL.Query().Get("session_id")
	if id == "" {
		return BrowserText("Checkout cancelled. Return to FlickMate."), nil
	}
	if !a.Stripe.enabled() || !sessionPattern.MatchString(id) {
		return nil, bad
	}
	c, e := a.Stripe.call(r.Context(), "/"+id, nil, "")
	if e != nil || c.ID != id || a.confirm(r.Context(), c) != nil {
		return BrowserText("Payment not confirmed yet. Check your Stripe receipt before trying again."), nil
	}
	return BrowserText("Thank you for supporting FlickMate! You can now return to the app."), nil
}
func (a *API) Webhook(r *http.Request, _ ID) (any, error) {
	s := a.Stripe
	if !s.enabled() || !strings.HasPrefix(s.Signing, "whsec_") {
		return nil, problem{503, "Webhook unavailable."}
	}
	body, e := io.ReadAll(r.Body)
	if e != nil || webhook.ValidatePayload(body, r.Header.Get("Stripe-Signature"), s.Signing) != nil {
		return nil, bad
	}
	var event struct {
		Type string
		Data struct{ Object checkout }
	}
	if json.Unmarshal(body, &event) != nil {
		return nil, bad
	}
	if event.Type != "checkout.session.completed" && event.Type != "checkout.session.async_payment_succeeded" {
		return ok, nil
	}
	session := event.Data.Object
	if session.Metadata["platform"] != "FlickMate" || session.Paid != "paid" {
		return ok, nil
	}
	return ok, a.confirm(r.Context(), session)
}
func (a *API) Contact(r *http.Request, _ ID) (any, error) {
	var b struct{ Name, Email, Subject, Message string }
	if decode(r, &b) != nil || !valid(b.Name, 100) || !valid(b.Subject, 150) || !valid(b.Message, 5000) || strings.ContainsAny(b.Subject+b.Name, "\r\n") || !validEmail(b.Email) {
		return nil, bad
	}
	if !a.Delivery.MailEnabled() || !validEmail(a.Delivery.Contact) {
		return nil, problem{503, "Contact email is unavailable."}
	}
	if ok, wait := a.rateLimiters().contactGlobal.Allow("global"); !ok {
		return nil, tooMany(wait)
	}
	if ok, wait := a.rateLimiters().contactMail.Allow(strings.ToLower(b.Email)); !ok {
		return nil, tooMany(wait)
	}
	var receipt [24]byte
	rand.Read(receipt[:])
	token := base64.RawURLEncoding.EncodeToString(receipt[:])
	e := a.enqueueMail(r.Context(), "contact:"+digest(token), a.Delivery.Contact, b.Email, "FlickMate - "+b.Subject, b.Name+" ("+b.Email+")\n\n"+b.Message)
	return M{"queued": true, "receipt": token}, e
}

// Status requires a random receipt and never exposes addresses, message text or SMTP errors.
func (a *API) ContactStatus(r *http.Request, _ ID) (any, error) {
	var b struct{ Receipt string }
	if decode(r, &b) != nil || len(b.Receipt) != 32 {
		return nil, bad
	}
	var row struct {
		Failed   *bool
		Attempts int
		Lease    *bson.ObjectID
	}
	e := a.DB.Collection("DeliveryJob").FindOne(r.Context(), M{"_id": "contact:" + digest(b.Receipt), "kind": "mail"}, options.FindOne().SetProjection(M{"failed": 1, "attempts": 1, "lease": 1})).Decode(&row)
	if e != nil {
		return nil, e
	}
	status := "queued"
	if row.Failed != nil {
		if *row.Failed {
			status = "failed"
		} else {
			status = "accepted"
		}
	} else if row.Attempts > 1 || (row.Attempts == 1 && row.Lease == nil) {
		status = "retrying"
	}
	return M{"status": status}, nil
}
