package budgets

import (
	"context"
	"ledger-backend/internal/db/dbtest"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"ledger-backend/internal/ist"
)

// Needs DATABASE_TEST_URL.
func TestStatuses(t *testing.T) {
	d, ctx := dbtest.New(t), context.Background()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	food, gifts, fun := bson.NewObjectID(), bson.NewObjectID(), bson.NewObjectID()
	for name, id := range map[string]bson.ObjectID{"Food": food, "Gifts": gifts, "Fun": fun} {
		_, err := d.Exec(ctx, `INSERT INTO ledger.categories (user_id, id, name) VALUES ($1, $2, $3)`, d.UserID, id, name)
		must(err)
	}
	now := time.Date(2026, 10, 20, 12, 0, 0, 0, ist.Loc)
	add := func(typ string, paise, owed int64, at time.Time) (id bson.ObjectID) {
		t.Helper()
		id = bson.NewObjectID()
		_, err := d.Exec(ctx, `INSERT INTO ledger.transactions (user_id, id, raw_id, type, direction, amount_paise, owed_paise, occurred_at, received_at, category_id)
			VALUES ($1, $2, $3, $4, 'debit', $5, $6, $7, $7, $8)`, d.UserID, id, bson.NewObjectID(), typ, paise, owed, at, food)
		must(err)
		return id
	}
	at := func(day int) time.Time { return time.Date(2026, 10, day, 10, 0, 0, 0, ist.Loc) }
	add("expense", 40000, 0, at(2))
	add("expense", 50000, 10000, at(3)) // friend owes 100: counts 400
	split := add("expense", 30000, 0, at(4))
	_, err := d.Exec(ctx, `INSERT INTO ledger.transaction_splits (user_id, transaction_id, position, category_id, paise)
		VALUES ($1, $2, 0, $3, 20000), ($1, $2, 1, $4, 10000)`, d.UserID, split, food, gifts) // 200 food + 100 gifts
	must(err)
	add("expense", 99999, 0, time.Date(2026, 9, 30, 10, 0, 0, 0, ist.Loc)) // last month
	add("transfer", 77777, 0, at(5))                                       // not spending
	s := NewService(d)
	for cat, limit := range map[bson.ObjectID]int64{food: 100000, gifts: 8000, fun: 5000} {
		if err := s.Set(ctx, cat, limit); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Set(ctx, fun, 6000); err != nil { // upsert replaces, not duplicates
		t.Fatal(err)
	}
	got, err := s.Statuses(ctx, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 {
		t.Fatalf("want 3 budgets, got %d", len(got))
	}
	by := map[bson.ObjectID]Status{}
	for _, st := range got {
		by[st.CategoryID] = st
	}
	if st := by[food]; st.SpentPaise != 100000 || st.Level != LevelOver { // 400 + (500-100 owed) + 200 split share = exactly the limit
		t.Errorf("food = %+v", st)
	}
	if st := by[gifts]; st.SpentPaise != 10000 || st.Level != LevelOver {
		t.Errorf("gifts = %+v", st)
	}
	if st := by[fun]; st.SpentPaise != 0 || st.Level != LevelOK || st.LimitPaise != 6000 {
		t.Errorf("fun = %+v", st)
	}
	if got[0].Ratio < got[len(got)-1].Ratio {
		t.Error("most used budget should come first")
	}
}
