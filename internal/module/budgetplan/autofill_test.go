package budgetplan

import (
	"testing"

	"go.mongodb.org/mongo-driver/v2/bson"

	"ledger-backend/internal/module/cards"
	"ledger-backend/internal/module/emis"
)

func TestSuggest(t *testing.T) {
	card, food, gro, trip := bson.NewObjectID(), bson.NewObjectID(), bson.NewObjectID(), bson.NewObjectID()
	row := func(id bson.ObjectID, name, month string, paise int64, onCard bool) spendRow {
		return spendRow{CategoryID: &id, Category: name, Month: month, Paise: paise, OnCard: onCard}
	}
	r := records{
		emis: []emis.View{
			{Emi: emis.Emi{Name: "Bike", Amount: 3000, Total: 12}, Active: true, InstalmentsLeft: 2},
			{Emi: emis.Emi{Name: "Phone", Amount: 2000, CardID: &card}, Active: true},
		},
		cards: []cards.View{{Card: cards.Card{ID: card, Name: "HDFC"}, Statement: &cards.Statement{UnpaidPaise: 900000, DueDate: "2027-01-05"}}},
		fixed: 15000,
		sip:   5000,
		spend: []spendRow{
			row(food, "Food", "2026-09", 300000, false), row(food, "Food", "2026-10", 500000, false), row(food, "Food", "2026-11", 400000, false),
			row(food, "Food", "2026-11", 900000, true), // on a card: already inside the statement
			row(gro, "Groceries", "2026-09", 200000, false), row(gro, "Groceries", "2026-10", 200000, false), row(gro, "Groceries", "2026-11", 200000, false),
			row(trip, "Travel", "2026-10", 700000, false), // one month in three is not a monthly expense
		},
	}
	got := map[string]LineInput{}
	for _, in := range suggest("2027-01", "2026-12", "b", r) {
		got[in.Name] = in
	}
	if len(got) != 6 {
		t.Fatalf("lines = %v", got)
	}
	if l := got["Bike"]; l.AmountType != Ends || *l.EndsMonth != "2027-01" || l.Owner != "b" {
		t.Fatalf("bike = %+v", l)
	}
	if _, ok := got["Phone"]; ok {
		t.Fatal("a card EMI must not repeat the statement")
	}
	if l := got["Food"]; l.AmountPaise != 400000 || *l.LowPaise != 300000 || *l.HighPaise != 500000 || l.Bucket != BucketFlexible {
		t.Fatalf("food = %+v", l)
	}
	if l := got["Groceries"]; l.AmountType != Fixed || l.Bucket != BucketEssential || l.Owner != OwnerShared {
		t.Fatalf("groceries = %+v", l)
	}
	if got["HDFC statement"].AmountPaise != 900000 || got["SIP"].Bucket != BucketInvestment || got["Rent and bills"].AmountPaise != 1500000 {
		t.Fatalf("lines = %v", got)
	}

	// A month later the bike is paid off, no statement is known, so the card EMI and card purchases count.
	later := map[string]LineInput{}
	for _, in := range suggest("2027-02", "2026-12", "a", r) {
		later[in.Name] = in
	}
	if _, ok := later["Bike"]; ok || !later["Phone"].OnCard || later["Food"].AmountPaise != 500000 {
		t.Fatalf("february = %v", later)
	}

	// Running it again adds nothing.
	all := suggest("2027-01", "2026-12", "a", r)
	var have []Line
	for _, in := range all {
		have = append(have, Line{Name: in.Name, CategoryID: in.CategoryID})
	}
	if again := missing(have, all); len(again) != 0 {
		t.Fatalf("again = %v", again)
	}
}
