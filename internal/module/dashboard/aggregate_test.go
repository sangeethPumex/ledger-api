package dashboard

import (
	"context"
	"ledger-backend/internal/db/dbtest"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"ledger-backend/internal/ist"
)

// Needs DATABASE_TEST_URL.
func TestAggregate(t *testing.T) {
	d, ctx := dbtest.New(t), context.Background()
	food := bson.NewObjectID()
	_, err := d.Exec(ctx, `INSERT INTO ledger.categories (user_id, id, name) VALUES ($1, $2, 'Food')`, d.UserID, food)
	if err != nil {
		t.Fatal(err)
	}
	add := func(typ, direction string, paise int64, day int, cat *bson.ObjectID, vendor string) {
		t.Helper()
		_, err := d.Exec(ctx, `INSERT INTO ledger.transactions (user_id, id, raw_id, type, direction, amount_paise, occurred_at, received_at, category_id, raw_vendor)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $7, $8, $9)`, d.UserID, bson.NewObjectID(), bson.NewObjectID(), typ, direction, paise,
			time.Date(2026, 10, day, 10, 0, 0, 0, ist.Loc), cat, vendor)
		if err != nil {
			t.Fatal(err)
		}
	}
	add("income", "credit", 100000, 1, nil, "ACME")
	add("expense", "debit", 2000, 2, &food, "Swiggy")
	add("expense", "debit", 500, 2, nil, "Shop")
	add("emi", "debit", 7000, 3, nil, "Bank")
	add("transfer", "credit", 99999, 3, nil, "")        // never counted
	add("refund", "credit", 5, 3, nil, "")              // never counted
	add("expense", "debit", 9999, 25, nil, "")          // outside the window
	add("card_bill_payment", "debit", 4000, 4, nil, "") // only in cardPayments
	card := bson.NewObjectID()
	if _, err := d.Exec(ctx, `INSERT INTO ledger.credit_cards (user_id, id, name) VALUES ($1, $2, 'Visa')`, d.UserID, card); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(ctx, `UPDATE ledger.transactions SET card_id = $2 WHERE user_id = $1 AND raw_vendor = 'Shop'`, d.UserID, card); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(ctx, `INSERT INTO ledger.card_payments (user_id, id, card_id, amount_paise, paid_at, note, adjusted_paise, created_at)
		VALUES ($1, $2, $3, 1500, $4, '', 0, $4)`, d.UserID, bson.NewObjectID(), card, time.Date(2026, 10, 5, 0, 0, 0, 0, ist.Loc)); err != nil {
		t.Fatal(err)
	}
	s := &Service{db: d}
	from, to := time.Date(2026, 10, 1, 0, 0, 0, 0, ist.Loc), time.Date(2026, 10, 10, 0, 0, 0, 0, ist.Loc)
	flows, days, err := s.aggregate(ctx, from, to)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]int64{}
	for _, f := range flows {
		if f.ID.Dir == "vendor" {
			continue
		}
		if len(f.Txns) != 1 || f.Txns[0].Paise != f.Paise || f.Txns[0].At.IsZero() {
			t.Errorf("%s txns %+v", f.ID.Name, f.Txns)
		}
		got[f.ID.Dir+"/"+f.ID.Name] = f.Paise
	}
	want := map[string]int64{"in/ACME": 100000, "out/Food": 2000, "out/Uncategorised": 500, "out/EMIs": 7000, "card/Charged to card": 500}
	if len(got) != len(want) {
		t.Fatalf("flows %v", got)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s: got %d want %d (all %v)", k, got[k], v, got)
		}
	}
	if len(days) != 2 || days[0].ID != "2026-10-02" || days[0].Sum != 2500 || days[0].Top.Vendor != "Swiggy" || days[0].Top.Cat != "Food" {
		t.Errorf("days %+v", days)
	}
	bills, err := s.cardPayments(ctx, from, to, names{})
	if err != nil || bills == nil || bills.Paise != 5500 || bills.Count != 2 {
		t.Errorf("card payments %+v %v", bills, err)
	}
	recent, err := s.recent(ctx, Range{From: from, To: to}, names{}, 3)
	if err != nil || len(recent) != 3 {
		t.Errorf("recent %+v %v", recent, err)
	}
	tool, err := s.toolTransactions(ctx, "swig", "2026-10-01", "2026-10-09", 5, to)
	if err != nil || tool.(map[string]any)["totalRupees"] != 20.0 {
		t.Errorf("tool %+v %v", tool, err)
	}
	if owed, err := s.owedToYou(ctx); err != nil || owed != 0 {
		t.Error(owed, err)
	}
	msgs, id := []ChatMsg{{Role: "user", Content: "hi"}}, bson.NewObjectID()
	if err := s.saveChat(ctx, id, msgs, to); err != nil {
		t.Fatal(err)
	}
	if err := s.record(ctx, to, Position{NetWorth: 500}); err != nil {
		t.Fatal(err)
	}
	if change, _, ok, err := s.lastMonthChange(ctx, to.AddDate(0, 1, 0), 700); err != nil || !ok || change != 200 {
		t.Error(change, ok, err)
	}
}
