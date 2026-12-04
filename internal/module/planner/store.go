// The planner's write side lives in MongoDB (the old planner-be database) until it moves to Postgres.
package planner

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"net/mail"
	"slices"
	"strings"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"ledger-backend/internal/httpx"
)

// Person is a ledger user as the planner stores them. There is no planner login and no planner role.
type Person struct {
	ID   bson.ObjectID `json:"id"`
	Name string        `json:"name"`
}

type store struct {
	db     *mongo.Database
	me     Person
	people []Person
}

type handler func(w http.ResponseWriter, r *http.Request, me Person) error

// problem is an error whose message is safe to send.
type problem struct {
	status int
	msg    string
}

func (p problem) Error() string { return p.msg }

func invalid(msg string) error { return problem{400, msg} }

// serve turns the handler's error into a reply.
func (s store) serve(h handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.db == nil && r.URL.Path != "/planner/me/team" {
			httpx.Err(w, 503, "the planner is not set up: MONGODB_URI is missing")
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
		defer cancel()
		err := h(w, r.WithContext(ctx), s.me)
		var p problem
		switch {
		case err == nil:
		case errors.As(err, &p):
			httpx.Err(w, p.status, p.msg)
		default:
			log.Printf("planner %s %s: %v", r.Method, r.URL.Path, err)
			httpx.Err(w, 500, "the planner could not do that")
		}
	})
}

var writeJSON = httpx.WriteJSON

func (s store) listTeam(w http.ResponseWriter, _ *http.Request, _ Person) error {
	httpx.WriteJSON(w, 200, s.people)
	return nil
}

func (s store) all(ctx context.Context, coll string, filter any, sort bson.D, out any) error {
	cur, err := s.db.Collection(coll).Find(ctx, filter, options.Find().SetSort(sort))
	if err != nil {
		return err
	}
	return cur.All(ctx, out)
}

// field checks one JSON value and returns what to store.
type field func(json.RawMessage) (any, bool)

func value[T any](ok func(T) bool) field {
	return func(raw json.RawMessage) (any, bool) {
		var v T
		if isNull(raw) || json.Unmarshal(raw, &v) != nil || !ok(v) {
			return nil, false
		}
		return v, true
	}
}

func isNull(raw json.RawMessage) bool { return string(bytes.TrimSpace(raw)) == "null" }

var (
	text    = value(func(string) bool { return true })
	integer = value(func(int64) bool { return true })
	paise   = value(func(n int64) bool { return n >= 0 })
	count64 = paise // any other whole number that cannot be negative
	boolean = value(func(bool) bool { return true })

	paymentMode = oneOf("cash", "upi", "card", "bank_transfer", "other")
)

var (
	email = value(func(v string) bool {
		a, err := mail.ParseAddress(v)
		return v == "" || err == nil && a.Address == v
	})
)

func name(raw json.RawMessage) (any, bool) {
	var v string
	err := json.Unmarshal(raw, &v)
	v = strings.TrimSpace(v)
	return v, err == nil && v != ""
}

func oneOf(allowed ...string) field {
	return value(func(v string) bool { return slices.Contains(allowed, v) })
}

// nullable lets null clear the value.
func nullable(f field) field {
	return func(raw json.RawMessage) (any, bool) {
		if isNull(raw) {
			return nil, true
		}
		return f(raw)
	}
}

// ref is the id of another document, or null.
var ref = nullable(func(raw json.RawMessage) (any, bool) {
	var v string
	if json.Unmarshal(raw, &v) != nil {
		return nil, false
	}
	id, err := bson.ObjectIDFromHex(v)
	return id, err == nil
})

var eventList = value(func(v []string) bool {
	return !slices.ContainsFunc(v, func(e string) bool { return e != "wedding" && e != "reception" })
})

// date may be null, which clears it.
func date(raw json.RawMessage) (any, bool) {
	if isNull(raw) {
		return nil, true
	}
	var v string
	if json.Unmarshal(raw, &v) != nil {
		return nil, false
	}
	for _, layout := range []string{time.RFC3339, time.DateOnly} {
		if t, err := time.Parse(layout, v); err == nil {
			return t.UTC(), true
		}
	}
	return nil, false
}

type change struct{ set, unset bson.M }

func newChange() change { return change{bson.M{}, bson.M{}} }

// add checks the known keys of body into c, under prefix. Unknown keys are dropped.
func (c change) add(prefix string, body map[string]json.RawMessage, fields map[string]field) error {
	for k, check := range fields {
		raw, sent := body[k]
		if !sent {
			continue
		}
		v, ok := check(raw)
		switch {
		case !ok:
			return invalid(prefix + k + " is not valid")
		case v == nil:
			c.unset[prefix+k] = 1
		default:
			c.set[prefix+k] = v
		}
	}
	return nil
}

// update is the Mongo update for c, stamped with who and when.
func (c change) update(me Person) bson.M {
	c.set["updatedBy"], c.set["updatedAt"] = me.ID, time.Now().UTC()
	u := bson.M{"$set": c.set}
	if len(c.unset) > 0 {
		u["$unset"] = c.unset
	}
	return u
}

func body(w http.ResponseWriter, r *http.Request) (map[string]json.RawMessage, bool) {
	var m map[string]json.RawMessage
	return m, httpx.Decode(w, r, &m)
}
