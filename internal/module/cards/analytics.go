package cards

import (
	"context"
	"math"
	"sort"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"ledger-backend/internal/db"
	"ledger-backend/internal/ist"
)

// Analytics is what the credit cards page derives from the user's statements, payments, balances and loans. Money is paise.
// Every figure says how much data stands behind it: with few statements or few days of the month, it is an estimate, not a fact.
type Analytics struct {
	Projection Projection `json:"projection"`
	Deviation  Deviation  `json:"deviation"`
	History    History    `json:"history"`
	Cash       CashCover  `json:"cash"`
	Emi        EmiSplit   `json:"emi"`
}

// ---- Month-end projection ----

// Projection is card spending this calendar month (IST) so far and where the current pace ends. Expenses and cash withdrawals less refunds.
type Projection struct {
	Month       string `json:"month"` // YYYY-MM
	SpentPaise  int64  `json:"spent_paise"`
	DaysElapsed int    `json:"days_elapsed"`
	DaysInMonth int    `json:"days_in_month"`
	// ProjectedPaise is the spend at month end if the daily pace so far holds. Zero when nothing has been spent.
	ProjectedPaise int64 `json:"projected_paise"`
	DailyPaise     int64 `json:"daily_paise"`
	// Confidence is low in the first week of a month: one large purchase swings the projection.
	Confidence string `json:"confidence"` // low | medium | high
}

// Project extends the month's spend at its current daily pace. now's IST date decides the day of the month; today counts as a day elapsed.
func Project(spent int64, now time.Time) Projection {
	n := now.In(ist.Loc)
	p := Projection{Month: n.Format("2006-01"), SpentPaise: max(spent, 0), DaysElapsed: n.Day(), DaysInMonth: time.Date(n.Year(), n.Month()+1, 0, 0, 0, 0, 0, ist.Loc).Day()}
	p.DailyPaise = p.SpentPaise / int64(p.DaysElapsed)
	p.ProjectedPaise = p.SpentPaise * int64(p.DaysInMonth) / int64(p.DaysElapsed)
	switch {
	case p.DaysElapsed < 8:
		p.Confidence = "low"
	case p.DaysElapsed < 20:
		p.Confidence = "medium"
	default:
		p.Confidence = "high"
	}
	return p
}

// ---- Spending deviation ----

// Deviation compares the latest statement month's spending with the months before it.
type Deviation struct {
	Months       int     `json:"months"`        // statement months that have spending, the latest included
	MeanPaise    int64   `json:"mean_paise"`    // of the months before the latest
	StdDevPaise  int64   `json:"stddev_paise"`  // of the months before the latest
	LatestMonth  string  `json:"latest_month"`  // YYYY-MM
	LatestPaise  int64   `json:"latest_paise"`  //
	VsMeanPct    float64 `json:"vs_mean_pct"`   // latest against the mean of the earlier months
	ZScore       float64 `json:"z_score"`       // how many standard deviations; 0 when there is no spread to measure by
	Unusual      bool    `json:"unusual"`       // needs three earlier months to compare with: with fewer, nothing is called unusual
	Direction    string  `json:"direction"`     // above | below | in_line
	EnoughMonths bool    `json:"enough_months"` // at least 3 earlier months
}

// MonthSpend is one statement month's total card spending.
type MonthSpend struct {
	Month string // YYYY-MM
	Paise int64
}

// Deviate measures the last entry of months (oldest first) against the entries before it. Months with no statement must be left out, not zero.
func Deviate(months []MonthSpend) Deviation {
	d := Deviation{Months: len(months), Direction: "in_line"}
	if len(months) == 0 {
		return d
	}
	last := months[len(months)-1]
	d.LatestMonth, d.LatestPaise = last.Month, last.Paise
	prior := months[:len(months)-1]
	if len(prior) == 0 {
		return d
	}
	var sum float64
	for _, m := range prior {
		sum += float64(m.Paise)
	}
	mean := sum / float64(len(prior))
	var sq float64
	for _, m := range prior {
		sq += (float64(m.Paise) - mean) * (float64(m.Paise) - mean)
	}
	sd := math.Sqrt(sq / float64(len(prior)))
	d.MeanPaise, d.StdDevPaise = int64(mean+0.5), int64(sd+0.5)
	if mean > 0 {
		d.VsMeanPct = (float64(last.Paise) - mean) / mean * 100
	}
	if sd > 0 {
		d.ZScore = (float64(last.Paise) - mean) / sd
	}
	d.EnoughMonths = len(prior) >= 3
	d.Unusual = len(prior) >= 3 && (math.Abs(d.ZScore) >= 2 || (sd == 0 && mean > 0 && math.Abs(d.VsMeanPct) >= 50))
	switch {
	case d.VsMeanPct >= 10:
		d.Direction = "above"
	case d.VsMeanPct <= -10:
		d.Direction = "below"
	}
	return d
}

