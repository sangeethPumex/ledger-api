package planner

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"

	"ledger-backend/internal/httpx"
)

type Room struct {
	ID            bson.ObjectID   `bson:"_id" json:"id"`
	Label         string          `bson:"label" json:"label"`
	Type          string          `bson:"type" json:"type"`
	Capacity      int64           `bson:"capacity" json:"capacity"`
	Adults        int64           `bson:"adults" json:"adults"`
	Kids          int64           `bson:"kids" json:"kids"`
	Infants       int64           `bson:"infants" json:"infants"`
	MealPlan      string          `bson:"mealPlan" json:"mealPlan"`
	BookingID     string          `bson:"bookingId" json:"bookingId"`
	BookedBy      string          `bson:"bookedBy" json:"bookedBy"`
	ExpiresOn     *time.Time      `bson:"expiresOn" json:"expiresOn"`
	RatePaise     int64           `bson:"ratePaise" json:"ratePaise"`
	TotalPaise    int64           `bson:"totalPaise" json:"totalPaise"`
	GuestIDs      []bson.ObjectID `bson:"guestIds" json:"guestIds"`
	OccupantNames []string        `bson:"occupantNames" json:"occupantNames"`
}

type Hotel struct {
	ID                bson.ObjectID `bson:"_id" json:"id"`
	Name              string        `bson:"name" json:"name"`
	Address           string        `bson:"address" json:"address"`
	MapURL            string        `bson:"mapUrl" json:"mapUrl"`
	Contact           string        `bson:"contact" json:"contact"`
	CheckIn           *time.Time    `bson:"checkIn" json:"checkIn"`
	CheckOut          *time.Time    `bson:"checkOut" json:"checkOut"`
	RoomsBooked       int64         `bson:"roomsBooked" json:"roomsBooked"`
	CostPerNightPaise int64         `bson:"costPerNightPaise" json:"costPerNightPaise"`
	TotalPaise        int64         `bson:"totalPaise" json:"totalPaise"`
	AdvancePaise      int64         `bson:"advancePaise" json:"advancePaise"`
	ConfirmationNo    string        `bson:"confirmationNo" json:"confirmationNo"`
	Rooms             []Room        `bson:"rooms" json:"rooms"`
}

var hotelFields = map[string]field{
	"name": name, "address": text, "mapUrl": text, "contact": text, "confirmationNo": text,
	"checkIn": date, "checkOut": date, "roomsBooked": count64,
	"costPerNightPaise": paise, "totalPaise": paise, "advancePaise": paise,
}

var roomFields = map[string]field{
	"label": text, "type": text, "mealPlan": text, "bookingId": text, "bookedBy": text, "expiresOn": date,
	"capacity": value(func(n int64) bool { return n >= 1 }),
	"adults":   count64, "kids": count64, "infants": count64, "ratePaise": paise, "totalPaise": paise,
	"occupantNames": value(func(v []string) bool {
		return !slices.ContainsFunc(v, func(n string) bool { return strings.TrimSpace(n) == "" })
	}),
}

type hotelBook struct{ resource[Hotel] }

func (s store) hotels() hotelBook {
	return hotelBook{resource[Hotel]{
		store: s, coll: "hotels", noun: "hotel", required: "name", fields: hotelFields,
		sort: bson.D{{Key: "checkIn", Value: 1}, {Key: "name", Value: 1}},
		defaults: bson.M{"address": "", "mapUrl": "", "contact": "", "confirmationNo": "", "roomsBooked": 0,
			"costPerNightPaise": 0, "totalPaise": 0, "advancePaise": 0, "rooms": bson.A{}},
		finish: func(_ context.Context, rows []Hotel) error {
			for i := range rows {
				if rows[i].Rooms == nil {
					rows[i].Rooms = []Room{}
				}
				for j := range rows[i].Rooms {
					r := &rows[i].Rooms[j]
					if r.GuestIDs == nil {
						r.GuestIDs = []bson.ObjectID{}
					}
					if r.OccupantNames == nil {
						r.OccupantNames = []string{}
					}
				}
			}
			return nil
		},
		saved: s.syncHotelExpense,
	}}
}

// syncHotelExpense keeps one expense per hotel in step with its total and advance, so hotel money shows up in the budget.
// Payments recorded on that expense beyond the advance are kept. Deleting a hotel leaves the expense: the money was spent.
func (s store) syncHotelExpense(ctx context.Context, h Hotel) error {
	expenses := s.expenses()
	old := bson.M{}
	err := expenses.c().FindOne(ctx, bson.M{"hotelId": h.ID}).Decode(&old)
	exists := err == nil
	if err != nil && !errors.Is(err, mongo.ErrNoDocuments) {
		return err
	}
	if !exists {
		if h.TotalPaise == 0 && h.AdvancePaise == 0 {
			return nil
		}
		old = bson.M{"status": "booked"}
	}
	c := newChange()
	c.set["item"], c.set["event"] = "Hotel: "+h.Name, "both"
	c.set["actualPaise"], c.set["advancePaise"] = h.TotalPaise, h.AdvancePaise
	if err := derive(c, old); err != nil {
		return err
	}
	if h.CheckIn != nil && old["dueDate"] == nil {
		c.set["dueDate"] = *h.CheckIn
	}
	if exists {
		_, err := expenses.c().UpdateByID(ctx, old["_id"], c.update(s.me))
		return err
	}
	var cat Category
	switch err := s.db.Collection("categories").FindOne(ctx, bson.M{"name": "Accommodation"}).Decode(&cat); {
	case err == nil:
		c.set["categoryId"] = cat.ID
	case !errors.Is(err, mongo.ErrNoDocuments):
		return err
	}
	c.set["hotelId"], c.set["date"] = h.ID, time.Now().UTC()
	_, err = expenses.c().InsertOne(ctx, expenses.insert(s.me, c.set))
	return err
}

