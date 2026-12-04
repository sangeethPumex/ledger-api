// Package weddingfinance answers whether the people's own money covers what the wedding still needs. Pure arithmetic; all money is paise.
package weddingfinance

import (
	"cmp"
	"math"
	"slices"
	"time"

	"ledger-backend/internal/ist"
	"ledger-backend/internal/module/copilot"
	"ledger-backend/internal/module/planner"
)

const (
	billDays    = 90  // how far ahead bills count against the gap and show in the calendar
	maxDays     = 365 // the furthest the forecast looks
	monthDays   = 30.4
	maxCalendar = 60
)

// Member is one person's money. Failed means it could not be read.
type Member struct {
	Name string
	Me   bool
	copilot.Outlook
	NetWorthPaise     int64
	DebtFundsPaise    int64
	MetalFundsPaise   int64
	EquityFundsPaise  int64
	MFPaise           int64 // all mutual funds, for someone who keeps no per-fund records
	StocksPaise       int64
	OtherPaise        int64
	WeddingSpentPaise int64 // this month, from linked payments
	Failed            bool
}

type Point struct {
	Date  string `json:"date"`
	Paise int64  `json:"paise"`
}

type Item struct {
	Date    string `json:"date"`
	Title   string `json:"title"`
	Paise   int64  `json:"paise"`
	Kind    string `json:"kind"` // wedding | mandate | emi | card | renewal
	Overdue bool   `json:"overdue,omitempty"`
}

type Rung struct {
	Name            string `json:"name"`
	Paise           int64  `json:"paise"`
	CumulativePaise int64  `json:"cumulativePaise"`
	Needed          bool   `json:"needed"` // part of what it takes to cover the wedding and the bills
}

type Report struct {
	Wedding planner.Money `json:"wedding"`

	EventDate string `json:"eventDate,omitempty"` // the next event still ahead
	DaysLeft  int    `json:"daysLeft"`

	UnpaidPaise         int64 `json:"unpaidPaise"`
	ToPayPaise          int64 `json:"toPayPaise"` // unpaid less what family is still to give
	CashPaise           int64 `json:"cashPaise"`
	BillsPaise          int64 `json:"billsPaise"` // EMIs, mandates, cards and renewals in the next 90 days
	BufferPaise         int64 `json:"bufferPaise"`
	GapPaise            int64 `json:"gapPaise"` // negative is money missing
	SavePerMonthPaise   int64 `json:"savePerMonthPaise"`
	RunwayAfterDays     int64 `json:"runwayAfterDays"`
	NetWorthPaise       int64 `json:"netWorthPaise"`
	NetWorthAfterPaise  int64 `json:"netWorthAfterPaise"`
	WeddingThisMonth    int64 `json:"weddingThisMonthPaise"`
	CostPerGuestPaise   int64 `json:"costPerGuestPaise"`
	GiftRecoveryPct     int64 `json:"giftRecoveryPct"`
	EstimateAccuracyPct int64 `json:"estimateAccuracyPct"` // actual as a share of estimate; 0 when unknown
	BeyondForecastPaise int64 `json:"beyondForecastPaise"` // due after the forecast ends

	Forecast []Point  `json:"forecast"`
	Lowest   Point    `json:"lowest"`
	Calendar []Item   `json:"calendar"`
	Ladder   []Rung   `json:"ladder"`
	Missing  []string `json:"missing"` // people whose figures could not be read
}

// offset is whole IST days from today to t.
func offset(today, t time.Time) int {
	return int(math.Round(ist.Midnight(t).Sub(today).Hours() / 24))
}

// Horizon is how many days the forecast runs: to the last event ahead, 90 when none is.
func Horizon(w planner.Money, now time.Time) int {
	today, last := ist.Midnight(now), 0
	for _, d := range []*time.Time{w.WeddingDate, w.ReceptionDate} {
		if d != nil {
			last = max(last, offset(today, *d))
		}
	}
	if last <= 0 {
		return billDays
	}
	return min(last, maxDays)
}

var kinds = map[string]string{"emi": "EMI", "mandate": "Bill", "card": "Card bill", "renewal": "Renewal"}

