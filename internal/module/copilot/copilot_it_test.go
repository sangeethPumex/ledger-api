package copilot

import (
	"context"
	"ledger-backend/internal/db"
	"ledger-backend/internal/db/dbtest"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"ledger-backend/internal/ist"
	"ledger-backend/internal/module/accounts"
	"ledger-backend/internal/module/brainjogger"
	"ledger-backend/internal/module/budgets"
	"ledger-backend/internal/module/cards"
	"ledger-backend/internal/module/categories"
	"ledger-backend/internal/module/emis"
	"ledger-backend/internal/module/funds"
	"ledger-backend/internal/module/insights"
	"ledger-backend/internal/module/mandates"
	"ledger-backend/internal/module/profile"
	"ledger-backend/internal/module/snapshots"
	"ledger-backend/internal/module/stocks"
)

// Runs every query end to end. Needs DATABASE_TEST_URL.
func TestServiceEndToEnd(t *testing.T) {
	d := dbtest.New(t)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	acc, err := accounts.NewService(ctx, d)
	must(err)
	cat, err := categories.NewService(ctx, d)
	must(err)
	crd, emi, fnd := cards.NewService(d), emis.NewService(d), funds.NewService(d)
	prof := profile.NewService(d)
	snap := snapshots.NewService(d, acc, crd, emi, fnd, stocks.NewService(d, stocks.NewYahoo("http://127.0.0.1:1")), prof)
	s := NewService(d, acc, crd, prof, emi, fnd, mandates.NewService(d), budgets.NewService(d), cat, insights.NewService(d), snap, brainjogger.NewService(d))
	nudges := func() (n int64) {
		t.Helper()
		must(d.QueryRow(ctx, `SELECT count(*) FROM ledger.nudges WHERE user_id = $1`, d.UserID).Scan(&n))
		return
	}

	// 10 am IST, inside the hours nudges may go out.
	now := time.Date(2026, 11, 2, 10, 0, 0, 0, ist.Loc)
	vendor := bson.NewObjectID()
	_, err = d.Exec(ctx, `INSERT INTO ledger.vendors (user_id, id, name) VALUES ($1, $2, 'Swiggy')`, d.UserID, vendor)
	must(err)
	// Three orders this week, the largest today, with part of it owed back by a friend.
	for i, paise := range []int64{50_000, 60_000, 900_000} {
		raw := bson.NewObjectID()
		_, err = d.Exec(ctx, `INSERT INTO ledger.raw_transactions (id, user_id, message) VALUES ($1, $2, 'x')`, raw, d.UserID)
		must(err)
		_, err = d.Exec(ctx, `INSERT INTO ledger.transactions (user_id, id, raw_id, type, direction, amount_paise, vendor_id, occurred_at, received_at, owed_paise)
			VALUES ($1, $2, $3, 'expense', 'debit', $4, $5, $6, $6, 1000)`, d.UserID, bson.NewObjectID(), raw, paise, vendor, now.Add(time.Duration(i-2)*time.Minute))
		must(err)
	}

	o, err := s.Overview(ctx, now)
	must(err)
	if want := int64(1_010_000 - 3000); o.Safe.SpentPaise != want {
		t.Fatalf("today's spend = %d, want %d (the owed part is not the user's)", o.Safe.SpentPaise, want)
	}
	if o.OwedPaise != 3000 {
		t.Fatalf("owed = %d", o.OwedPaise)
	}

	got, err := s.State(ctx, now)
	must(err)
	if len(got.Vendors) != 1 || got.Vendors[0].Name != "Swiggy" || got.Vendors[0].Count != 3 {
		t.Fatalf("vendors = %+v", got.Vendors)
	}
	if got.TopToday == nil || got.TopToday.Vendor != "Swiggy" {
		t.Fatalf("top = %+v", got.TopToday)
	}

	// The rules store at most the cap (the week brief is on top) and running again repeats nothing.
	must(s.Tick(ctx, now))
	first := nudges()
	if first == 0 || first > maxPerDay+1 {
		t.Fatalf("stored %d nudges", first)
	}
	s.Invalidate()
	must(s.Tick(ctx, now))
	if again := nudges(); again != first {
		t.Fatalf("second run stored more: %d then %d", first, again)
	}

	// Night is silent.
	_, err = d.Exec(ctx, `DELETE FROM ledger.nudges WHERE user_id = $1`, d.UserID)
	must(err)
	must(s.Tick(ctx, time.Date(2026, 11, 2, 23, 0, 0, 0, ist.Loc)))
	if n := nudges(); n != 0 {
		t.Fatalf("stored %d nudges at night", n)
	}

	// Inbox actions: snooze hides, dismiss moves to history, muting a kind stops it.
	must(s.Tick(ctx, now))
	in, err := s.Inbox(ctx, now)
	must(err)
	if len(in.Active) == 0 {
		t.Fatal("no active nudges")
	}
	id, kind, count := in.Active[0].ID, in.Active[0].Kind, len(in.Active)
	must(s.SetNudge(ctx, id, "snooze", now))
	if in, _ = s.Inbox(ctx, now); len(in.Active) != count-1 {
		t.Fatalf("snooze left %d active", len(in.Active))
	}
	if in, _ = s.Inbox(ctx, now.Add(25*time.Hour)); len(in.Active) != count {
		t.Fatalf("snooze should end after a day: %d active", len(in.Active))
	}
	must(s.SetNudge(ctx, id, "dismiss", now))
	must(s.SetMute(ctx, kind, true))
	in, err = s.Inbox(ctx, now)
	must(err)
	if len(in.History) != 1 || len(in.Muted) != 1 || in.Muted[0].Kind != kind {
		t.Fatalf("history %d, muted %+v", len(in.History), in.Muted)
	}
	if err := s.SetNudge(ctx, "nope", "dismiss", now); err != db.ErrNotFound {
		t.Fatalf("unknown id: %v", err)
	}

	// Wants: a parked one gets today's verdict; regret feeds the State.
	must(s.CreateWant(ctx, Want{Name: "Phone", AmountPaise: 100, Status: "parked"}, now))
	ws, err := s.Wants(ctx, now)
	must(err)
	if len(ws) != 1 || ws[0].Check == nil {
		t.Fatalf("wants = %+v", ws)
	}
	no := false
	must(s.SetWant(ctx, ws[0].ID, "bought", &no, now))
	got, err = s.State(ctx, now)
	must(err)
	if bad, all := got.regrets(); bad != 1 || all != 1 || got.Wants[0].BoughtAt == nil {
		t.Fatalf("regrets %d/%d, want %+v", bad, all, got.Wants[0])
	}
	must(s.DeleteWant(ctx, ws[0].ID))

	// The mode is universal: saving it changes the numbers straight away.
	must(s.SetMode(ctx, "ultra_poor"))
	if o, err = s.Overview(ctx, now); err != nil || o.Safe.Mode.Months != 12 {
		t.Fatalf("mode = %+v, %v", o.Safe.Mode, err)
	}

	// The AI's tools answer in rupees.
	res, err := s.Tool(ctx, "purchase_check", 500, "", 0, now)
	must(err)
	if res.(map[string]any)["amountRupees"] != 500.0 {
		t.Fatalf("tool = %v", res)
	}
	if _, err := s.Tool(ctx, "purchase_check", 0, "", 0, now); err == nil {
		t.Fatal("a zero amount should be refused")
	}
	// Nudges older than the keep time are dropped.
	must(s.Tick(ctx, now.Add(nudgeKeep+48*time.Hour).Truncate(24*time.Hour).Add(18*time.Hour)))
	var old int
	must(d.QueryRow(ctx, `SELECT count(*) FROM ledger.nudges WHERE user_id = $1 AND created_at <= $2`, d.UserID, now).Scan(&old))
	if old != 0 {
		t.Fatalf("%d old nudges kept", old)
	}
}
