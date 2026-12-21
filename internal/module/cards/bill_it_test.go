package cards

import (
	"context"
	"testing"

	"ledger-backend/internal/db/dbtest"
)

// An uploaded statement anchors the outstanding, and a payment recorded after it brings that down. Needs DATABASE_TEST_URL.
func TestBillAnchorsOutstanding(t *testing.T) {
	s := NewService(dbtest.New(t))
	ctx, now := context.Background(), at(2026, 12, 28)
	c, err := s.Create(ctx, Card{Name: "One", Kind: KindCredit})
	if err != nil {
		t.Fatal(err)
	}
	b := Bill{CardID: c.ID, From: Day(2026, 11, 20), To: Day(2026, 12, 19), Date: Day(2026, 12, 20), Due: Day(2027, 1, 6), TotalDue: 375633, MinDue: 18782, Opening: 628054, Spends: 628937, Credits: 881358}
	if err := s.SaveBill(ctx, b, 6000000, "3527"); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveBill(ctx, b, 6000000, "3527"); err != nil { // the same statement twice replaces itself
		t.Fatal(err)
	}
	if h, err := s.BillHistory(ctx); err != nil || len(h) != 1 || h[0].Date != "2026-12-20" || h[0].TotalDue != 375633 || h[0].Spends != 628937 {
		t.Errorf("history: %+v %v", h, err)
	}
	view := func() View {
		t.Helper()
		vs, err := s.Views(ctx, now)
		if err != nil || len(vs) != 1 {
			t.Fatalf("views: %v %d", err, len(vs))
		}
		return vs[0]
	}
	v := view()
	if v.BillingDay != 20 || v.DueDay != 6 || v.LimitPaise != 6000000 || v.Last4 != "3527" {
		t.Errorf("the card did not learn from the statement: %+v", v.Card)
	}
	if v.UsedSource != "statement" || v.UsedPaise != 375633 || v.Statement == nil || !v.Statement.Imported || v.Statement.UnpaidPaise != 375633 || *v.AvailablePaise != 6000000-375633 {
		t.Errorf("before payment: used %d (%s) %+v", v.UsedPaise, v.UsedSource, v.Statement)
	}
	if _, err := s.RecordPayment(ctx, c.ID, PaymentInput{AmountPaise: 100000, PaidAt: at(2026, 12, 25)}); err != nil {
		t.Fatal(err)
	}
	if v = view(); v.UsedPaise != 275633 || v.Statement.PaidPaise != 100000 || v.Statement.Status != "partial" {
		t.Errorf("after payment: used %d, %+v", v.UsedPaise, v.Statement)
	}
	if _, err := s.RecordPayment(ctx, c.ID, PaymentInput{AmountPaise: 5000, PaidAt: at(2026, 12, 10)}); err != nil { // before the statement: already in its total
		t.Fatal(err)
	}
	if v = view(); v.UsedPaise != 275633 {
		t.Errorf("a payment dated before the statement must not count again: %d", v.UsedPaise)
	}
}
