package planner

import (
	"testing"

	"go.mongodb.org/mongo-driver/v2/bson"
)

func TestFigures(t *testing.T) {
	cat, me, g := bson.NewObjectID(), bson.NewObjectID(), bson.NewObjectID()
	m := figures(moneyRows{
		cats: []Category{{ID: cat, Name: "Food", BudgetPaise: 100}},
		expenses: []Expense{
			{Item: "hall", Status: "booked", ActualPaise: 500, PaidPaise: 200, PaidBy: &me, CategoryID: &cat, EstimatedPaise: 400},
			{Item: "flowers", Status: "planned", EstimatedPaise: 50},
			{Kind: "incoming", ReceivedPaise: 30},
		},
		guests:   []Guest{{ID: g, Events: []string{"wedding"}, RSVP: map[string]string{"wedding": "yes"}, Adults: 2, NeedsAccommodation: true}, {Events: []string{"wedding"}, RSVP: map[string]string{"reception": "yes"}, Adults: 5}},
		hotels:   []Hotel{{RoomsBooked: 2, Rooms: []Room{{GuestIDs: []bson.ObjectID{g}}}}},
		shopping: []ShoppingItem{{Status: "to_buy", EstimatedPaise: 70}, {Status: "bought", EstimatedPaise: 9}},
		gifts:    []Gift{{Type: "cash", AmountPaise: 11}, {Type: "gold", AmountPaise: 99}},
		splits:   []Split{{Items: []SplitItem{{Label: "a", OwedBy: "Dad", AmountPaise: 40}}}},
	}, []Person{{ID: me, Name: "Me"}})
	if m.PaidPaise != 170 || m.BookedUnpaidPaise != 300 || m.PlannedUnpaidPaise != 50 || m.ForecastPaise != 520 || m.UndatedCount != 2 || m.UndatedPaise != 350 ||
		len(m.Overruns) != 1 || m.Overruns[0].ForecastPaise != 500 || len(m.PaidBy) != 1 || m.PaidBy[0] != (Share{"Me", 200}) || m.SplitOwedPaise != 40 ||
		m.CashGiftsPaise != 11 || m.ShoppingPaise != 70 || m.ConfirmedHeads != 2 || m.EstimatedPaise != 400 || m.ActualPaise != 500 ||
		m.Rooms != 2 || m.GuestsNeedingRoom != 1 || m.GuestsUnassigned != 0 {
		t.Errorf("%+v", m)
	}
}
