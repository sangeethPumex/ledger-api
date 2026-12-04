package planner

import (
	"context"
	"net/http"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"ledger-backend/internal/httpx"
)

type Task struct {
	ID         bson.ObjectID  `bson:"_id" json:"id"`
	Title      string         `bson:"title" json:"title"`
	Notes      string         `bson:"notes" json:"notes"`
	Events     []string       `bson:"events" json:"events"`
	Timeframe  string         `bson:"timeframe" json:"timeframe"`
	DueDate    *time.Time     `bson:"dueDate" json:"dueDate"`
	AssigneeID *bson.ObjectID `bson:"assigneeId" json:"assigneeId"`
	Priority   string         `bson:"priority" json:"priority"`
	Done       bool           `bson:"done" json:"done"`
	DoneAt     *time.Time     `bson:"doneAt" json:"doneAt"`
	Order      int64          `bson:"order" json:"order"`
}

// defaultChecklist seeds an empty task list; its timeframes are the only ones a task can have.
var defaultChecklist = []struct {
	timeframe string
	titles    []string
}{
	{"12+ months", []string{"Fix the overall wedding budget", "Draft the first guest list", "Finalise wedding and reception dates", "Shortlist and book venues", "Consult family priest for muhurtham"}},
	{"6–12 months", []string{"Book caterer", "Book photographer and videographer", "Book decorator", "Start shopping for wedding attire", "Book makeup artist", "Book accommodation for out-of-town guests", "Design and order invitations"}},
	{"3–6 months", []string{"Book music / DJ / entertainment", "Order jewellery", "Book mehendi artist", "Plan transport for family and guests", "Finalise menu with caterer", "Send save-the-dates"}},
	{"1–3 months", []string{"Send out invitations", "Attire fittings and alterations", "Shop return gifts", "Confirm all vendors in writing", "Track RSVPs", "Plan seating and room assignments"}},
	{"last month", []string{"Final headcount to caterer", "Pay vendor balances as per schedule", "Pack for wedding and honeymoon", "Finalise rituals checklist with priest", "Share day-of timeline with family and vendors"}},
	{"last week", []string{"Confirm arrival times with all vendors", "Collect attire and jewellery", "Prepare envelopes / cash for vendors", "Assign a point person for each task on the day"}},
	{"day of", []string{"Hand over rings, jewellery and documents", "Keep emergency kit handy", "Settle final vendor payments"}},
	{"after", []string{"Send thank-you notes for gifts", "Collect photos and videos from vendors", "Return rented items", "Settle remaining payments and update expenses"}},
}

func timeframes() []string {
	out := make([]string, len(defaultChecklist))
	for i, g := range defaultChecklist {
		out[i] = g.timeframe
	}
	return out
}

var taskFields = map[string]field{
	"title": name, "notes": text, "events": eventList, "timeframe": oneOf(timeframes()...),
	"dueDate": date, "assigneeId": ref, "priority": oneOf("low", "medium", "high"),
	"done": boolean, "order": integer,
}

type tasks struct{ resource[Task] }

func (s store) tasks() tasks {
	return tasks{resource[Task]{
		store: s, coll: "tasks", noun: "task", required: "title", fields: taskFields,
		sort:     bson.D{{Key: "order", Value: 1}, {Key: "createdAt", Value: 1}},
		defaults: bson.M{"notes": "", "events": []string{}, "timeframe": "3–6 months", "priority": "medium", "done": false, "order": 0},
		prepare: func(c change, _ bson.M) error {
			switch c.set["done"] {
			case true:
				c.set["doneAt"] = time.Now().UTC()
			case false:
				c.unset["doneAt"] = 1
			}
			return nil
		},
		finish: func(_ context.Context, rows []Task) error {
			for i := range rows {
				if rows[i].Events == nil {
					rows[i].Events = []string{}
				}
			}
			return nil
		},
	}}
}

func (t tasks) toggle(w http.ResponseWriter, r *http.Request, me Person) error {
	id, ok := httpx.PathID(w, r)
	if !ok {
		return nil
	}
	now := time.Now().UTC()
	// A pipeline update flips in one step; "$done" is the value before it.
	flip := mongo.Pipeline{{{Key: "$set", Value: bson.M{
		"done":      bson.M{"$not": bson.A{"$done"}},
		"doneAt":    bson.M{"$cond": bson.A{"$done", "$$REMOVE", now}},
		"updatedBy": me.ID, "updatedAt": now,
	}}}}
	return t.reply(w, r, 200, t.c().FindOneAndUpdate(r.Context(), bson.M{"_id": id}, flip,
		options.FindOneAndUpdate().SetReturnDocument(options.After)))
}

func (t tasks) seed(w http.ResponseWriter, r *http.Request, me Person) error {
	n, err := t.c().CountDocuments(r.Context(), bson.M{})
	if err != nil {
		return err
	}
	if n > 0 {
		return problem{409, "Checklist already has tasks; defaults are only added to an empty list"}
	}
	var docs []any
	for g, group := range defaultChecklist {
		for i, title := range group.titles {
			docs = append(docs, t.insert(me, bson.M{"title": title, "timeframe": group.timeframe, "order": g*100 + i}))
		}
	}
	if _, err := t.c().InsertMany(r.Context(), docs); err != nil {
		return err
	}
	out := []Task{}
	if err := t.all(r.Context(), t.coll, bson.M{}, t.sort, &out); err != nil {
		return err
	}
	httpx.WriteJSON(w, 201, out)
	return nil
}
