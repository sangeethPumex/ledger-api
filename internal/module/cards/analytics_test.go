package cards

import (
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
)

func TestProject(t *testing.T) {
	p := Project(1000000, at(2026, 12, 10)) // 10 of 31 days
	if p.DaysElapsed != 10 || p.DaysInMonth != 31 || p.ProjectedPaise != 3100000 || p.DailyPaise != 100000 || p.Confidence != "medium" {
		t.Errorf("%+v", p)
	}
	if p := Project(500, at(2026, 2, 3)); p.DaysInMonth != 28 || p.Confidence != "low" {
		t.Errorf("february: %+v", p)
	}
	if p := Project(-5, at(2026, 12, 25)); p.SpentPaise != 0 || p.ProjectedPaise != 0 || p.Confidence != "high" {
		t.Errorf("negative spend (refunds ahead of purchases) must read as none: %+v", p)
	}
}

func TestDeviate(t *testing.T) {
	ms := func(v ...int64) []MonthSpend {
		out := make([]MonthSpend, len(v))
		for i, p := range v {
			out[i] = MonthSpend{"2026-0" + string(rune('1'+i)), p}
		}
		return out
	}
	if d := Deviate(nil); d.Months != 0 || d.Unusual {
		t.Errorf("empty: %+v", d)
	}
	if d := Deviate(ms(100)); d.Unusual || d.EnoughMonths || d.MeanPaise != 0 {
		t.Errorf("one month has nothing to compare with: %+v", d)
	}
	// 3.6x the average is flagged once there are three earlier months
	d := Deviate(ms(3000000, 3500000, 4000000, 12000000))
	if !d.Unusual || d.Direction != "above" || d.MeanPaise != 3500000 || d.VsMeanPct < 240 {
		t.Errorf("spike: %+v", d)
	}
	if d := Deviate(ms(3000000, 3500000, 12000000)); d.Unusual || d.EnoughMonths {
		t.Errorf("two earlier months are not enough to call anything unusual: %+v", d)
	}
	if d := Deviate(ms(2000000, 5000000, 3500000, 3000000)); d.Unusual || d.Direction != "below" {
		t.Errorf("a lower month is not unusual here: %+v", d)
	}
}

func TestSettle(t *testing.T) {
	id := bson.NewObjectID()
	bill := func(stmt, due time.Time, total, min int64) Bill {
		return Bill{CardID: id, Date: stmt, Due: due, TotalDue: total, MinDue: min, Charges: 0}
	}
	bills := []Bill{
		bill(Day(2026, 8, 20), Day(2026, 9, 6), 100000, 5000),    // paid in full, 3 days early
		bill(Day(2026, 9, 20), Day(2026, 10, 6), 200000, 10000),  // only the minimum
		bill(Day(2026, 10, 20), Day(2026, 11, 6), 300000, 15000), // paid after the due date: late
		bill(Day(2026, 11, 20), Day(2026, 12, 6), 400000, 20000), // paid in full on the due day
		bill(Day(2026, 12, 20), Day(2027, 1, 6), 500000, 25000),  // not due yet
	}
	pays := []Pay{
		{id, at(2026, 9, 3), 100000},
		{id, at(2026, 10, 5), 20000},  // minimum: 10000 is the minimum, 20000 is more but not all
		{id, at(2026, 11, 8), 300000}, // two days late
		{id, at(2026, 12, 6), 400000},
		{id, at(2026, 8, 25), 1}, // belongs to the August bill's window
	}
	h := Settle(bills, pays, at(2026, 12, 28))
	if h.Full != 2 || h.Minimum != 1 || h.Late != 1 || h.Pending != 1 || h.Statements != 4 || h.StatementsKnown != 5 {
		t.Fatalf("counts: %+v", h)
	}
	if h.OnTimePct != 75 || h.FullPct != 50 {
		t.Errorf("rates: on time %v, full %v", h.OnTimePct, h.FullPct)
	}
	if h.AvgDaysEarly == nil || *h.AvgDaysEarly != 1.5 { // 3 days early and 0 days early
		t.Errorf("average days early: %v", h.AvgDaysEarly)
	}
	if h.Recent[0].Outcome != "pending" || h.Recent[2].Outcome != "late" {
		t.Errorf("recent, newest first: %+v", h.Recent)
	}
}

func TestSettleDoesNotCountAnotherCardsPayment(t *testing.T) {
	a, b := bson.NewObjectID(), bson.NewObjectID()
	h := Settle([]Bill{{CardID: a, Date: Day(2026, 9, 20), Due: Day(2026, 10, 6), TotalDue: 100000, MinDue: 5000}}, []Pay{{b, at(2026, 10, 1), 100000}}, at(2026, 12, 1))
	if h.Late != 1 || h.Full != 0 {
		t.Errorf("%+v", h)
	}
}

func view(name string, due string, unpaid int64, status string, days int) View {
	v := View{Card: Card{ID: bson.NewObjectID(), Name: name}}
	v.Statement = &Statement{DueDate: due, UnpaidPaise: unpaid, Status: status, DaysToDue: days}
	return v
}

func TestCover(t *testing.T) {
	vs := []View{view("Later", "2027-01-05", 508400, "unpaid", 14), view("Sooner", "2026-12-30", 1304339, "unpaid", 8), view("Paid", "2026-12-25", 0, "paid", 3), view("Far", "2027-03-01", 99999, "unpaid", 70)}
	c := Cover(vs, 2000000, 2, at(2026, 12, 22))
	if c.DuePaise != 1812739 || !c.Covered || c.LeftPaise != 187261 || len(c.Bills) != 2 || c.Bills[0].Name != "Sooner" {
		t.Errorf("covered: %+v", c)
	}
	c = Cover(vs, 1500000, 1, at(2026, 12, 22))
	if c.Covered || c.ShortPaise != 312739 || !c.Bills[0].Covered || c.Bills[1].Covered || c.Bills[1].CashAfterPaise != -312739 {
		t.Errorf("short: %+v", c)
	}
	if c = Cover(vs, 0, 0, at(2026, 12, 22)); c.CoveredNote == "" {
		t.Error("no accounts must be said, not shown as a shortfall without a reason")
	}
}

func TestSplitEmi(t *testing.T) {
	owner := View{Card: Card{ID: bson.NewObjectID(), Name: "A", LimitPaise: 10000000}, UsedPaise: 3000000, LinkedLeftPaise: 1200000, LinkedMonthlyPaise: 100000}
	plain := View{Card: Card{ID: bson.NewObjectID(), Name: "B", LimitPaise: 10000000}, UsedPaise: 500000}
	e := SplitEmi([]View{owner, plain})
	if e.OutstandingPaise != 3500000 || e.EmiLeftPaise != 1200000 || e.RegularPaise != 2300000 || e.EmiMonthlyPaise != 100000 || len(e.Cards) != 1 {
		t.Errorf("%+v", e)
	}
	if e.UtilisationExEmi == nil || *e.UtilisationExEmi != 0.115 {
		t.Errorf("utilisation without the instalments: %v", e.UtilisationExEmi)
	}
	over := SplitEmi([]View{{Card: Card{ID: bson.NewObjectID()}, UsedPaise: 100, LinkedLeftPaise: 900}})
	if over.EmiLeftPaise != 100 || over.RegularPaise != 0 {
		t.Errorf("loans cannot exceed what is owed: %+v", over)
	}
}
