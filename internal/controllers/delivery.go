package controllers

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/wneessen/go-mail"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"io"
	"log"
	"net/http"
	"regexp"
	"sync"
	"time"
)

type Delivery struct {
	Firebase                            *Firebase
	Host, User, Password, From, Contact string
	Port                                int
	SSL, Push                           bool
	ExpoToken                           string
	HTTP                                *http.Client
}

func (d Delivery) MailEnabled() bool {
	return d.Host != "" && d.User != "" && d.Password != "" && validEmail(d.From) && d.Port > 0 && d.Port <= 65535
}

type job struct {
	ID                                                        string `bson:"_id"`
	Kind, To, Reply, Subject, Body, Receipt, Device, Reminder string
	Owner                                                     ID
	Attempts                                                  int
}

func (a *API) enqueueMail(ctx context.Context, key, to, reply, subject, body string) error {
	_, e := a.DB.Collection("DeliveryJob").InsertOne(ctx, M{"_id": key, "kind": "mail", "to": to, "reply": reply, "subject": subject, "body": body, "next": time.Now(), "attempts": 0})
	return e
}
func (d Delivery) sendMail(ctx context.Context, j job) error {
	if !d.MailEnabled() {
		return errors.New("mail disabled")
	}
	opts := []mail.Option{mail.WithPort(d.Port), mail.WithSMTPAuth(mail.SMTPAuthPlain), mail.WithUsername(d.User), mail.WithPassword(d.Password), mail.WithTimeout(12 * time.Second)}
	if d.SSL || d.Port == 465 {
		opts = append(opts, mail.WithSSL())
	} else {
		opts = append(opts, mail.WithTLSPolicy(mail.TLSMandatory))
	}
	client, e := mail.NewClient(d.Host, opts...)
	if e != nil {
		return e
	}
	msg := mail.NewMsg()
	if e = msg.From(d.From); e != nil {
		return e
	}
	if e = msg.To(j.To); e != nil {
		return e
	}
	if j.Reply != "" {
		if e = msg.ReplyTo(j.Reply); e != nil {
			return e
		}
	}
	msg.Subject(j.Subject)
	msg.SetBodyString(mail.TypeTextPlain, j.Body)
	return client.DialAndSendWithContext(ctx, msg)
}

var tokenPattern = regexp.MustCompile(`^(Expo|Exponent)PushToken\[[A-Za-z0-9_-]{8,200}\]$`)

func (a *API) Devices(r *http.Request, id ID) (any, error) {
	session := digest(r.Header.Get("Authorization")[7:])
	devices := a.DB.Collection("PushDevice")
	if r.Method == "DELETE" {
		_, e := devices.DeleteMany(r.Context(), M{"session": session, "owner": id})
		return ok, e
	}
	if r.Method == "GET" || r.Method == "HEAD" {
		n, e := devices.CountDocuments(r.Context(), M{"session": session, "owner": id})
		return M{"enabled": a.Delivery.Push, "fcm": a.Delivery.Firebase != nil, "registered": n > 0}, e
	}
	if !a.Delivery.Push {
		return nil, problem{503, "Push notifications are disabled."}
	}
	var b struct{ Token string }
	if decode(r, &b) != nil || !(tokenPattern.MatchString(b.Token) || a.Delivery.Firebase != nil && androidToken.MatchString(b.Token)) {
		return nil, bad
	}
	key := digest(b.Token)
	existing, e := devices.CountDocuments(r.Context(), M{"_id": key, "owner": id})
	if e != nil {
		return nil, e
	}
	if existing == 0 {
		owned, e := devices.CountDocuments(r.Context(), M{"owner": id})
		if e != nil {
			return nil, e
		}
		if owned >= 10 {
			return nil, retryProblem{problem: problem{429, "Device limit reached. Remove an existing device first."}, retryAfter: 60}
		}
	}
	_, e = devices.UpdateOne(r.Context(), M{"_id": key}, M{"$set": M{"owner": id, "session": session, "token": b.Token, "updatedAt": time.Now()}}, options.UpdateOne().SetUpsert(true))
	return ok, e
}

type expoResult struct {
	ID, Status string
	Details    struct{ Error string }
}

