package cardimport

import (
	"context"
	"testing"
	"time"

	"ledger-backend/internal/db/dbtest"
	"ledger-backend/internal/module/cards"
	"ledger-backend/internal/module/vendors"
)

// An upload end to end: preview changes nothing, apply stores the bill and the rows, a second upload adds nothing. Needs DATABASE_TEST_URL.
func TestImportEndToEnd(t *testing.T) {
	d := dbtest.New(t)
	cs := cards.NewService(d)
	svc := NewService(d, cs, vendors.NewService(d))
	ctx := context.Background()
	c, err := cs.Create(ctx, cards.Card{Name: "One", Kind: cards.KindCredit})
	if err != nil {
		t.Fatal(err)
	}
	other, err := cs.Create(ctx, cards.Card{Name: "Other", Kind: cards.KindCredit, Last4: "9999"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Import(ctx, other.ID, []byte(sample), "", true); err == nil {
		t.Fatal("a statement for another card's last 4 must be refused")
	}

	rep, err := svc.Import(ctx, c.ID, []byte(sample), "", false)
	if err != nil || rep.Applied || len(rep.Add) != 6 || rep.Statement.TotalDue != 375633 {
		t.Fatalf("preview: %+v %v", rep, err)
	}
	if vs, _ := cs.Views(ctx, time.Now()); vs[0].Statement != nil && vs[0].Statement.Imported {
		t.Fatal("a preview must not store the statement")
	}

	rep, err = svc.Import(ctx, c.ID, []byte(sample), "", true)
	if err != nil || !rep.Applied || len(rep.Add) != 6 {
		t.Fatalf("apply: %+v %v", rep, err)
	}
	act, err := cs.Activity(ctx, c.ID, 20)
	if err != nil || len(act) != 6 {
		t.Fatalf("activity: %d %v", len(act), err)
	}
	kinds := map[string]int{}
	for _, a := range act {
		kinds[a.Kind]++
		if !a.Imported {
			t.Errorf("row not marked as read from a statement: %+v", a)
		}
	}
	if kinds["purchase"] != 3 || kinds["refund"] != 1 || kinds["payment"] != 2 {
		t.Errorf("kinds: %v", kinds)
	}

	rep, err = svc.Import(ctx, c.ID, []byte(sample), "", true)
	if err != nil || len(rep.Add) != 0 || rep.AlreadyThere != 6 {
		t.Fatalf("second upload: %+v %v", rep, err)
	}
	vs, err := cs.Views(ctx, time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	if v := vs[0]; v.UsedPaise != 375633 || v.Statement == nil || v.Statement.UnpaidPaise != 375633 || v.Statement.Breakdown.SpendsPaise != 628937 {
		t.Errorf("view after import: used %d %+v", v.UsedPaise, v.Statement)
	}

	// A second bank onto a second card: the same flow, with the cutoff after the period's last day.
	h, err := cs.Create(ctx, cards.Card{Name: "HDFC", Kind: cards.KindCredit})
	if err != nil {
		t.Fatal(err)
	}
	if rep, err = svc.Import(ctx, h.ID, []byte(hdfcSample), "", true); err != nil || len(rep.Add) != 7 || rep.Statement.TotalDue != 508400 {
		t.Fatalf("hdfc: %+v %v", rep, err)
	}
	if vs, err = cs.Views(ctx, time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	for _, v := range vs {
		if v.Name == "HDFC" && (v.UsedPaise != 508400 || v.BillingDay != 16 || v.DueDay != 5 || v.LimitPaise != 13800000 || v.Statement.MinDuePaise != 281000) {
			t.Errorf("hdfc view: used %d %+v", v.UsedPaise, v.Statement)
		}
	}
}
