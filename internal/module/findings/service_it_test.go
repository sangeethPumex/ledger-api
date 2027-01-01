package findings

import (
	"context"
	"strings"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"ledger-backend/internal/db"
	"ledger-backend/internal/db/dbtest"
	"ledger-backend/internal/module/accounts"
	"ledger-backend/internal/module/brainjogger"
	"ledger-backend/internal/module/budgets"
	"ledger-backend/internal/module/cards"
	"ledger-backend/internal/module/categories"
	"ledger-backend/internal/module/copilot"
	"ledger-backend/internal/module/emis"
	"ledger-backend/internal/module/funds"
	"ledger-backend/internal/module/insights"
	"ledger-backend/internal/module/mandates"
	"ledger-backend/internal/module/profile"
	"ledger-backend/internal/module/snapshots"
	"ledger-backend/internal/module/stocks"
	"ledger-backend/internal/module/vendors"
)

// fake answers each of the three prompts.
type fake struct{ calls int }

func (f *fake) Chat(_ context.Context, system, user string) (string, error) {
	f.calls++
	switch system {
	case categorisePrompt:
		return `{"items":[{"i":0,"category":"Groceries","why":"a shop"}]}`, nil
	case advisePrompt:
		return `{"items":[{"i":0,"advice":"Have a look at it."}]}`, nil
	}
	return `{"brief":"Start with the top item."}`, nil
}

func newService(t *testing.T, llm Chatter) (*Service, *db.DB, *categories.Service) {
	d := dbtest.New(t)
	ctx := context.Background()
	must := func(err error) {
		if err != nil {
			t.Fatal(err)
		}
	}
	cats, err := categories.NewService(ctx, d)
	must(err)
	acc, err := accounts.NewService(ctx, d)
	must(err)
	vend := vendors.NewService(d)
	stock := stocks.NewService(d, stocks.NewYahoo("http://127.0.0.1:1"))
	fund := funds.NewService(d)
	card := cards.NewService(d)
	prof := profile.NewService(d)
	emi := emis.NewService(d)
	mand := mandates.NewService(d)
	ins := insights.NewService(d)
	snaps := snapshots.NewService(d, acc, card, emi, fund, stock, prof)
	cop := copilot.NewService(d, acc, card, prof, emi, fund, mand, budgets.NewService(d), cats, ins, snaps, brainjogger.NewService(d))
	return NewService(d, cop, ins, vend, acc, cats, mand, llm), d, cats
}

