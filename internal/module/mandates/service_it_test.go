package mandates

import (
	"context"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"ledger-backend/internal/db"
	"ledger-backend/internal/db/dbtest"
	"ledger-backend/internal/ist"
)

// Dates, payment matching, linking and suggestions against Postgres. Needs DATABASE_TEST_URL.
func TestMandatePayments(t *testing.T) {
	d, ctx := dbtest.New(t), context.Background()
	s := NewService(d)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	now := time.Date(2026, 10, 20, 12, 0, 0, 0, ist.Loc)
	var paidBy bson.ObjectID
	for _, month := range []time.Month{8, 9, 10} {
		paidBy = bson.NewObjectID()
		_, err := d.Exec(ctx, `INSERT INTO ledger.transactions (user_id, id, raw_id, type, direction, amount_paise, occurred_at, received_at, raw_vendor)
			VALUES ($1, $2, $3, 'expense', 'debit', 5000, $4, $4, 'Gym')`, d.UserID, paidBy, bson.NewObjectID(), time.Date(2026, month, 10, 9, 0, 0, 0, ist.Loc))
		must(err)
	}
	found, err := s.Suggestions(ctx, now)
	must(err)
	if len(found) != 1 || found[0].Frequency != "monthly" {
		t.Fatalf("suggestions: %+v", found)
	}
	for _, in := range []Input{{Name: "Gym", AmountPaise: 5000, Frequency: "monthly", NextDue: "2026-10-10"}, {Name: "Tax", AmountPaise: 999, Frequency: "yearly", NextDue: "2026-10-01"}} {
		m, msg := in.Parse()
		if msg != "" {
			t.Fatal(msg)
		}
		must(s.Create(ctx, m))
	}
	plan := func() map[string]View {
		t.Helper()
		p, err := s.Plan(ctx, now)
		must(err)
		out := map[string]View{}
		for _, v := range p.Items {
			out[v.Name] = v
		}
		return out
	}
	p := plan()
	if g := p["Gym"]; g.NextDue != "2026-10-10" || g.Status != "paid" || g.TxnID != paidBy.Hex() || p["Tax"].Status != "unpaid" {
		t.Fatalf("plan: %+v", p)
	}
	tax := p["Tax"].ID
	must(s.MarkPaid(ctx, tax, "2026-10-01", &paidBy))
	if v := plan()["Tax"]; v.Status != "paid" || v.TxnID != paidBy.Hex() {
		t.Fatalf("linked: %+v", v)
	}
	must(s.MarkPaid(ctx, tax, "2026-10-01", nil))
	missing := bson.NewObjectID()
	for _, err := range []error{s.MarkPaid(ctx, tax, "2026-10-01", &missing), s.MarkPaid(ctx, missing, "2026-10-01", nil), s.Delete(ctx, missing)} {
		if err != db.ErrNotFound {
			t.Fatalf("missing row: %v", err)
		}
	}
	m, _ := Input{Name: "Tax", AmountPaise: 1000, Frequency: "yearly", NextDue: "2026-11-01"}.Parse()
	must(s.Update(ctx, tax, m))
	if v := plan()["Tax"]; v.NextDue != "2026-11-01" || v.AmountPaise != 1000 {
		t.Fatalf("updated: %+v", v)
	}
	must(s.Delete(ctx, tax))
}