// ---- Payment history ----

// Pay is one payment made towards a card: a linked bank payment or one recorded by hand.
type Pay struct {
	CardID bson.ObjectID
	At     time.Time
	Paise  int64
}

// Settled is how one statement ended: full (all of it paid by the due date), minimum (at least the minimum, not all), late (less than the
// minimum by the due date, which has passed), pending (the due date has not passed) or none (nothing was due).
type Settled struct {
	CardID     string `json:"card_id"`
	Statement  string `json:"statement_date"`
	Due        string `json:"due_date"`
	TotalPaise int64  `json:"total_due_paise"`
	PaidPaise  int64  `json:"paid_by_due_paise"`
	Outcome    string `json:"outcome"` // full | minimum | late | pending | none
	// DaysEarly is how many days before the due date the bill was paid in full (negative: after it). Set only when the outcome is full and a payment is known.
	DaysEarly *int `json:"days_early,omitempty"`
}

// History is how the user has paid past statements. It judges only the statements that have a due date behind them, and says how many.
type History struct {
	Statements      int       `json:"statements"` // judged: outcome full, minimum or late
	Full            int       `json:"full"`
	Minimum         int       `json:"minimum"`
	Late            int       `json:"late"`
	Pending         int       `json:"pending"`
	OnTimePct       float64   `json:"on_time_pct"`    // full or minimum, of those judged
	FullPct         float64   `json:"full_pct"`       // full, of those judged
	AvgDaysEarly    *float64  `json:"avg_days_early"` // across statements paid in full
	InterestPaise   int64     `json:"interest_paise"` // charges on the judged statements
	Recent          []Settled `json:"recent"`         // newest first, up to 12
	StatementsKnown int       `json:"statements_known"`
}

// Settle judges every bill against the payments made between its statement date and its due date (inclusive). Payments made before the statement
// date belong to the earlier bill, and a payment after the due date is late, so it does not count. now decides whether a due date has passed.
func Settle(bills []Bill, pays []Pay, now time.Time) History {
	h := History{Recent: []Settled{}, StatementsKnown: len(bills)}
	sorted := append([]Bill(nil), bills...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Date.After(sorted[j].Date) })
	var early []float64
	for _, b := range sorted {
		end := b.Due.AddDate(0, 0, 1) // the due day itself still counts
		var paid int64
		var fullAt time.Time
		var window []Pay
		for _, p := range pays {
			if p.CardID == b.CardID && !p.At.Before(b.Date) && p.At.Before(end) {
				window = append(window, p)
			}
		}
		sort.Slice(window, func(i, j int) bool { return window[i].At.Before(window[j].At) })
		for _, p := range window {
			paid += p.Paise
			if fullAt.IsZero() && paid >= b.TotalDue {
				fullAt = p.At
			}
		}
		s := Settled{CardID: b.CardID.Hex(), Statement: b.Date.Format("2006-01-02"), Due: b.Due.Format("2006-01-02"), TotalPaise: b.TotalDue, PaidPaise: paid}
		switch {
		case b.TotalDue <= 0:
			s.Outcome = "none"
		case now.In(ist.Loc).Before(end) && paid < b.TotalDue:
			s.Outcome, h.Pending = "pending", h.Pending+1
		case paid >= b.TotalDue:
			s.Outcome, h.Full = "full", h.Full+1
			days := int(Day(b.Due.Year(), b.Due.Month(), b.Due.Day()).Sub(Day(fullAt.In(ist.Loc).Year(), fullAt.In(ist.Loc).Month(), fullAt.In(ist.Loc).Day())).Hours() / 24)
			s.DaysEarly = &days
			early = append(early, float64(days))
		case paid >= b.MinDue && b.MinDue > 0:
			s.Outcome, h.Minimum = "minimum", h.Minimum+1
		default:
			s.Outcome, h.Late = "late", h.Late+1
		}
		if s.Outcome == "full" || s.Outcome == "minimum" || s.Outcome == "late" {
			h.InterestPaise += b.Charges
		}
		if len(h.Recent) < 12 {
			h.Recent = append(h.Recent, s)
		}
	}
	h.Statements = h.Full + h.Minimum + h.Late
	if h.Statements > 0 {
		h.OnTimePct = float64(h.Full+h.Minimum) / float64(h.Statements) * 100
		h.FullPct = float64(h.Full) / float64(h.Statements) * 100
	}
	if len(early) > 0 {
		var t float64
		for _, e := range early {
			t += e
		}
		a := t / float64(len(early))
		h.AvgDaysEarly = &a
	}
	return h
}