// roomIDs parses the hotel and room path values.
func roomIDs(w http.ResponseWriter, r *http.Request) (hotel, room bson.ObjectID, ok bool, err error) {
	if hotel, ok = httpx.PathID(w, r); !ok {
		return hotel, room, false, nil
	}
	if room, err = bson.ObjectIDFromHex(r.PathValue("roomId")); err != nil {
		return hotel, room, false, invalid("invalid id")
	}
	return hotel, room, true, nil
}

// changeRooms applies update to the matching hotel, keeps roomsBooked at least the rooms listed, and replies with the hotel.
func (h hotelBook) changeRooms(w http.ResponseWriter, r *http.Request, status int, id bson.ObjectID, filter, update bson.M, missing string) error {
	res, err := h.c().UpdateOne(r.Context(), filter, update)
	if err != nil {
		return err
	}
	if res.MatchedCount == 0 {
		return problem{404, missing + " not found"}
	}
	atLeast := mongo.Pipeline{{{Key: "$set", Value: bson.M{"roomsBooked": bson.M{"$max": bson.A{
		"$roomsBooked", bson.M{"$size": bson.M{"$ifNull": bson.A{"$rooms", bson.A{}}}}}}}}}}
	if _, err := h.c().UpdateByID(r.Context(), id, atLeast); err != nil {
		return err
	}
	return h.reply(w, r, status, h.c().FindOne(r.Context(), bson.M{"_id": id}))
}

func (h hotelBook) addRoom(w http.ResponseWriter, r *http.Request, me Person) error {
	id, ok := httpx.PathID(w, r)
	if !ok {
		return nil
	}
	in, ok := body(w, r)
	if !ok {
		return nil
	}
	c := newChange()
	if err := c.add("", in, roomFields); err != nil {
		return err
	}
	room := bson.M{"_id": bson.NewObjectID(), "label": "", "type": "", "capacity": 2, "adults": 0, "kids": 0, "infants": 0,
		"mealPlan": "", "bookingId": "", "bookedBy": "", "ratePaise": 0, "totalPaise": 0, "guestIds": bson.A{}, "occupantNames": bson.A{}}
	for k, v := range c.set {
		room[k] = v
	}
	u := newChange().update(me)
	u["$push"] = bson.M{"rooms": room}
	return h.changeRooms(w, r, 201, id, bson.M{"_id": id}, u, "hotel")
}

func (h hotelBook) updateRoom(w http.ResponseWriter, r *http.Request, me Person) error {
	id, rid, ok, err := roomIDs(w, r)
	if !ok {
		return err
	}
	in, ok := body(w, r)
	if !ok {
		return nil
	}
	room, c := newChange(), newChange()
	if err := room.add("", in, roomFields); err != nil {
		return err
	}
	for k, v := range room.set {
		c.set["rooms.$."+k] = v
	}
	for k := range room.unset {
		c.unset["rooms.$."+k] = 1
	}
	return h.changeRooms(w, r, 200, id, bson.M{"_id": id, "rooms._id": rid}, c.update(me), "room")
}

func (h hotelBook) removeRoom(w http.ResponseWriter, r *http.Request, me Person) error {
	id, rid, ok, err := roomIDs(w, r)
	if !ok {
		return err
	}
	u := newChange().update(me)
	u["$pull"] = bson.M{"rooms": bson.M{"_id": rid}}
	return h.changeRooms(w, r, 200, id, bson.M{"_id": id, "rooms._id": rid}, u, "room")
}

// assign replaces the guests in a room. A guest sleeps in one room, so they are moved out of any other.
func (h hotelBook) assign(w http.ResponseWriter, r *http.Request, me Person) error {
	id, rid, ok, err := roomIDs(w, r)
	if !ok {
		return err
	}
	in, ok := body(w, r)
	if !ok {
		return nil
	}
	var hex []string
	if raw := in["guestIds"]; raw == nil || isNull(raw) || json.Unmarshal(raw, &hex) != nil {
		return invalid("guestIds is not valid")
	}
	guests := []bson.ObjectID{}
	for _, v := range hex {
		g, err := bson.ObjectIDFromHex(v)
		if err != nil {
			return invalid("guestIds is not valid")
		}
		if !slices.Contains(guests, g) {
			guests = append(guests, g)
		}
	}
	ctx := r.Context()
	here := bson.M{"_id": id, "rooms._id": rid}
	if n, err := h.c().CountDocuments(ctx, here); err != nil {
		return err
	} else if n == 0 {
		return problem{404, "room not found"}
	}
	if len(guests) > 0 {
		if _, err := h.c().UpdateMany(ctx, bson.M{"rooms.guestIds": bson.M{"$in": guests}},
			bson.M{"$pull": bson.M{"rooms.$[].guestIds": bson.M{"$in": guests}}}); err != nil {
			return err
		}
	}
	c := newChange()
	c.set["rooms.$.guestIds"] = guests
	return h.changeRooms(w, r, 200, id, here, c.update(me), "room")
}
