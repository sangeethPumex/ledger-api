package insights

import (
	"context"
	"ledger-backend/internal/db/dbtest"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"ledger-backend/internal/ist"
)

// Needs DATABASE_TEST_URL.
func TestOverview(t *testing.T) {
	d, ctx := dbtest.New(t), context.Background()
	netflix := bson.NewObjectID()
	if _, err := d.Exec(ctx, `INSERT INTO ledger.vendors (user_id, id, name) VALUES ($1, $2, 'Netflix')`, d.UserID, netflix); err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 10, 29, 12, 0, 0, 0, ist.Loc)
	add := func(typ string, paise int64, daysAgo int, vendor *bson.ObjectID, raw, upi string, review bool) {
		t.Helper()
		_, err := d.Exec(ctx, `INSERT INTO ledger.transactions (user_id, id, raw_id, type, direction, amount_paise, occurred_at, received_at, vendor_id, raw_vendor, upi_id, needs_review)
			VALUES ($1, $2, $3, $4, 'debit', $5, $6, $6, $7, $8, $9, $10)`, d.UserID, bson.NewObjectID(), bson.NewObjectID(), typ, paise, at.AddDate(0, 0, -daysAgo), vendor, raw, upi, review)
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, days := range []int{92, 61, 31, 1} { // monthly, saved vendor
		add("expense", 64900, days, &netflix, "NETFLIX.COM", "", false)
	}
	for _, days := range []int{50, 36, 22, 8} { // small payee, then one big
		add("expense", 20000, days, nil, "Cafe", "", false)
	}
	add("expense", 840000, 2, nil, "Cafe", "", false)
	add("expense", 900000, 3, nil, "", "x@upi", true)
	add("transfer", 5000000, 3, nil, "Self", "", false) // not spending
	add("expense", 7000, 130, nil, "Old", "", false)    // 3 to 6 months back, for the inflation comparison

	o, err := NewService(d).Overview(ctx, at)
	if err != nil {
		t.Fatal(err)
	}
	if o.Pace.MonthPaise == 0 || o.Pace.PrevMonthPaise == 0 || len(o.Movers) != 1 || o.Movers[0].Name != "Uncategorised" {
		t.Errorf("pace %+v movers %+v", o.Pace, o.Movers)
	}
	if len(o.Inflation.Movers) != 1 || o.Inflation.Movers[0].PrevPaise != 7000 {
		t.Errorf("inflation %+v", o.Inflation.Movers)
	}
	if len(o.Recurring) != 1 || o.Recurring[0].Name != "Netflix" || o.Recurring[0].Count != 4 || o.MonthlyPaise != 64900 {
		t.Errorf("recurring = %+v, monthly %d", o.Recurring, o.MonthlyPaise)
	}
	kinds := map[string]string{}
	for _, a := range o.Anomalies {
		kinds[a.Vendor] = a.Kind
	}
	if len(o.Anomalies) != 2 || kinds["Cafe"] != "spike" || kinds["x@upi"] != "new_vendor" {
		t.Errorf("anomalies = %+v", o.Anomalies)
	}
	var count int
	for _, b := range o.Patterns.Weekdays {
		count += b.Count
	}
	if count != 10 { // the transfer is not spending, and the 130-day-old spend is outside the window
		t.Errorf("patterns counted %d spends, want 10", count)
	}
}
