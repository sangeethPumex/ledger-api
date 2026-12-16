// Package snapshots keeps one row per IST day with everything the app otherwise recomputes on each load: every bank account's balance,
// the value of stocks, mutual funds and other holdings, net worth, what is owed, and that day's spending and income. Charts and history
// read these rows instead of replaying transactions.
//
// Today's row is rewritten from live figures every few minutes (Source "live", Valuation "market"). Past days are rebuilt from the
// transactions, which gives exact balances and spending, but prices were never stored, so holdings are valued at cost
// (Valuation "cost") on days that had no live row. A live row keeps its market values once the day is over.
package snapshots

import (
	"math"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"ledger-backend/internal/ist"
	"ledger-backend/internal/module/accounts"
	"ledger-backend/internal/module/funds"
	"ledger-backend/internal/module/stocks"
)

const Collection = "daily_snapshots"

// StartDay is the first day the table covers: the statements begin on 1 June 2026, so nothing earlier is kept or built.
const StartDay = "2026-06-01"

const (
	SourceLive     = "live"
	SourceBackfill = "backfill"
	ValuedMarket   = "market" // holdings at their quoted price or NAV on the day
	ValuedCost     = "cost"   // holdings at what was paid: no price was recorded for that day
	ValuedStocks   = "stocks" // stocks at that day's Yahoo close, funds and other holdings still at cost
)

type AccountBal struct {
	ID    bson.ObjectID `json:"id" db:"id"`
	Name  string        `json:"name" db:"name"`
	Bank  string        `json:"bank" db:"bank"`
	Last4 string        `json:"last4" db:"last4"`
	Paise int64         `json:"paise" db:"paise"`
}

// Holding is what was paid for a group of investments and what it was worth. Paise.
type Holding struct {
	Invested int64 `json:"investedPaise" db:"invested"`
	Value    int64 `json:"valuePaise" db:"value"`
}

// Snapshot is one day. All money is paise. Pointers are absent when the figure cannot be known for that day.
type Snapshot struct {
	Date string `json:"date" db:"date"` // YYYY-MM-DD, IST

	Accounts []AccountBal `json:"accounts" db:"accounts"`
	Cash     int64        `json:"cashPaise" db:"cash"` // all accounts together at the end of the day

	Stocks Holding `json:"stocks" db:"stocks"`
	MF     Holding `json:"mutualFunds" db:"mf"`
	Other  Holding `json:"other" db:"other"`
	// Invested is the cost of all investments, Investments their value. NetWorth = Cash + Investments; Owed is beside it, never subtracted.
	Invested    int64  `json:"investedPaise" db:"invested"`
	Investments int64  `json:"investmentsPaise" db:"investments"`
	NetWorth    int64  `json:"netWorthPaise" db:"net_worth"`
	Owed        *int64 `json:"owedPaise,omitempty" db:"owed"`          // EMI principal still owed
	CardUsed    *int64 `json:"cardUsedPaise,omitempty" db:"card_used"` // credit used across cards; live rows only

	// The day's own movement.
	Spent        int64 `json:"spentPaise" db:"spent"`            // the user's spending, as the dashboard counts it
	SpentMonth   int64 `json:"spentMonthPaise" db:"spent_month"` // spending from the 1st to this day
	SpendTxns    int   `json:"spendTxns" db:"spend_txns"`
	Income       int64 `json:"incomePaise" db:"income"`
	CardPayments int64 `json:"cardPaymentsPaise" db:"card_payments"` // paid toward card bills; already inside Spent's purchases

	Valuation string    `json:"valuation" db:"valuation"`
	Source    string    `json:"source" db:"source"`
	UpdatedAt time.Time `json:"updatedAt" db:"updated_at"`
}

// Seal fills the totals that follow from the parts. Call after setting Accounts and the three holdings.
func (s *Snapshot) Seal() {
	s.Cash, s.Invested, s.Investments = 0, 0, 0
	for _, a := range s.Accounts {
		s.Cash += a.Paise
	}
	for _, h := range []Holding{s.Stocks, s.MF, s.Other} {
		s.Invested += h.Invested
		s.Investments += h.Value
	}
	s.NetWorth = s.Cash + s.Investments
}

func toPaise(rupees float64) int64 { return int64(math.Round(rupees * 100)) }

