package budgetplan

import (
	"context"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"ledger-backend/internal/db/dbtest"
	"ledger-backend/internal/ist"
	"ledger-backend/internal/module/cards"
	"ledger-backend/internal/module/emis"
	"ledger-backend/internal/module/funds"
	"ledger-backend/internal/module/mandates"
	"ledger-backend/internal/module/profile"
)

// Needs DATABASE_TEST_URL. Auto-fill reads every source's real tables, adds lines once, and nothing the second time.
func TestAutofill(t *testing.T) {
	d, ctx := dbtest.New(t), context.Background()
	s := NewService(d, Sources{emis.NewService(d), mandates.NewService(d), cards.NewService(d), funds.NewService(d), profile.NewService(d), nil})
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	_, err := s.SaveHousehold(ctx, mustClean(t, household("A", "B", 100000_00, 0, nil)))
	must(err)
	_, err = s.CreatePlan(ctx, "2027-01")
	must(err)
	must(mandates.NewService(d).Create(ctx, mandates.Mandate{ID: bson.NewObjectID(), Name: "Insurance", AmountPaise: 500000, Frequency: "monthly",
		NextDue: time.Date(2026, 12, 10, 0, 0, 0, 0, ist.Loc), CreatedAt: time.Now()}))
	must(profile.NewService(d).Put(ctx, profile.Profile{FixedMonthly: 15000, SIP: 5000}))

	now := time.Date(2026, 12, 30, 12, 0, 0, 0, ist.Loc)
	got, err := s.Autofill(ctx, "2027-01", now)
	must(err)
	if got.Added != 3 || len(got.Lines) != 3 {
		t.Fatalf("first fill added %d: %+v", got.Added, got.Lines)
	}
	again, err := s.Autofill(ctx, "2027-01", now)
	must(err)
	if again.Added != 0 || len(again.Lines) != 3 {
		t.Fatalf("second fill added %d", again.Added)
	}
}
