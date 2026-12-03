package purge

import (
	"context"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"ledger-backend/internal/db/dbtest"
	"ledger-backend/internal/ist"
	"ledger-backend/internal/module/accounts"
)

// Needs DATABASE_TEST_URL.
func TestPurgeKeepsBalances(t *testing.T) {
	d := dbtest.New(t)
	ctx := context.Background()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	acc, err := accounts.NewService(ctx, d)
	must(err)
	now := time.Now()
	a, err := acc.Create(ctx, accounts.Account{Name: "Main", Bank: "HDFC Bank", Last4: "1234", OpeningBalancePaise: 1000, OpeningAt: now.AddDate(0, 0, -100)})
	must(err)
	for ago, paise := range map[int]int64{50: 200, 1: 100} {
		raw, at := bson.NewObjectID(), now.AddDate(0, 0, -ago)
		_, err = d.Exec(ctx, `INSERT INTO ledger.raw_transactions (id, user_id, message, received_at) VALUES ($1, $2, 'x', $3)`, raw, d.UserID, at)
		must(err)
		_, err = d.Exec(ctx, `INSERT INTO ledger.transactions (user_id, id, raw_id, type, direction, amount_paise, account_id, occurred_at, received_at)
			VALUES ($1, $2, $3, 'expense', 'debit', $4, $5, $6, $6)`, d.UserID, bson.NewObjectID(), raw, paise, a.ID, at)
		must(err)
	}
	_, err = d.Exec(ctx, `INSERT INTO ledger.networth_months (user_id, month, recorded_on, net_worth_paise) VALUES ($1, '2020-01-01', '2020-01-31', 5)`, d.UserID)
	must(err)

	s, before := NewService(d), now.In(ist.Loc).AddDate(0, 0, -10).Format("2006-01-02")
	for _, apply := range []bool{false, true} {
		rep, err := s.Run(ctx, before, apply)
		must(err)
		if rep.Transactions != 1 || rep.Raw != 1 || rep.NetWorth != 1 || len(rep.Accounts) != 1 || rep.Accounts[0].Folded != -200 || rep.Accounts[0].NewOpening != 800 {
			t.Fatalf("apply %v: %+v", apply, rep)
		}
		views, err := acc.List(ctx)
		must(err)
		if views[0].BalancePaise != 700 {
			t.Fatalf("apply %v changed the balance: %d", apply, views[0].BalancePaise)
		}
	}
	if rep, err := s.Run(ctx, before, false); err != nil || rep.Transactions != 0 || rep.NetWorth != 0 {
		t.Fatalf("left behind: %v %+v", err, rep)
	}
}
