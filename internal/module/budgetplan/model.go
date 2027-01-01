// Package budgetplan is the couple budget planner: a household of two partners, a plan per month and the lines of each plan.
// This file is the pure part (validation, what a line is worth in a month, how it splits, the totals); service.go holds the SQL.
// Money is int64 paise. Shares between partners are basis points of partner A (10000 = all of it), never floats.
package budgetplan

import (
	"fmt"
	"strings"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
)

const (
	maxPaise    = 10_000_000_000 // ₹10 crore: a sanity cap on any one amount
	maxLines    = 200
	maxNameLen  = 80
	maxNoteLen  = 300
	maxPlanNote = 500
)

// Buckets say what a line is, which decides how the totals treat it.
const (
	BucketCommitment = "commitment"
	BucketEssential  = "essential"
	BucketFlexible   = "flexible"
	BucketCardDues   = "card_dues"
	BucketInvestment = "investment"
	BucketWedding    = "wedding"
	BucketOther      = "other"
)

var buckets = map[string]bool{BucketCommitment: true, BucketEssential: true, BucketFlexible: true, BucketCardDues: true, BucketInvestment: true, BucketWedding: true, BucketOther: true}

// Amount types.
const (
	Fixed     = "fixed"     // the same every month
	Estimated = "estimated" // a low / expected / high range
	Tapering  = "tapering"  // a start amount until it settles at the normal amount
	Ends      = "ends"      // stops after a given month
)

// Owners and splits.
const (
	OwnerA, OwnerB, OwnerShared          = "a", "b", "shared"
	SplitEqual, SplitIncome, SplitCustom = "equal", "income", "custom"
)

// Range is what a line is worth in one month: what it could be at the least, what we expect, and at the most.
type Range struct {
	Low      int64 `json:"low_paise"`
	Expected int64 `json:"expected_paise"`
	High     int64 `json:"high_paise"`
}

type Member struct {
	Slot         string `json:"slot" db:"slot"` // "a" or "b"
	Name         string `json:"name" db:"name"`
	LinkedUserID *int64 `json:"linked_user_id" db:"linked_user_id"`
	IncomePaise  int64  `json:"income_paise" db:"income_paise"`
	// Set on its own (SetSalaryAccount), so saving the household keeps it.
	SalaryAccountID *bson.ObjectID `json:"salary_account_id" db:"salary_account_id"`
}

type Household struct {
	ID              bson.ObjectID `json:"id" db:"id"`
	Name            string        `json:"name" db:"name"`
	DefaultSplit    string        `json:"default_split" db:"default_split"`
	DefaultSplitABP int           `json:"default_split_a_bp" db:"default_split_a_bp"`
	Members         []Member      `json:"members" db:"-"`
	SharedWithMe    bool          `json:"shared_with_me" db:"-"` // the reader is a partner in someone else's planner
}

type Plan struct {
	ID           bson.ObjectID `json:"id" db:"id"`
	HouseholdID  bson.ObjectID `json:"household_id" db:"household_id"`
	Month        string        `json:"month" db:"month"` // YYYY-MM
	IncomeAPaise int64         `json:"income_a_paise" db:"income_a_paise"`
	IncomeBPaise int64         `json:"income_b_paise" db:"income_b_paise"`
	BufferPaise  int64         `json:"buffer_paise" db:"buffer_paise"`
	Note         string        `json:"note" db:"note"`
	Status       string        `json:"status" db:"status"` // draft, finalised or closed
	CreatedAt    time.Time     `json:"created_at" db:"created_at"`
	UpdatedAt    time.Time     `json:"updated_at" db:"updated_at"`
}