func (d Delivery) expo(ctx context.Context, token string, j job) (expoResult, error) {
	path := "send"
	data := M{"to": token, "sound": "default", "channelId": "releases", "title": "FlickMate release reminder", "body": j.Body, "data": M{"screen": "Notifications"}}
	if j.Receipt != "" {
		path = "getReceipts"
		data = M{"ids": []string{j.Receipt}}
	}
	payload, _ := json.Marshal(data)
	req, e := http.NewRequestWithContext(ctx, "POST", "https://exp.host/--/api/v2/push/"+path, bytes.NewReader(payload))
	if e != nil {
		return expoResult{}, e
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	if d.ExpoToken != "" {
		req.Header.Set("Authorization", "Bearer "+d.ExpoToken)
	}
	client := d.HTTP
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	}
	res, e := client.Do(req)
	if e != nil {
		return expoResult{}, e
	}
	defer res.Body.Close()
	var response struct{ Data json.RawMessage }
	if res.StatusCode != 200 || json.NewDecoder(io.LimitReader(res.Body, 65536)).Decode(&response) != nil {
		return expoResult{}, errors.New("expo unavailable")
	}
	var result expoResult
	if j.Receipt != "" {
		var receipts map[string]expoResult
		e = json.Unmarshal(response.Data, &receipts)
		result = receipts[j.Receipt]
	} else {
		e = json.Unmarshal(response.Data, &result)
		if e != nil {
			var tickets []expoResult
			if json.Unmarshal(response.Data, &tickets) == nil && len(tickets) == 1 {
				result = tickets[0]
				e = nil
			}
		}
	}
	return result, e
}

