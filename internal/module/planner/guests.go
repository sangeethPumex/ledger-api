package planner

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"go.mongodb.org/mongo-driver/v2/bson"
)

type Guest struct {
	ID                 bson.ObjectID     `bson:"_id" json:"id"`
	Name               string            `bson:"name" json:"name"`
	Side               string            `bson:"side" json:"side"`
	Group              string            `bson:"group" json:"group"`
	Phone              string            `bson:"phone" json:"phone"`
	Email              string            `bson:"email" json:"email"`
	Events             []string          `bson:"events" json:"events"`
	RSVP               map[string]string `bson:"rsvp" json:"rsvp"`
	Adults             int64             `bson:"adults" json:"adults"`
	Kids               int64             `bson:"kids" json:"kids"`
	Food               string            `bson:"food" json:"food"`
	NeedsAccommodation bool              `bson:"needsAccommodation" json:"needsAccommodation"`
	InvitationSent     bool              `bson:"invitationSent" json:"invitationSent"`
	Notes              string            `bson:"notes" json:"notes"`
}

var (
	sides = []string{"bride", "groom", "both"}
	rsvps = []string{"pending", "yes", "no", "maybe"}
	foods = []string{"veg", "non_veg", "jain", "vegan"}
)

var guestFields = map[string]field{
	"name": name, "side": oneOf(sides...), "group": text, "phone": text, "email": email, "events": eventList,
	// Both answers are required: the object is stored whole, so a partial one would erase the other.
	"rsvp": value(func(v map[string]string) bool {
		return len(v) == 2 && slices.Contains(rsvps, v["wedding"]) && slices.Contains(rsvps, v["reception"])
	}),
	"adults": count64, "kids": count64, "food": oneOf(foods...),
	"needsAccommodation": boolean, "invitationSent": boolean, "notes": text,
}

type guestBook struct{ resource[Guest] }

func (s store) guests() guestBook {
	return guestBook{resource[Guest]{
		store: s, coll: "guests", noun: "guest", required: "name", fields: guestFields,
		sort: bson.D{{Key: "name", Value: 1}},
		defaults: bson.M{"side": "both", "group": "", "phone": "", "email": "", "events": []string{},
			"rsvp": bson.M{"wedding": "pending", "reception": "pending"}, "adults": 1, "kids": 0, "food": "veg",
			"needsAccommodation": false, "invitationSent": false, "notes": ""},
		finish: func(_ context.Context, rows []Guest) error {
			for i := range rows {
				if rows[i].Events == nil {
					rows[i].Events = []string{}
				}
				if rows[i].RSVP == nil {
					rows[i].RSVP = map[string]string{"wedding": "pending", "reception": "pending"}
				}
			}
			return nil
		},
		// Rooms and gifts must never point at a missing guest.
		beforeDelete: func(ctx context.Context, id bson.ObjectID) error {
			if _, err := s.db.Collection("hotels").UpdateMany(ctx, bson.M{"rooms.guestIds": id},
				bson.M{"$pull": bson.M{"rooms.$[].guestIds": id}}); err != nil {
				return err
			}
			_, err := s.db.Collection("gifts").UpdateMany(ctx, bson.M{"guestId": id}, bson.M{"$unset": bson.M{"guestId": 1}})
			return err
		},
	}}
}

var guestColumns = []string{"name", "side", "group", "phone", "email", "events", "rsvp_wedding", "rsvp_reception",
	"adults", "kids", "food", "needs_accommodation", "invitation_sent", "notes"}

type lineError struct {
	Line    int    `json:"line"`
	Message string `json:"message"`
}

// snake normalises a header or an enum value: "Non-Veg" is "non_veg".
func snake(v string) string {
	return strings.Join(strings.Fields(strings.ReplaceAll(strings.ToLower(v), "-", " ")), "_")
}

