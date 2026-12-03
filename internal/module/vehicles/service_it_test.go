package vehicles

import (
	"context"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"ledger-backend/internal/db"
	"ledger-backend/internal/db/dbtest"
	"ledger-backend/internal/ist"
	"ledger-backend/internal/module/brainjogger"
)

// Needs DATABASE_TEST_URL.
func TestGarageEndToEnd(t *testing.T) {
	d := dbtest.New(t)
	s := NewService(d, nil, brainjogger.NewService(d))
	ctx, now := context.Background(), time.Date(2026, 11, 2, 10, 0, 0, 0, ist.Loc)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	v, msg := VehicleInput{Kind: "car", Name: "City", Plate: "ka 01 ab 1", Fuel: "petrol", TankLitres: 40, PUCExpires: "2026-11-05",
		Insurance: Insurance{Insurer: "Acko", Expires: "2026-12-01", PremiumPaise: 900_000}}.Parse()
	if msg != "" {
		t.Fatal(msg)
	}
	v, err := s.Create(ctx, v)
	must(err)
	v.Name = "City ZX"
	must(s.Update(ctx, v.ID, v))

	// Payments: fuel by payee, CNG by whole word only, and one unrelated.
	ids := map[string]bson.ObjectID{}
	for _, vendor := range []string{"HPCL Pump", "CNG station", "Scngx Cafe"} {
		raw, id := bson.NewObjectID(), bson.NewObjectID()
		ids[vendor] = id
		_, err = d.Exec(ctx, `INSERT INTO ledger.raw_transactions (id, user_id, message) VALUES ($1, $2, 'x')`, raw, d.UserID)
		must(err)
		_, err = d.Exec(ctx, `INSERT INTO ledger.transactions (user_id, id, raw_id, type, direction, amount_paise, raw_vendor, occurred_at, received_at)
			VALUES ($1, $2, $3, 'expense', 'debit', 100000, $4, $5, $5)`, d.UserID, id, raw, vendor, now.Add(-time.Hour))
		must(err)
	}
	if got, err := s.Suggestions(ctx, now); err != nil || len(got) != 2 || got[0].Kind != "fuel" {
		t.Fatalf("suggestions: %v %+v", err, got)
	}
	pump := ids["HPCL Pump"]
	fill := Log{Kind: "fuel", Date: "2026-11-01", OdometerKm: 1000, AmountPaise: 100_000, Litres: 9.5, FullTank: true, TxnID: &pump}
	must(s.AddLog(ctx, v.ID, fill))
	nowhere := bson.NewObjectID()
	if err := s.AddLog(ctx, nowhere, fill); err != db.ErrNotFound {
		t.Fatalf("unknown vehicle: %v", err)
	}
	bad := fill
	bad.TxnID = &nowhere
	if err := s.AddLog(ctx, v.ID, bad); !db.IsMissingRef(err) {
		t.Fatalf("unknown transaction: %v", err)
	}
	if got, err := s.Suggestions(ctx, now); err != nil || len(got) != 1 {
		t.Fatalf("a logged payment is claimed: %v %+v", err, got)
	}
	got, err := s.Get(ctx, v.ID, now)
	must(err)
	if got.Name != "City ZX" || got.Plate != "KA 01 AB 1" || got.Insurance.Expires != "2026-12-01" || got.PUCExpires != "2026-11-05" || got.BoughtOn != "" ||
		len(got.Logs) != 1 || got.Logs[0].Date != "2026-11-01" || got.Logs[0].Litres != 9.5 || got.Stats.TotalPaise != 100_000 {
		t.Fatalf("detail: %+v", got)
	}
	l := got.Logs[0]
	l.Note = "top up"
	must(s.UpdateLog(ctx, v.ID, l.ID, l))

	must(s.Remind(ctx, now))
	must(s.Remind(ctx, now))
	list, err := s.List(ctx, now)
	must(err)
	if len(list) != 1 || len(list[0].Reminded) != 2 || list[0].Docs == nil {
		t.Fatalf("reminded once each: %+v", list)
	}
	must(s.DeleteLog(ctx, v.ID, l.ID))
	if _, err := s.SaveFile(ctx, v.ID, "rc", "a.pdf", "application/pdf", nil); err != ErrNoStore {
		t.Fatal(err)
	}
	must(s.Delete(ctx, v.ID))
	if _, err := s.Get(ctx, v.ID, now); err != db.ErrNotFound {
		t.Fatalf("after delete: %v", err)
	}
}