// Day formats t as its IST date.
func Day(t time.Time) string { return t.In(ist.Loc).Format("2006-01-02") }

// DaysBetween lists the IST dates from..to inclusive; empty when to is before from.
func DaysBetween(from, to string) []string {
	a, err1 := time.ParseInLocation("2006-01-02", from, ist.Loc)
	b, err2 := time.ParseInLocation("2006-01-02", to, ist.Loc)
	if err1 != nil || err2 != nil {
		return nil
	}
	var out []string
	for d := a; !d.After(b); d = d.AddDate(0, 0, 1) {
		out = append(out, d.Format("2006-01-02"))
	}
	return out
}

// Balances walks the days in order and returns each account's end-of-day balance: opening balance plus the net movement up to and including
// that day. deltas maps account -> day -> net movement (only transactions on or after the account's opening). An account does not appear
// on days before its opening day. Pure.
func Balances(days []string, accs []accounts.Account, deltas map[bson.ObjectID]map[string]int64) map[string][]AccountBal {
	return BalancesWithPre(days, accs, deltas, nil)
}

// BalancesWithPre is Balances that also looks back past an account's opening: pre is the movement from before the opening time (account ->
// day -> net). The opening balance already includes it, so the balance on an earlier day is the opening balance minus what moved after that
// day. The account shows from its first such movement; with none it still shows only from its opening day. Pure.
func BalancesWithPre(days []string, accs []accounts.Account, deltas, pre map[bson.ObjectID]map[string]int64) map[string][]AccountBal {
	out := make(map[string][]AccountBal, len(days))
	if len(days) == 0 {
		return out
	}
	for _, a := range accs {
		run := a.OpeningBalancePaise
		for d, v := range deltas[a.ID] { // movement before the first listed day
			if d < days[0] {
				run += v
			}
		}
		var preTotal, preRun int64 // all pre-opening movement, and the part up to the day being walked
		first := ""
		for d, v := range pre[a.ID] {
			preTotal += v
			if d < days[0] {
				preRun += v
			}
			if first == "" || d < first {
				first = d
			}
		}
		opened := Day(a.OpeningAt)
		for _, d := range days {
			run += deltas[a.ID][d]
			preRun += pre[a.ID][d]
			switch {
			case d >= opened:
				out[d] = append(out[d], AccountBal{ID: a.ID, Name: a.Name, Bank: a.Bank, Last4: a.Last4, Paise: run})
			case first != "" && d >= first:
				out[d] = append(out[d], AccountBal{ID: a.ID, Name: a.Name, Bank: a.Bank, Last4: a.Last4, Paise: a.OpeningBalancePaise - (preTotal - preRun)})
			}
		}
	}
	return out
}

// StocksAt is the cost of the lots bought on or before day. Pure.
func StocksAt(lots []stocks.Lot, day string) Holding {
	var h float64
	for _, l := range lots {
		if l.BuyDate <= day {
			h += l.Quantity * l.BuyPrice
		}
	}
	return Holding{Invested: toPaise(h), Value: toPaise(h)}
}

// StocksValuedAt is StocksAt with each lot at the last close on or before day (closes: symbol -> day -> price). A lot with no close
// within ten days is counted at cost, and priced is then false. priced is also false when no lot was held. Pure.
func StocksValuedAt(lots []stocks.Lot, day string, closes map[string]map[string]float64) (h Holding, priced bool) {
	var cost, value float64
	priced = true
	held := false
	for _, l := range lots {
		if l.BuyDate > day {
			continue
		}
		held = true
		c := l.Quantity * l.BuyPrice
		cost += c
		if p, ok := stocks.CloseOn(closes[l.Symbol], day); ok {
			value += l.Quantity * p
		} else {
			value += c
			priced = false
		}
	}
	return Holding{Invested: toPaise(cost), Value: toPaise(value)}, held && priced
}

// FundsAt is the cost of the funds held on day: joined on or before it (no join date counts as always held) and not yet exited. Pure.
func FundsAt(fs []funds.Fund, day string) Holding {
	var h float64
	for _, f := range fs {
		switch {
		case f.JoinedAt != "" && f.JoinedAt > day:
		case f.Exited() && (f.ExitedAt == "" || f.ExitedAt <= day):
		default:
			h += f.Invested
		}
	}
	return Holding{Invested: toPaise(h), Value: toPaise(h)}
}