type Line struct {
	ID           bson.ObjectID  `json:"id" db:"id"`
	Position     int            `json:"position" db:"position"`
	Name         string         `json:"name" db:"name"`
	Bucket       string         `json:"bucket" db:"bucket"`
	CategoryID   *bson.ObjectID `json:"category_id" db:"category_id"`
	Owner        string         `json:"owner" db:"owner"`
	SplitMode    string         `json:"split_mode" db:"split_mode"`
	SplitABP     int            `json:"split_a_bp" db:"split_a_bp"`
	AmountType   string         `json:"amount_type" db:"amount_type"`
	AmountPaise  int64          `json:"amount_paise" db:"amount_paise"`
	LowPaise     *int64         `json:"low_paise" db:"low_paise"`
	HighPaise    *int64         `json:"high_paise" db:"high_paise"`
	StartPaise   *int64         `json:"start_paise" db:"start_paise"`
	SettlesMonth *string        `json:"settles_month" db:"settles_month"` // YYYY-MM
	EndsMonth    *string        `json:"ends_month" db:"ends_month"`       // YYYY-MM
	OnCard       bool           `json:"on_card" db:"on_card"`
	Note         string         `json:"note" db:"note"`
	AccountID    *bson.ObjectID `json:"account_id" db:"account_id"` // the account that pays it
	VendorID     *bson.ObjectID `json:"vendor_id" db:"vendor_id"`

	// Worked out for the plan's month, never stored.
	Effective Range `json:"effective" db:"-"`
	ShareA    int64 `json:"share_a_paise" db:"-"` // partner A's part of the expected amount
	ShareB    int64 `json:"share_b_paise" db:"-"`
}

// LineInput is what a client sends for a line. Clean checks it and drops the fields its amount type does not use.
type LineInput struct {
	Position     *int           `json:"position"`
	Name         string         `json:"name"`
	Bucket       string         `json:"bucket"`
	CategoryID   *bson.ObjectID `json:"category_id"`
	Owner        string         `json:"owner"`
	SplitMode    string         `json:"split_mode"`
	SplitABP     *int           `json:"split_a_bp"`
	AmountType   string         `json:"amount_type"`
	AmountPaise  int64          `json:"amount_paise"`
	LowPaise     *int64         `json:"low_paise"`
	HighPaise    *int64         `json:"high_paise"`
	StartPaise   *int64         `json:"start_paise"`
	SettlesMonth *string        `json:"settles_month"`
	EndsMonth    *string        `json:"ends_month"`
	OnCard       bool           `json:"on_card"`
	Note         string         `json:"note"`
	AccountID    *bson.ObjectID `json:"account_id"`
	VendorID     *bson.ObjectID `json:"vendor_id"`
}

// ParseMonth checks a YYYY-MM string.
func ParseMonth(s string) bool {
	_, err := time.Parse("2006-01", s)
	return err == nil && len(s) == 7
}

func badMoney(v int64) bool { return v < 0 || v > maxPaise }

// Clean trims and defaults in, empties the fields its amount type does not use, and returns what is wrong with it, or "". Pure.
func (in *LineInput) Clean() string {
	in.Name, in.Note = strings.TrimSpace(in.Name), strings.TrimSpace(in.Note)
	if in.Owner == "" {
		in.Owner = OwnerShared
	}
	if in.SplitMode == "" {
		in.SplitMode = SplitEqual
	}
	switch {
	case in.Name == "":
		return "name is required"
	case len(in.Name) > maxNameLen || len(in.Note) > maxNoteLen:
		return "text is too long"
	case !buckets[in.Bucket]:
		return "unknown bucket"
	case in.Owner != OwnerA && in.Owner != OwnerB && in.Owner != OwnerShared:
		return "owner must be a, b or shared"
	case in.SplitMode != SplitEqual && in.SplitMode != SplitIncome && in.SplitMode != SplitCustom:
		return "split must be equal, income or custom"
	case badMoney(in.AmountPaise):
		return "amount is out of range"
	}
	if in.SplitABP == nil {
		half := 5000
		in.SplitABP = &half
	}
	if *in.SplitABP < 0 || *in.SplitABP > 10000 {
		return "custom split must be between 0 and 100%"
	}
	if in.Owner != OwnerShared || in.SplitMode != SplitCustom { // the stored share is only read for a custom split of a shared line
		half := 5000
		in.SplitABP = &half
	}
	if in.Owner != OwnerShared {
		in.SplitMode = SplitEqual
	}
	// Each amount type keeps only its own fields, so the table's checks and the maths read one shape.
	low, high, start, settles, ends := in.LowPaise, in.HighPaise, in.StartPaise, in.SettlesMonth, in.EndsMonth
	in.LowPaise, in.HighPaise, in.StartPaise, in.SettlesMonth, in.EndsMonth = nil, nil, nil, nil, nil
	switch in.AmountType {
	case Fixed:
	case Estimated:
		if low == nil || high == nil {
			return "an estimate needs a low and a high"
		}
		if badMoney(*low) || badMoney(*high) || *low > in.AmountPaise || in.AmountPaise > *high {
			return "low, expected and high must be in order"
		}
		in.LowPaise, in.HighPaise = low, high
	case Tapering:
		if start == nil || settles == nil || badMoney(*start) || !ParseMonth(*settles) {
			return "a tapering line needs a start amount and the month it settles (YYYY-MM)"
		}
		in.StartPaise, in.SettlesMonth = start, settles
	case Ends:
		if ends == nil || !ParseMonth(*ends) {
			return "an ending line needs its last month (YYYY-MM)"
		}
		in.EndsMonth = ends
	default:
		return "amount type must be fixed, estimated, tapering or ends"
	}
	return ""
}