// ---- Cash against bills ----

// CashCover is whether the money in the user's accounts covers the card bills falling due in the next 30 days.
type CashCover struct {
	CashPaise   int64  `json:"cash_paise"`
	Accounts    int    `json:"accounts"`
	DuePaise    int64  `json:"due_30d_paise"` // unpaid statements due within 30 days (overdue ones included)
	ShortPaise  int64  `json:"short_paise"`   // how much more cash the bills need; 0 when covered
	LeftPaise   int64  `json:"left_paise"`    // cash after paying them; 0 when short
	Covered     bool   `json:"covered"`
	CoveredNote string `json:"note,omitempty"`
	// Bills in due order, each with the cash remaining after paying it and the ones before it.
	Bills []CoverBill `json:"bills"`
}

// CoverBill is one bill and whether cash is still there once it and every earlier bill is paid.
type CoverBill struct {
	CardID         string `json:"card_id"`
	Name           string `json:"name"`
	DueDate        string `json:"due_date"`
	UnpaidPaise    int64  `json:"unpaid_paise"`
	CashAfterPaise int64  `json:"cash_after_paise"` // can be negative: the bill is not covered
	Covered        bool   `json:"covered"`
}

// Cover lays the open bills due within 30 days against the cash, soonest first. Cash is the accounts' total: it is not reserved for the bills,
// so the answer says whether the money exists, not whether it is free of other uses.
func Cover(views []View, cash int64, accounts int, now time.Time) CashCover {
	c := CashCover{CashPaise: cash, Accounts: accounts, Bills: []CoverBill{}}
	type due struct {
		v View
		s *Statement
	}
	var open []due
	for _, v := range views {
		s := v.Statement
		if s != nil && s.UnpaidPaise > 0 && s.Status != "paid" && s.Status != "no_due" && s.DaysToDue <= 30 {
			open = append(open, due{v, s})
		}
	}
	sort.Slice(open, func(i, j int) bool { return open[i].s.DueDate < open[j].s.DueDate })
	left := cash
	for _, d := range open {
		left -= d.s.UnpaidPaise
		c.DuePaise += d.s.UnpaidPaise
		c.Bills = append(c.Bills, CoverBill{CardID: d.v.ID.Hex(), Name: d.v.Name, DueDate: d.s.DueDate, UnpaidPaise: d.s.UnpaidPaise, CashAfterPaise: left, Covered: left >= 0})
	}
	c.Covered = left >= 0
	c.ShortPaise, c.LeftPaise = max(-left, 0), max(left, 0)
	switch {
	case accounts == 0:
		c.CoveredNote = "No bank account is tracked, so there is no balance to compare with."
	case len(open) == 0:
		c.CoveredNote = "No card bill falls due in the next 30 days."
	}
	return c
}

// ---- EMI-adjusted outstanding ----

// EmiSplit separates what is owed on the cards into instalments already committed and everything else. The committed part is not new spending.
type EmiSplit struct {
	OutstandingPaise int64   `json:"outstanding_paise"`
	EmiLeftPaise     int64   `json:"emi_left_paise"`    // principal still to be paid on linked, active loans
	EmiMonthlyPaise  int64   `json:"emi_monthly_paise"` // instalments falling due each month
	RegularPaise     int64   `json:"regular_paise"`     // outstanding less the committed part, never below zero
	CommittedShare   float64 `json:"committed_share"`   // committed part, as a share of outstanding
	// UtilisationExEmi is utilisation if the committed instalments are left out; nil without a limit.
	UtilisationExEmi *float64  `json:"utilisation_ex_emi,omitempty"`
	Cards            []EmiCard `json:"cards"`
}

// EmiCard is one card's split.
type EmiCard struct {
	CardID       string `json:"card_id"`
	Name         string `json:"name"`
	UsedPaise    int64  `json:"used_paise"`
	EmiLeftPaise int64  `json:"emi_left_paise"`
	RegularPaise int64  `json:"regular_paise"`
}

