package findings

import (
	"context"
	"strings"
	"testing"
	"time"

	"ledger-backend/internal/ist"
	"ledger-backend/internal/module/copilot"
	"ledger-backend/internal/module/insights"
	"ledger-backend/internal/module/mandates"
	"ledger-backend/internal/module/vendors"
)

var now = time.Date(2027, 1, 10, 12, 0, 0, 0, ist.Loc)

func kindsOf(fs []Finding) map[string]Finding {
	m := map[string]Finding{}
	for _, f := range fs {
		m[f.Kind] = f
	}
	return m
}

func TestDetect(t *testing.T) {
	st := &copilot.State{Now: now, Cash: 1_000_000, Buffer: 500_000, AccountsTotal: 1, Salary: 5_000_000, SalaryDay: 1, EmiMonthly: 2_500_000,
		Mandates: []mandates.Occ{{Name: "Rent", Paise: 2_000_000, Days: 5}},
		Recurring: []insights.Recurring{
			{Name: "Netflix", Cadence: "monthly", AmountPaise: 64_900, LastPaise: 79_900, Count: 5, LastAt: now.AddDate(0, 0, -3), NextAt: now.AddDate(0, 0, 27), Status: "active"},
			{Name: "Gym", Cadence: "monthly", AmountPaise: 150_000, LastPaise: 150_000, Count: 6, LastAt: now.AddDate(0, 0, -70), Status: "lapsed"},
			{Name: "LIC Premium", Cadence: "yearly", AmountPaise: 2_000_000, LastPaise: 2_000_000, Count: 2, LastAt: now.AddDate(0, -2, 0), NextAt: now.AddDate(0, 10, 0), Status: "active"},
		}}
	got := kindsOf(Detect(Input{
		State:   st,
		Tracked: []string{"lic premium"},
		Unknown: []vendors.Cluster{
			{Keys: []string{"kumar"}, Name: "KUMAR STORES", Count: 3, Paise: 90_000, Last: now.AddDate(0, 0, -1)},
			{Keys: []string{"old"}, Name: "OLD PAYEE", Count: 1, Paise: 10_000, Last: now.AddDate(0, -5, 0)},
		},
		Recent: []Pay{
			{Key: "a", Name: "Swiggy", Paise: 45_000, At: now.Add(-time.Hour)},
			{Key: "a", Name: "Swiggy", Paise: 45_000, At: now.Add(-time.Hour + 2*time.Minute)},
			{Key: "t", Name: "Tea", Paise: 1_500, At: now.Add(-time.Hour)},
			{Key: "t", Name: "Tea", Paise: 1_500, At: now.Add(-time.Hour + time.Minute)},
		},
		Budgets: []CategoryMonth{
			{CategoryID: "food", Name: "Food", Limit: 1_000_000, Spent: 600_000, Payments: 12},  // 10 days in: heading for 18,600
			{CategoryID: "rent", Name: "Rent", Limit: 2_000_000, Spent: 2_000_000, Payments: 1}, // paid once: no straight line
			{CategoryID: "fuel", Name: "Fuel", Limit: 1_000_000, Spent: 200_000, Payments: 4},
		},
		Accounts: []Account{{ID: "a1", Name: "HDFC", Paise: -5_000}, {ID: "a2", Name: "SBI", Paise: 100}},
		Owed:     []Owed{{Person: "Ravi", Paise: 200_000, Since: now.AddDate(0, 0, -45)}, {Person: "Anu", Paise: 100_000, Since: now.AddDate(0, 0, -5)}},
	}))
	for _, k := range []string{"unknown_payee", "duplicate", "price_hike", "stopped_charge", "budget_forecast", "cash_low", "negative_balance", "owed_old", "emi_load"} {
		if _, ok := got[k]; !ok {
			t.Errorf("no %s finding", k)
		}
	}
	// LIC is already a mandate, so nothing asks to track it; and there is no idle money.
	for _, k := range []string{"untracked_bill", "idle_cash", "prepay"} {
		if f, ok := got[k]; ok {
			t.Errorf("unexpected %s: %s", k, f.Title)
		}
	}
	if f := got["budget_forecast"]; f.Action.AmountPaise != 1_860_000 || !strings.Contains(f.Body, "₹18,600") {
		t.Errorf("forecast = %+v", f)
	}
	if f := got["duplicate"]; f.Title != "Charged twice by Swiggy?" {
		t.Errorf("duplicate = %q", f.Title)
	}
	if f := got["owed_old"]; f.Title != "Remind Ravi" {
		t.Errorf("owed = %q", f.Title)
	}
}

func TestGrounded(t *testing.T) {
	facts := "₹6,000 spent of ₹10,000. At this pace the month ends near ₹18,600."
	for text, want := range map[string]bool{
		"Cut back now, or you will end near ₹18600.":  true,
		"You have 21 days left; skip 2 orders.":       true, // short numbers are not money
		"Keep it under ₹450 a day to stay on budget.": false,
		"You could save ₹1,00,000 this year.":         false,
	} {
		if got := grounded(text, facts); got != want {
			t.Errorf("grounded(%q) = %v", text, got)
		}
	}
}

type reply string

func (r reply) Chat(context.Context, string, string) (string, error) { return string(r), nil }

func TestCategorise(t *testing.T) {
	got, err := categorise(context.Background(), reply("```json\n"+`{"items":[{"i":0,"category":"food","why":"a food app"},
		{"i":1,"category":"Gambling"},{"i":7,"category":"Food"}]}`+"\n```"), []string{"Food", "Fuel"}, nil, []map[string]any{{"name": "a"}, {"name": "b"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Category != "Food" {
		t.Errorf("only a real category for a real payee may pass: %+v", got)
	}
}

func TestAdviseDropsInventedFigures(t *testing.T) {
	got, err := advise(context.Background(), reply(`{"items":[{"i":0,"advice":"Pause it."},{"i":1,"advice":"You will lose ₹9,999."}]}`),
		[]Finding{{Body: "a"}, {Body: "b"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0] != "Pause it." {
		t.Errorf("advise = %v", got)
	}
}