// Effective is what the line is worth in month (YYYY-MM): never negative. Months compare as text, which orders YYYY-MM correctly. Pure.
func (l Line) EffectiveIn(month string) Range {
	switch l.AmountType {
	case Estimated:
		if l.LowPaise != nil && l.HighPaise != nil {
			return Range{*l.LowPaise, l.AmountPaise, *l.HighPaise}
		}
	case Tapering:
		if l.StartPaise != nil && l.SettlesMonth != nil && month < *l.SettlesMonth {
			// Before it settles the expected figure is the start; the normal amount is the best case, the start (or more) the worst.
			return Range{min(*l.StartPaise, l.AmountPaise), *l.StartPaise, max(*l.StartPaise, l.AmountPaise)}
		}
	case Ends:
		if l.EndsMonth != nil && month > *l.EndsMonth {
			return Range{}
		}
	}
	return Range{l.AmountPaise, l.AmountPaise, l.AmountPaise}
}

// Split divides paise between A and B in the stated share of A, so nothing is lost to rounding: B gets the rest. Pure.
func Split(paise int64, aBP int) (a, b int64) {
	a = paise * int64(aBP) / 10000 // paise is capped at ₹10 crore, so this cannot overflow
	return a, paise - a
}

// aShare is partner A's share, in basis points, of a line in a plan with these incomes. Pure.
func aShare(l Line, p Plan) int {
	switch {
	case l.Owner == OwnerA:
		return 10000
	case l.Owner == OwnerB:
		return 0
	}
	switch l.SplitMode {
	case SplitCustom:
		return l.SplitABP
	case SplitIncome:
		if total := p.IncomeAPaise + p.IncomeBPaise; total > 0 {
			return int(p.IncomeAPaise * 10000 / total)
		}
	}
	return 5000 // a line carries its own split; the household default only seeds new lines
}

// Summary is the plan's headline numbers. Committed is what is already owed (commitments and card dues); investment is shown apart
// because it is not lifestyle spending; spending is the rest plus the buffer. Safe extra uses the HIGH end of every uncertain line.
type Summary struct {
	IncomePaise     int64 `json:"income_paise"`
	CommittedPaise  int64 `json:"committed_paise"`
	InvestmentPaise int64 `json:"investment_paise"`
	SpendingPaise   int64 `json:"spending_paise"`
	BufferPaise     int64 `json:"buffer_paise"`
	ExpectedExtra   int64 `json:"expected_extra_paise"` // can be negative: a shortfall
	SafeExtra       int64 `json:"safe_extra_paise"`
	Deficit         bool  `json:"deficit"` // even the expected case does not cover the plan
	// What each partner puts in and takes out, from the expected amounts.
	AIncomePaise int64 `json:"a_income_paise"`
	BIncomePaise int64 `json:"b_income_paise"`
	AOutPaise    int64 `json:"a_out_paise"`
	BOutPaise    int64 `json:"b_out_paise"`
}

