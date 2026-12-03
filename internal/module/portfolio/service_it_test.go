package portfolio

import (
	"context"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"ledger-backend/internal/db/dbtest"
	"ledger-backend/internal/module/accounts"
	"ledger-backend/internal/module/funds"
	"ledger-backend/internal/module/stocks"
)

// Target, typed income, SMS income and the overview against Postgres. Needs DATABASE_TEST_URL.
func TestPortfolioStore(t *testing.T) {
	d, ctx := dbtest.New(t), context.Background()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	acc, err := accounts.NewService(ctx, d)
	must(err)
	s := NewService(d, funds.NewService(d), stocks.NewService(d, nil), acc)
	now := time.Now()

	if got, err := s.Target(ctx); err != nil || got != nil {
		t.Fatal(got, err)
	}
	must(s.SetTarget(ctx, &Target{Equity: 60, Debt: 20, Gold: 10, Cash: 10}))
	must(s.SetTarget(ctx, &Target{Equity: 50, Debt: 30, Gold: 10, Cash: 10}))
	if got, err := s.Target(ctx); err != nil || got == nil || got.Debt != 30 {
		t.Fatal(got, err)
	}
	e, err := s.AddEntry(ctx, EntryInput{Date: now.Format("2006-01-02"), Kind: "dividend", Source: "TCS", Amount: 120.50})
	must(err)
	for _, vendor := range []string{"SAVINGS INT PD", "Salary"} {
		_, err = d.Exec(ctx, `INSERT INTO ledger.transactions (user_id, id, raw_id, type, direction, amount_paise, occurred_at, received_at, raw_vendor)
			VALUES ($1, $2, $3, 'income', 'credit', 5000, $4, $4, $5)`, d.UserID, bson.NewObjectID(), bson.NewObjectID(), now, vendor)
		must(err)
	}
	in, err := s.Income(ctx, now)
	must(err)
	if in.Dividend != 120.50 || in.Interest != 50 || len(in.Entries) != 1 || in.Entries[0].Date == "" {
		t.Fatalf("income: %+v", in)
	}
	if _, err := s.Overview(ctx, now); err != nil {
		t.Fatal(err)
	}
	must(s.DeleteEntry(ctx, e.ID))
	must(s.SetTarget(ctx, nil))
}