// SplitEmi reads the cards' outstanding against their linked loans. Only owners of a shared limit count towards the limit, as everywhere else.
func SplitEmi(views []View) EmiSplit {
	e := EmiSplit{Cards: []EmiCard{}}
	var limit, used int64
	for _, v := range views {
		left := min(v.LinkedLeftPaise, v.UsedPaise)
		e.OutstandingPaise += v.UsedPaise
		e.EmiLeftPaise += left
		e.EmiMonthlyPaise += v.LinkedMonthlyPaise
		if v.SharedWith == nil {
			limit += v.LimitPaise
		}
		if v.LimitPaise > 0 {
			used += v.UsedPaise
		}
		if left > 0 {
			e.Cards = append(e.Cards, EmiCard{CardID: v.ID.Hex(), Name: v.Name, UsedPaise: v.UsedPaise, EmiLeftPaise: left, RegularPaise: v.UsedPaise - left})
		}
	}
	e.RegularPaise = e.OutstandingPaise - e.EmiLeftPaise
	if e.OutstandingPaise > 0 {
		e.CommittedShare = float64(e.EmiLeftPaise) / float64(e.OutstandingPaise)
	}
	if limit > 0 {
		u := float64(max(used-e.EmiLeftPaise, 0)) / float64(limit)
		e.UtilisationExEmi = &u
	}
	return e
}

// ---- Service ----

// Analytics gathers the inputs in a few queries and runs the pure functions above.
func (s *Service) Analytics(ctx context.Context, now time.Time) (*Analytics, error) {
	views, err := s.Views(ctx, now)
	if err != nil {
		return nil, err
	}
	a := &Analytics{Emi: SplitEmi(views)}

	var spent int64
	n := now.In(ist.Loc)
	monthStart := time.Date(n.Year(), n.Month(), 1, 0, 0, 0, 0, ist.Loc)
	if err := s.db.QueryRow(ctx, `SELECT coalesce(sum(CASE type WHEN 'refund' THEN -amount_paise ELSE amount_paise END), 0)::bigint
		FROM ledger.transactions WHERE user_id = $1 AND card_id IS NOT NULL AND paid_card_id IS NULL AND type IN ('expense', 'atm', 'refund') AND occurred_at >= $2`,
		s.db.UserID, monthStart).Scan(&spent); err != nil {
		return nil, err
	}
	a.Projection = Project(spent, now)

	months, err := db.All[struct {
		Month string `db:"month"`
		Paise int64  `db:"paise"`
	}](ctx, s.db, `SELECT to_char(statement_date, 'YYYY-MM') AS month, sum(spends_paise)::bigint AS paise FROM ledger.card_statements
		WHERE user_id = $1 GROUP BY 1 ORDER BY 1`, s.db.UserID)
	if err != nil {
		return nil, err
	}
	series := make([]MonthSpend, len(months))
	for i, m := range months {
		series[i] = MonthSpend{m.Month, m.Paise}
	}
	a.Deviation = Deviate(series)

	bills, err := db.All[Bill](ctx, s.db, `SELECT id, card_id, period_from, period_to, statement_date, due_date, total_due_paise, min_due_paise,
			opening_paise, spends_paise, charges_paise, credits_paise FROM ledger.card_statements WHERE user_id = $1 ORDER BY statement_date`, s.db.UserID)
	if err != nil {
		return nil, err
	}
	for i, b := range bills {
		bills[i].Date, bills[i].Due = Day(b.Date.Year(), b.Date.Month(), b.Date.Day()), Day(b.Due.Year(), b.Due.Month(), b.Due.Day())
	}
	pays, err := db.All[struct {
		CardID bson.ObjectID `db:"card"`
		At     time.Time     `db:"at"`
		Paise  int64         `db:"paise"`
	}](ctx, s.db, `SELECT paid_card_id AS card, occurred_at AS at, amount_paise AS paise FROM ledger.transactions WHERE user_id = $1 AND paid_card_id IS NOT NULL
		UNION ALL SELECT card_id, paid_at, amount_paise FROM ledger.card_payments WHERE user_id = $1`, s.db.UserID)
	if err != nil {
		return nil, err
	}
	ps := make([]Pay, len(pays))
	for i, p := range pays {
		ps[i] = Pay{p.CardID, p.At, p.Paise}
	}
	a.History = Settle(bills, ps, now)

	var cash int64
	var accounts int
	if err := s.db.QueryRow(ctx, `SELECT count(*), coalesce(sum(a.opening_balance_paise + coalesce(t.net, 0)), 0)::bigint FROM ledger.accounts a
		LEFT JOIN LATERAL (SELECT sum(signed_paise)::bigint AS net FROM ledger.transactions
			WHERE user_id = a.user_id AND account_id = a.id AND received_at >= a.opening_at) t ON true WHERE a.user_id = $1`, s.db.UserID).Scan(&accounts, &cash); err != nil {
		return nil, err
	}
	a.Cash = Cover(views, cash, accounts, now)
	return a, nil
}
