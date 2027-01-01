package snapshots

import (
	"context"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"ledger-backend/internal/db/dbtest"
	"ledger-backend/internal/ist"
	"ledger-backend/internal/module/accounts"
	"ledger-backend/internal/module/cards"
	"ledger-backend/internal/module/emis"
	"ledger-backend/internal/module/funds"
	"ledger-backend/internal/module/profile"
	"ledger-backend/internal/module/stocks"
)

// Past days rebuilt from transactions, today from live figures. Needs DATABASE_TEST_URL.
func TestBackfillAndTick(t *testing.T) {
	d, ctx := dbtest.New(t), context.Background()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	acc, err := accounts.NewService(ctx, d)
	must(err)
	_, err = acc.Create(ctx, accounts.Account{Name: "Main", Bank: "HDFC Bank", Last4: "1111", OpeningBalancePaise: 100_000, OpeningAt: time.Date(2026, 10, 1, 0, 0, 0, 0, ist.Loc)})
	must(err)
	var account bson.ObjectID
	must(d.QueryRow(ctx, `SELECT id FROM ledger.accounts WHERE user_id = $1`, d.UserID).Scan(&account))
	add := func(typ, direction string, paise int64, day int) {
		t.Helper()
		_, err := d.Exec(ctx, `INSERT INTO ledger.transactions (user_id, id, raw_id, type, direction, amount_paise, occurred_at, received_at, account_id)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $7, $8)`, d.UserID, bson.NewObjectID(), bson.NewObjectID(), typ, direction, paise, time.Date(2026, 10, day, 1, 0, 0, 0, ist.Loc), account)
		must(err)
	}
	add("expense", "debit", 10_000, 2)
	add("income", "credit", 25_000, 3)
	add("card_bill_payment", "debit", 5_000, 3)
	s := NewService(d, acc, cards.NewService(d), emis.NewService(d), funds.NewService(d), stocks.NewService(d, nil), profile.NewService(d))
	now := time.Date(2026, 10, 6, 12, 0, 0, 0, ist.Loc)
	n, err := s.Backfill(ctx, "2026-10-01", "2026-10-04", false, now)
	must(err)
	again, err := s.Backfill(ctx, "2026-10-01", "2026-10-04", false, now)
	must(err)
	rows, err := s.Range(ctx, "2026-10-01", "2026-10-04")
	must(err)
	if n != 4 || again != 0 || len(rows) != 4 {
		t.Fatalf("backfill %d then %d, %d rows", n, again, len(rows))
	}
	third := rows[2]
	if third.Date != "2026-10-03" || third.Cash != 110_000 || third.NetWorth != 110_000 || third.Income != 25_000 || third.CardPayments != 5_000 ||
		third.Spent != 0 || third.SpentMonth != 10_000 || len(third.Accounts) != 1 || third.Accounts[0].Paise != 110_000 || rows[1].SpendTxns != 1 {
		t.Fatalf("3 Oct: %+v", third)
	}
	must(s.Tick(ctx, now))
	must(s.Finalize(ctx, "2026-10-06"))
	rows, err = s.Range(ctx, "2026-10-01", "2026-10-06")
	must(err)
	if len(rows) != 6 || rows[5].Source != SourceLive || rows[5].Owed == nil || rows[5].SpentMonth != 10_000 {
		t.Fatalf("after tick: %+v", rows)
	}

	// A transaction that arrives late reaches days already written, and a live day keeps its market values.
	_, err = d.Exec(ctx, `UPDATE ledger.daily_snapshots SET source = 'live', other_value_paise = 700 WHERE user_id = $1 AND day = '2026-10-04'`, d.UserID)
	must(err)
	add("expense", "debit", 2_000, 2)
	must(s.Resettle(ctx, now))
	rows, err = s.Range(ctx, "2026-10-01", "2026-10-04")
	must(err)
	if rows[1].Spent != 12_000 || rows[1].Cash != 88_000 || rows[3].SpentMonth != 12_000 || rows[3].Cash != 108_000 ||
		rows[3].Source != SourceLive || rows[3].Other.Value != 700 || rows[3].NetWorth != 108_700 {
		t.Fatalf("after a late transaction: %+v", rows)
	}
}