// Fill works out every line's effective range and shares for the plan's month, and returns the plan's summary. Pure.
func Fill(p Plan, lines []Line) Summary {
	s := Summary{IncomePaise: p.IncomeAPaise + p.IncomeBPaise, BufferPaise: p.BufferPaise, AIncomePaise: p.IncomeAPaise, BIncomePaise: p.IncomeBPaise}
	var highOut int64 = p.BufferPaise
	s.SpendingPaise = p.BufferPaise
	for i := range lines {
		l := &lines[i]
		l.Effective = l.EffectiveIn(p.Month)
		l.ShareA, l.ShareB = Split(l.Effective.Expected, aShare(*l, p))
		s.AOutPaise += l.ShareA
		s.BOutPaise += l.ShareB
		highOut += l.Effective.High
		switch l.Bucket {
		case BucketCommitment, BucketCardDues:
			s.CommittedPaise += l.Effective.Expected
		case BucketInvestment:
			s.InvestmentPaise += l.Effective.Expected
		default:
			s.SpendingPaise += l.Effective.Expected
		}
	}
	s.AOutPaise += p.BufferPaise / 2 // the buffer is shared evenly; B takes the odd paisa
	s.BOutPaise += p.BufferPaise - p.BufferPaise/2
	s.ExpectedExtra = s.IncomePaise - s.CommittedPaise - s.InvestmentPaise - s.SpendingPaise
	s.SafeExtra = s.IncomePaise - highOut
	s.Deficit = s.ExpectedExtra < 0
	return s
}

// HouseholdInput is what PUT /budget/household takes.
type HouseholdInput struct {
	Name            string `json:"name"`
	DefaultSplit    string `json:"default_split"`
	DefaultSplitABP *int   `json:"default_split_a_bp"`
	Members         []struct {
		Slot         string `json:"slot"`
		Name         string `json:"name"`
		LinkedUserID *int64 `json:"linked_user_id"`
		IncomePaise  int64  `json:"income_paise"`
	} `json:"members"`
}

// Clean checks the household and returns what is wrong with it, or "". Both partners are required and their names are free text. Pure.
func (in *HouseholdInput) Clean() string {
	in.Name = strings.TrimSpace(in.Name)
	if in.DefaultSplit == "" {
		in.DefaultSplit = SplitEqual
	}
	if in.DefaultSplitABP == nil {
		half := 5000
		in.DefaultSplitABP = &half
	}
	switch {
	case len(in.Name) > 60:
		return "text is too long"
	case in.DefaultSplit != SplitEqual && in.DefaultSplit != SplitIncome && in.DefaultSplit != SplitCustom:
		return "split must be equal, income or custom"
	case *in.DefaultSplitABP < 0 || *in.DefaultSplitABP > 10000:
		return "custom split must be between 0 and 100%"
	case len(in.Members) != 2:
		return "both partners are required"
	}
	seen := map[string]bool{}
	for i := range in.Members {
		m := &in.Members[i]
		m.Name = strings.TrimSpace(m.Name)
		switch {
		case m.Slot != "a" && m.Slot != "b" || seen[m.Slot]:
			return "members must be one a and one b"
		case m.Name == "" || len(m.Name) > 60:
			return fmt.Sprintf("partner %s needs a name of up to 60 characters", strings.ToUpper(m.Slot))
		case badMoney(m.IncomePaise):
			return "income is out of range"
		}
		seen[m.Slot] = true
	}
	if a, b := in.Members[0].LinkedUserID, in.Members[1].LinkedUserID; a != nil && b != nil && *a == *b {
		return "the two partners cannot be the same user"
	}
	return ""
}

// PlanPatch changes a plan's header; a field left out stays as it is.
type PlanPatch struct {
	IncomeAPaise *int64  `json:"income_a_paise"`
	IncomeBPaise *int64  `json:"income_b_paise"`
	BufferPaise  *int64  `json:"buffer_paise"`
	Note         *string `json:"note"`
}

// Clean returns what is wrong with the patch, or "". Pure.
func (p *PlanPatch) Clean() string {
	for _, v := range []*int64{p.IncomeAPaise, p.IncomeBPaise, p.BufferPaise} {
		if v != nil && badMoney(*v) {
			return "amount is out of range"
		}
	}
	if p.Note != nil {
		n := strings.TrimSpace(*p.Note)
		if len(n) > maxPlanNote {
			return "note is too long"
		}
		p.Note = &n
	}
	return ""
}