// parseGuests reads guest CSV into new-guest values. Only the name column is required.
func parseGuests(text string) ([]bson.M, []lineError) {
	r := csv.NewReader(strings.NewReader(strings.TrimPrefix(text, "\ufeff")))
	r.FieldsPerRecord = -1
	header, err := r.Read()
	if err != nil {
		return nil, []lineError{{1, "File is empty or not CSV"}}
	}
	at := map[string]int{}
	for i, h := range header {
		at[snake(h)] = i
	}
	if _, ok := at["name"]; !ok {
		return nil, []lineError{{1, `Missing required "name" column`}}
	}
	var rows []bson.M
	errs := []lineError{}
	for {
		rec, err := r.Read()
		if errors.Is(err, io.EOF) {
			return rows, errs
		}
		if err != nil {
			// A stray quote can swallow the rows after it, so import nothing rather than part of the file.
			return nil, []lineError{{1, "Not valid CSV: " + err.Error()}}
		}
		if strings.TrimSpace(strings.Join(rec, "")) == "" {
			continue
		}
		line, _ := r.FieldPos(0)
		cell := func(col string) string {
			if i, ok := at[col]; ok && i < len(rec) {
				return strings.TrimSpace(rec[i])
			}
			return ""
		}
		if cell("name") == "" {
			errs = append(errs, lineError{line, "Name is empty"})
			continue
		}
		pick := func(col string, allowed []string, fallback string) string {
			if v := snake(cell(col)); slices.Contains(allowed, v) {
				return v
			}
			return fallback
		}
		number := func(col string, fallback int) int {
			if n, err := strconv.Atoi(cell(col)); err == nil && n >= 0 {
				return n
			}
			return fallback
		}
		yes := func(col string) bool {
			return slices.Contains([]string{"true", "yes", "y", "1"}, strings.ToLower(cell(col)))
		}
		events := []string{}
		for _, e := range []string{"wedding", "reception"} {
			if v := strings.ToLower(cell("events")); v == "" || v == "both" || strings.Contains(v, e) {
				events = append(events, e)
			}
		}
		rows = append(rows, bson.M{
			"name": cell("name"), "side": pick("side", sides, "both"), "group": cell("group"), "phone": cell("phone"),
			"email": cell("email"), "events": events,
			"rsvp":   bson.M{"wedding": pick("rsvp_wedding", rsvps, "pending"), "reception": pick("rsvp_reception", rsvps, "pending")},
			"adults": number("adults", 1), "kids": number("kids", 0), "food": pick("food", foods, "veg"),
			"needsAccommodation": yes("needs_accommodation"), "invitationSent": yes("invitation_sent"), "notes": cell("notes"),
		})
	}
}

func writeGuests(w io.Writer, guests []Guest) error {
	out := csv.NewWriter(w)
	out.UseCRLF = true
	yes := map[bool]string{true: "yes", false: "no"}
	_ = out.Write(guestColumns)
	for _, g := range guests {
		_ = out.Write([]string{g.Name, g.Side, g.Group, g.Phone, g.Email, strings.Join(g.Events, ";"), g.RSVP["wedding"], g.RSVP["reception"],
			strconv.FormatInt(g.Adults, 10), strconv.FormatInt(g.Kids, 10), g.Food, yes[g.NeedsAccommodation], yes[g.InvitationSent], g.Notes})
	}
	out.Flush()
	return out.Error()
}

func (g guestBook) importCSV(w http.ResponseWriter, r *http.Request, me Person) error {
	var in struct {
		CSV string `json:"csv"`
	}
	// A guest list outgrows the usual body limit.
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&in); err != nil {
		return invalid("invalid JSON body, or the file is over 1 MB")
	}
	rows, errs := parseGuests(in.CSV)
	if len(rows) == 0 {
		msg := "No valid guests found in CSV"
		if len(errs) > 0 {
			msg += fmt.Sprintf(": line %d: %s", errs[0].Line, errs[0].Message)
		}
		return invalid(msg)
	}
	docs := make([]any, len(rows))
	for i, row := range rows {
		docs[i] = g.insert(me, row)
	}
	if _, err := g.c().InsertMany(r.Context(), docs); err != nil {
		return err
	}
	writeJSON(w, 201, map[string]any{"imported": len(docs), "skipped": len(errs), "errors": errs})
	return nil
}

func (g guestBook) exportCSV(w http.ResponseWriter, r *http.Request, _ Person) error {
	rows := []Guest{}
	if err := g.all(r.Context(), g.coll, bson.M{}, g.sort, &rows); err != nil {
		return err
	}
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="guests.csv"`)
	return writeGuests(w, rows)
}