func TestRefreshAndAnswer(t *testing.T) {
	llm := &fake{}
	s, d, cats := newService(t, llm)
	ctx := context.Background()
	now := time.Now()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := d.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	list, err := cats.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !hasCategory(list, "Groceries") {
		exec(`INSERT INTO ledger.categories (user_id, id, name) VALUES ($1, $2, 'Groceries')`, d.UserID, bson.NewObjectID())
	}
	pay := func(vendor string, paise int64, at time.Time) {
		t.Helper()
		exec(`INSERT INTO ledger.transactions (user_id, id, raw_id, type, amount_paise, occurred_at, received_at, direction, raw_vendor, needs_review, review_reason)
			VALUES ($1, $2, $3, 'expense', $4, $5, $5, 'debit', $6, true, 'unknown_vendor')`, d.UserID, bson.NewObjectID(), bson.NewObjectID(), paise, at.UTC(), vendor)
	}
	pay("KUMAR STORES", 45_000, now.Add(-2*time.Hour))
	pay("KUMAR STORES", 45_000, now.Add(-2*time.Hour+time.Minute))
	exec(`INSERT INTO ledger.debts (user_id, id, person, source, amount_paise, created_at) VALUES ($1, $2, 'Ravi', 'Cash', 100000, $3)`,
		d.UserID, bson.NewObjectID(), now.AddDate(0, 0, -40))

	if empty, err := s.Overview(ctx, now); err != nil || empty.Items == nil || empty.Checked == nil {
		t.Fatalf("an empty overview must hold empty lists: %+v, %v", empty, err)
	}
	if err := s.Refresh(ctx, now); err != nil {
		t.Fatal(err)
	}
	o, err := s.Overview(ctx, now)
	if err != nil {
		t.Fatal(err)
	}
	got := kindsOf(o.Items)
	payee, ok := got["unknown_payee"]
	if !ok || payee.Action.CategoryID == "" || !strings.HasPrefix(payee.AINote, "Looks like Groceries") {
		t.Fatalf("payee = %+v", payee)
	}
	for _, k := range []string{"duplicate", "owed_old"} {
		if _, ok := got[k]; !ok {
			t.Fatalf("no %s in %+v", k, o.Items)
		}
	}
	if o.Brief != "Start with the top item." {
		t.Errorf("brief = %q", o.Brief)
	}

	// A second pass moments later asks the model nothing and raises nothing twice.
	calls := llm.calls
	if err := s.Refresh(ctx, now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	again, _ := s.Overview(ctx, now)
	if llm.calls != calls || len(again.Items) != len(o.Items) {
		t.Errorf("calls %d -> %d, items %d -> %d", calls, llm.calls, len(o.Items), len(again.Items))
	}
	if kindsOf(again.Items)["unknown_payee"].Action.CategoryID != payee.Action.CategoryID {
		t.Error("the guessed category was lost")
	}

	// Dismissed stays dismissed.
	if err := s.Answer(ctx, got["duplicate"].ID, Answer{Action: "dismiss"}, now); err != nil {
		t.Fatal(err)
	}
	// Accepting the category guess files both payments under a new vendor.
	if err := s.Answer(ctx, payee.ID, Answer{Action: "accept", Name: "Kumar Stores"}, now); err != nil {
		t.Fatal(err)
	}
	var linked int
	if err := d.QueryRow(ctx, `SELECT count(*) FROM ledger.transactions WHERE user_id = $1 AND vendor_id IS NOT NULL`, d.UserID).Scan(&linked); err != nil || linked != 2 {
		t.Fatalf("linked %d, %v", linked, err)
	}
	// Paying the debt resolves its reminder without anyone touching it.
	exec(`UPDATE ledger.debts SET paid_at = now() WHERE user_id = $1`, d.UserID)
	if err := s.Refresh(ctx, now.Add(2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	last, _ := s.Overview(ctx, now)
	for _, k := range []string{"duplicate", "owed_old", "unknown_payee"} {
		if f, ok := kindsOf(last.Items)[k]; ok {
			t.Errorf("%s is still open: %+v", k, f)
		}
	}
}

func hasCategory(list []categories.Category, name string) bool {
	for _, c := range list {
		if c.Name == name {
			return true
		}
	}
	return false
}

func TestForecastIsChecked(t *testing.T) {
	s, d, cats := newService(t, nil)
	ctx := context.Background()
	list, err := cats.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	cat := bson.NewObjectID()
	if len(list) > 0 {
		cat = list[0].ID
	} else if _, err := d.Exec(ctx, `INSERT INTO ledger.categories (user_id, id, name) VALUES ($1, $2, 'Food')`, d.UserID, cat); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	then := now.AddDate(0, -1, 0)
	f := Finding{ID: forecastID(cat.Hex(), then), Kind: "budget_forecast", Type: "prediction", Pages: []string{"budgets"},
		Title: "t", Body: "b", Tone: "warn", Action: Action{CategoryID: cat.Hex(), AmountPaise: 500_000}}
	if err := s.save(ctx, []Finding{f}, then); err != nil {
		t.Fatal(err)
	}
	if err := s.closeForecasts(ctx, now); err != nil {
		t.Fatal(err)
	}
	o, err := s.Overview(ctx, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(o.Items) != 0 || len(o.Checked) != 1 || !strings.Contains(o.Checked[0].Outcome, "Predicted ₹5,000") {
		t.Fatalf("items %+v checked %+v", o.Items, o.Checked)
	}
}