// Build works out the report. Members' events must reach at least max(Horizon, 90) days.
func Build(w planner.Money, members []Member, now time.Time) Report {
	today := ist.Midnight(now)
	date := func(off int) string { return today.AddDate(0, 0, off).Format(time.DateOnly) }
	horizon := Horizon(w, now)
	r := Report{Wedding: w, Forecast: []Point{}, Calendar: []Item{}, Ladder: []Rung{}, Missing: []string{}}

	event := -1
	for _, d := range []*time.Time{w.WeddingDate, w.ReceptionDate} {
		if d != nil {
			if off := offset(today, *d); off >= 0 && (event < 0 || off < event) {
				event = off
			}
		}
	}
	if event >= 0 {
		r.EventDate, r.DaysLeft = date(event), event
	}

	r.UnpaidPaise = w.BookedUnpaidPaise + w.PlannedUnpaidPaise
	r.ToPayPaise = max(r.UnpaidPaise-w.FamilyPaise, 0)
	// Family money is taken to cover the same share of every payment: when it arrives is not known.
	share := 0.0
	if r.UnpaidPaise > 0 {
		share = float64(r.ToPayPaise) / float64(r.UnpaidPaise)
	}

	var pace, burn, debt, metal, equity, stocks, other, mf int64
	moves := map[int]int64{}
	for _, m := range members {
		if m.Failed {
			r.Missing = append(r.Missing, m.Name)
			continue
		}
		r.CashPaise += m.CashPaise
		r.BufferPaise += m.BufferPaise
		r.NetWorthPaise += m.NetWorthPaise
		r.WeddingThisMonth += m.WeddingSpentPaise
		pace, burn = pace+m.PaceDailyPaise, burn+m.BurnDailyPaise
		if m.DebtFundsPaise+m.MetalFundsPaise+m.EquityFundsPaise > 0 {
			debt, metal, equity = debt+m.DebtFundsPaise, metal+m.MetalFundsPaise, equity+m.EquityFundsPaise
		} else {
			mf += m.MFPaise
		}
		stocks, other = stocks+m.StocksPaise, other+m.OtherPaise
		for _, e := range m.Events {
			if e.Offset <= horizon {
				moves[e.Offset] += e.Paise
			}
			// SIPs are investing, not a bill.
			if e.Paise >= 0 || e.Kind == "sip" || e.Offset > billDays {
				continue
			}
			r.BillsPaise -= e.Paise
			title := e.Name
			if !m.Me { // only the kind and amount cross between people, never who the other one pays
				title = m.Name + " · " + kinds[e.Kind]
			}
			r.Calendar = append(r.Calendar, Item{Date: e.Date, Title: title, Paise: -e.Paise, Kind: e.Kind})
		}
	}

	for _, d := range w.Dues {
		off := horizon // no date: assume it is settled by the event
		if event >= 0 {
			off = min(event, horizon)
		}
		if d.Date != nil {
			off = offset(today, *d.Date)
			if off <= billDays {
				r.Calendar = append(r.Calendar, Item{Date: date(off), Title: d.Title, Paise: d.Paise, Kind: "wedding", Overdue: off < 0})
			}
		}
		paise := int64(math.Round(float64(d.Paise) * share))
		if off > horizon {
			r.BeyondForecastPaise += paise
			continue
		}
		moves[max(off, 0)] -= paise
	}

	balance := r.CashPaise
	for off := 0; off <= horizon; off++ {
		if off > 0 {
			balance -= pace
		}
		balance += moves[off]
		p := Point{date(off), balance}
		r.Forecast = append(r.Forecast, p)
		if off == 0 || balance < r.Lowest.Paise {
			r.Lowest = p
		}
	}

	r.GapPaise = r.CashPaise - r.ToPayPaise - r.BillsPaise - r.BufferPaise
	if r.GapPaise < 0 && event >= 0 {
		r.SavePerMonthPaise = int64(math.Ceil(float64(-r.GapPaise) / math.Max(float64(event)/monthDays, 1)))
	}
	if burn > 0 {
		r.RunwayAfterDays = max(r.CashPaise-r.ToPayPaise, 0) / burn
	}
	r.NetWorthAfterPaise = r.NetWorthPaise - r.ToPayPaise
	if w.ConfirmedHeads > 0 {
		r.CostPerGuestPaise = w.ForecastPaise / w.ConfirmedHeads
	}
	if w.ForecastPaise > 0 {
		r.GiftRecoveryPct = w.CashGiftsPaise * 100 / w.ForecastPaise
	}
	if w.EstimatedPaise > 0 {
		r.EstimateAccuracyPct = w.ActualPaise * 100 / w.EstimatedPaise
	}
	slices.SortStableFunc(r.Calendar, func(a, b Item) int { return cmp.Compare(a.Date, b.Date) })
	r.Calendar = r.Calendar[:min(len(r.Calendar), maxCalendar)]

	need, sum := r.ToPayPaise+r.BillsPaise, int64(0)
	for _, rung := range []Rung{{Name: "Cash above your buffer", Paise: r.CashPaise - r.BufferPaise}, {Name: "Debt funds", Paise: debt},
		{Name: "Gold and silver funds", Paise: metal}, {Name: "Stocks", Paise: stocks}, {Name: "Equity and foreign funds", Paise: equity},
		{Name: "Mutual funds", Paise: mf}, {Name: "Other investments", Paise: other}} {
		if rung.Paise <= 0 {
			continue
		}
		rung.Needed = sum < need
		sum += rung.Paise
		rung.CumulativePaise = sum
		r.Ladder = append(r.Ladder, rung)
	}
	return r
}