// Expand due reminders once per device. Deterministic job IDs make a repeated scan safe.
func (a *API) schedule(ctx context.Context) error {
	now := time.Now()
	reminders := a.DB.Collection("ReleaseReminder")
	cur, e := reminders.Find(ctx, M{"due": M{"$lte": now, "$gt": now.Add(-24 * time.Hour)}, "scheduled": M{"$ne": true}}, options.Find().SetLimit(100))
	if e != nil {
		return e
	}
	defer cur.Close(ctx)
	for cur.Next(ctx) {
		var row struct {
			ID    string `bson:"_id"`
			User  ID     `bson:"userId"`
			Title string
			Due   time.Time
		}
		if e = cur.Decode(&row); e != nil {
			return e
		}
		var devices []struct {
			Key string `bson:"_id"`
		}
		c, e := a.DB.Collection("PushDevice").Find(ctx, M{"owner": row.User})
		if e != nil {
			return e
		}
		if e = c.All(ctx, &devices); e != nil {
			return e
		}
		for _, v := range devices {
			key := digest(fmt.Sprintf("%s:%s:%d", v.Key, row.ID, row.Due.Unix()))
			_, e = a.DB.Collection("DeliveryJob").UpdateOne(ctx, M{"_id": key}, M{"$setOnInsert": M{"kind": "push", "device": v.Key, "owner": row.User, "reminder": row.ID, "body": row.Title + " is scheduled for release today.", "next": now, "attempts": 0}}, options.UpdateOne().SetUpsert(true))
			if e != nil {
				return e
			}
		}
		if _, e = reminders.UpdateOne(ctx, M{"_id": row.ID, "due": row.Due}, M{"$set": M{"scheduled": true}}); e != nil {
			return e
		}
	}
	return cur.Err()
}
func (a *API) deliver(ctx context.Context, j job) (string, error) {
	if j.Kind == "mail" {
		return "", a.Delivery.sendMail(ctx, j)
	}
	var dev struct{ Token, Session string }
	filter := M{"_id": j.Device, "owner": j.Owner}
	devices := a.DB.Collection("PushDevice")
	if e := devices.FindOne(ctx, filter).Decode(&dev); e != nil {
		if errors.Is(e, mongo.ErrNoDocuments) {
			return "", nil
		}
		return "", e
	}
	if j.Receipt == "" {
		if e := a.DB.Collection("Session").FindOne(ctx, M{"userId": j.Owner, "sessionToken": dev.Session, "expires": M{"$gt": time.Now()}}).Err(); e != nil {
			if errors.Is(e, mongo.ErrNoDocuments) {
				_, e = devices.DeleteOne(ctx, M{"_id": j.Device, "session": dev.Session})
				return "", e
			}
			return "", e
		}
		p, e := a.prefs(ctx, j.Owner)
		if e != nil {
			return "", e
		}
		if !p.Mood.Notifications || !p.Mood.Alerts["pushNotifications"] || !p.Mood.Alerts["newReleases"] {
			return "", nil
		}
		if e := a.DB.Collection("ReleaseReminder").FindOne(ctx, M{"_id": j.Reminder, "userId": j.Owner}).Err(); e != nil {
			if errors.Is(e, mongo.ErrNoDocuments) {
				return "", nil
			}
			return "", e
		}
	}
	native := androidToken.MatchString(dev.Token)
	var result expoResult
	var e error
	if native {
		result, e = a.Delivery.Firebase.send(ctx, dev.Token, j)
	} else {
		result, e = a.Delivery.expo(ctx, dev.Token, j)
	}
	if e != nil {
		return "", e
	}
	if result.Details.Error == "DeviceNotRegistered" {
		_, e = devices.DeleteOne(ctx, M{"_id": j.Device, "session": dev.Session})
		return "", e
	}
	if result.Status != "ok" || !native && j.Receipt == "" && result.ID == "" {
		return "", errors.New("expo delivery not confirmed")
	}
	if j.Receipt == "" {
		return result.ID, nil
	}
	return "", nil
}
func (a *API) work(ctx context.Context, kinds []string) bool {
	coll := a.DB.Collection("DeliveryJob")
	now := time.Now()
	lease := bson.NewObjectID()
	var j job
	err := coll.FindOneAndUpdate(ctx, M{"kind": M{"$in": kinds}, "next": M{"$lte": now}}, M{"$set": M{"next": now.Add(time.Minute), "lease": lease}, "$inc": M{"attempts": 1}}, options.FindOneAndUpdate().SetSort(M{"next": 1}).SetReturnDocument(options.After)).Decode(&j)
	if err != nil {
		if !errors.Is(err, mongo.ErrNoDocuments) && ctx.Err() == nil {
			log.Print("Delivery queue read failed")
		}
		return false
	}
	sendCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	receipt, e := a.deliver(sendCtx, j)
	cancel()
	set := M{}
	unset := M{"lease": ""}
	switch {
	case e != nil && j.Attempts < 6:
		set["next"] = now.Add(time.Minute * time.Duration(1<<min(j.Attempts-1, 5)))
	case e == nil && receipt != "":
		set["next"] = now.Add(15 * time.Minute)
		set["receipt"] = receipt
		set["attempts"] = 0
	default:
		set["failed"] = e != nil
		set["expires"] = now.Add(7 * 24 * time.Hour)
		for _, k := range []string{"next", "body", "subject", "reply", "to"} {
			unset[k] = ""
		}
		if e != nil {
			log.Printf("Delivery exhausted retries for %s", j.Kind)
		}
	}
	// Finish the lease write even when shutdown cancels the worker after a send.
	ack, stop := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer stop()
	result, err := coll.UpdateOne(ack, M{"_id": j.ID, "lease": lease}, M{"$set": set, "$unset": unset})
	if err != nil {
		log.Print("Delivery lease update failed")
	} else if result.MatchedCount == 0 {
		log.Print("Delivery lease changed before acknowledgement")
	}
	return true
}
func (a *API) RunDelivery(ctx context.Context) {
	if a.DB == nil {
		return
	}
	kinds := []string{}
	if a.Delivery.MailEnabled() {
		kinds = append(kinds, "mail")
	}
	if a.Delivery.Push {
		kinds = append(kinds, "push")
	}
	if len(kinds) == 0 {
		return
	}
	var workers sync.WaitGroup
	for range 3 {
		workers.Go(func() {
			tick := time.NewTicker(3 * time.Second)
			defer tick.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-tick.C:
					for ctx.Err() == nil && a.work(ctx, kinds) {
					}
				}
			}
		})
	}
	if a.Delivery.Push {
		workers.Go(func() {
			tick := time.NewTicker(time.Minute)
			defer tick.Stop()
			for {
				if e := a.schedule(ctx); e != nil && ctx.Err() == nil {
					log.Print("Reminder scan failed")
				}
				select {
				case <-ctx.Done():
					return
				case <-tick.C:
				}
			}
		})
	}
	workers.Wait()
}
