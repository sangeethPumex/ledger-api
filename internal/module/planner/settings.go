package planner

import (
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"ledger-backend/internal/httpx"
)

type Event struct {
	Date    *time.Time `bson:"date,omitempty" json:"date,omitempty"`
	Time    string     `bson:"time" json:"time"`
	Venue   string     `bson:"venue" json:"venue"`
	Address string     `bson:"address" json:"address"`
}

type Settings struct {
	CoupleNames string `bson:"coupleNames" json:"coupleNames"`
	Events      struct {
		Wedding   Event `bson:"wedding" json:"wedding"`
		Reception Event `bson:"reception" json:"reception"`
	} `bson:"events" json:"events"`
	TotalBudgetPaise int64 `bson:"totalBudgetPaise" json:"totalBudgetPaise"`
	// What family is still to give towards the unpaid bills; lowered as it arrives.
	FamilyContributionPaise int64 `bson:"familyContributionPaise" json:"familyContributionPaise"`
}

func (s store) getSettings(w http.ResponseWriter, r *http.Request, _ Person) error {
	var out Settings // no document yet reads as empty settings
	err := s.db.Collection("settings").FindOne(r.Context(), bson.M{}).Decode(&out)
	if err != nil && !errors.Is(err, mongo.ErrNoDocuments) {
		return err
	}
	httpx.WriteJSON(w, 200, out)
	return nil
}

func settingsChange(in map[string]json.RawMessage) (change, error) {
	c := newChange()
	if err := c.add("", in, map[string]field{"coupleNames": text, "totalBudgetPaise": paise, "familyContributionPaise": paise}); err != nil {
		return c, err
	}
	raw, sent := in["events"]
	if !sent {
		return c, nil
	}
	var events map[string]map[string]json.RawMessage
	if isNull(raw) || json.Unmarshal(raw, &events) != nil {
		return c, invalid("events is not valid")
	}
	// Dot paths, so changing one field of an event keeps the others.
	for _, ev := range []string{"wedding", "reception"} {
		e, sent := events[ev]
		if sent && e == nil {
			return c, invalid("events." + ev + " is not valid")
		}
		if err := c.add("events."+ev+".", e, map[string]field{"date": date, "time": text, "venue": text, "address": text}); err != nil {
			return c, err
		}
	}
	return c, nil
}

func (s store) patchSettings(w http.ResponseWriter, r *http.Request, me Person) error {
	in, ok := body(w, r)
	if !ok {
		return nil
	}
	c, err := settingsChange(in)
	if err != nil {
		return err
	}
	u := c.update(me)
	u["$setOnInsert"] = bson.M{"currency": "INR", "createdAt": time.Now().UTC(), "createdBy": me.ID}
	var out Settings
	err = s.db.Collection("settings").FindOneAndUpdate(r.Context(), bson.M{}, u,
		options.FindOneAndUpdate().SetUpsert(true).SetReturnDocument(options.After)).Decode(&out)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, 200, out)
	return nil
}
