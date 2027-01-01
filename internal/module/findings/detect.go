// Package findings looks through the user's money without being asked and keeps what it notices: issues, predictions,
// recommendations and questions. Code finds the facts and writes every figure; the model guesses categories, explains and briefs.
package findings

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"strings"
	"time"

	"ledger-backend/internal/ist"
	"ledger-backend/internal/module/copilot"
	"ledger-backend/internal/module/insights"
	"ledger-backend/internal/module/vendors"
)

// Action is what accepting a finding does. Kind: link_payee or create_mandate.
type Action struct {
	Kind        string   `json:"kind,omitempty"`
	Keys        []string `json:"keys,omitempty"`
	Name        string   `json:"name,omitempty"`
	VendorID    string   `json:"vendor_id,omitempty"`
	CategoryID  string   `json:"category_id,omitempty"`
	AmountPaise int64    `json:"amount_paise,omitempty"`
	Frequency   string   `json:"frequency,omitempty"`
	NextDue     string   `json:"next_due,omitempty"`
}

// Finding is one thing worth saying. Body holds the facts; AINote is the model's reading of them.
type Finding struct {
	ID         string    `json:"id" db:"id"`
	Kind       string    `json:"kind" db:"kind"`
	Type       string    `json:"type" db:"type"`
	Pages      []string  `json:"pages" db:"pages"`
	Title      string    `json:"title" db:"title"`
	Body       string    `json:"body" db:"body"`
	Tone       string    `json:"tone" db:"tone"`
	Href       string    `json:"href,omitempty" db:"href"`
	StakePaise int64     `json:"stake_paise" db:"stake_paise"`
	Action     Action    `json:"action" db:"action"`
	AINote     string    `json:"ai_note,omitempty" db:"ai_note"`
	Outcome    string    `json:"outcome,omitempty" db:"outcome"`
	CreatedAt  time.Time `json:"created_at" db:"created_at"`
}

// Pay is one payment going out.
type Pay struct {
	ID        string // the transaction
	Key, Name string
	Paise     int64
	At        time.Time
}

// CategoryMonth is a category's budget and this month's spending in it.
type CategoryMonth struct {
	CategoryID, Name string
	Limit, Spent     int64
	Payments         int
}

type Account struct {
	ID, Name string
	Paise    int64
}

type Owed struct {
	Person string
	Paise  int64
	Since  time.Time
}

// Input is everything the detectors read. Money is paise.
type Input struct {
	State     *copilot.State
	Recent    []Pay // last 14 days, oldest first
	Unknown   []vendors.Cluster
	Anomalies []insights.Anomaly
	Tracked   []string // names of the mandates and loans already recorded
	Budgets   []CategoryMonth
	Accounts  []Account
	Owed      []Owed
	LoanRate  float64 // highest yearly rate on an open loan, and its name
	LoanName  string
}

const (
	maxPayees   = 8
	dupWindow   = 10 * time.Minute
	dupMin      = 5_000     // ₹50: smaller repeats are tea and tickets
	owedAfter   = 30        // days
	idleMin     = 5_000_000 // ₹50,000
	highUse     = 0.5       // card utilisation
	highLoanPct = 14.0      // % a year
)

func id(parts ...string) string {
	h := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(h[:12])
}

func rs(p int64) string { return copilot.Rs(p) }

func day(t time.Time) string { return t.In(ist.Loc).Format("2 Jan") }

func times(n int64) string {
	if n == 1 {
		return "once"
	}
	return fmt.Sprintf("%d times", n)
}

// Detect works out every finding that holds right now, biggest money first. Pure.
func Detect(in Input) []Finding {
	st := in.State
	now := st.Now
	var out []Finding
	add := func(f Finding) { out = append(out, f) }

	// Payees the app cannot name.
	n := 0
	for _, c := range in.Unknown {
		if n == maxPayees {
			break
		}
		if len(c.Keys) == 0 || c.Keys[0] == "" || c.Name == "" || now.Sub(c.Last) > 90*24*time.Hour {
			continue
		}
		n++
		f := Finding{ID: id("unknown_payee", c.Keys[0]), Kind: "unknown_payee", Type: "question", Pages: []string{"transactions", "vendors"},
			Tone: "info", StakePaise: c.Paise, Href: "/vendors",
			Title:  "What is " + c.Name + "?",
			Body:   fmt.Sprintf("Paid %s, %s in all, last on %s. It has no saved vendor yet.", times(c.Count), rs(c.Paise), day(c.Last)),
			Action: Action{Kind: "link_payee", Keys: c.Keys, Name: c.Name}}
		if s := c.Suggest; s != nil {
			f.Title = "Is " + c.Name + " the same as " + s.Name + "?"
			f.Action.VendorID, f.Action.Name = s.VendorID.Hex(), s.Name
		}
		add(f)
	}

	// The same amount to the same payee twice within minutes.
	for i, p := range in.Recent {
		if p.Paise < dupMin {
			continue
		}
		for _, q := range in.Recent[:i] {
			if q.Key == p.Key && q.Paise == p.Paise && p.At.Sub(q.At) <= dupWindow {
				add(Finding{ID: id("duplicate", p.ID), Kind: "duplicate", Type: "issue", Pages: []string{"transactions"},
					Tone: "warn", StakePaise: p.Paise, Href: "/transactions",
					Title: "Charged twice by " + p.Name + "?",
					Body:  fmt.Sprintf("Two payments of %s, %d min apart, on %s. Check it was meant.", rs(p.Paise), int(p.At.Sub(q.At).Minutes()), day(p.At))})
				break
			}
		}
	}

	for _, a := range in.Anomalies {
		if a.Kind != "spike" {
			continue // an unknown payee is already asked about above
		}
		add(Finding{ID: id("spike", a.TxnID.Hex()), Kind: "spike", Type: "issue", Pages: []string{"transactions", "vendors"},
			Tone: "warn", StakePaise: a.Paise - a.UsualPaise, Href: "/transactions",
			Title: "Unusually large payment to " + a.Vendor,
			Body:  fmt.Sprintf("%s on %s. The usual there is %s.", rs(a.Paise), day(a.At), rs(a.UsualPaise))})
	}

	// Repeating charges: dearer, not tracked, or stopped.
	for _, r := range st.Recurring {
		tracked := slices.ContainsFunc(in.Tracked, func(t string) bool {
			a, b := vendors.Key(t), vendors.Key(r.Name)
			return a != "" && b != "" && (strings.Contains(a, b) || strings.Contains(b, a))
		})
		switch {
		case r.Status == "active" && r.LastPaise*10 > r.AmountPaise*11 && r.LastPaise-r.AmountPaise >= 2_000:
			add(Finding{ID: id("price_hike", vendors.Key(r.Name), r.LastAt.Format("2006-01")), Kind: "price_hike", Type: "issue", Pages: []string{"mandates", "transactions"},
				Tone: "warn", StakePaise: (r.LastPaise - r.AmountPaise) * 12, Href: "/transactions",
				Title: r.Name + " got dearer",
				Body:  fmt.Sprintf("The last charge was %s; it is usually %s.", rs(r.LastPaise), rs(r.AmountPaise))})
		case r.Status == "active" && r.Cadence != "weekly" && !tracked:
			add(Finding{ID: id("untracked_bill", vendors.Key(r.Name), r.Cadence), Kind: "untracked_bill", Type: "question", Pages: []string{"mandates"},
				Tone: "info", StakePaise: r.AmountPaise, Href: "/mandates",
				Title:  "Track " + r.Name + " as a mandate?",
				Body:   fmt.Sprintf("%s has been paid %s, about %s. Next expected %s.", rs(r.AmountPaise), times(int64(r.Count)), r.Cadence, day(r.NextAt)),
				Action: Action{Kind: "create_mandate", Name: r.Name, AmountPaise: r.AmountPaise, Frequency: r.Cadence, NextDue: ist.Midnight(r.NextAt).Format("2006-01-02")}})
		case r.Status == "lapsed" && now.Sub(r.LastAt) < 120*24*time.Hour:
			add(Finding{ID: id("stopped_charge", vendors.Key(r.Name), r.LastAt.Format("2006-01-02")), Kind: "stopped_charge", Type: "question", Pages: []string{"mandates"},
				Tone: "info", StakePaise: r.AmountPaise, Href: "/mandates",
				Title: "Did you cancel " + r.Name + "?",
				Body:  fmt.Sprintf("It was %s, %s, and nothing has been charged since %s. If it should still be paid, check it.", rs(r.AmountPaise), r.Cadence, day(r.LastAt))})
		}
	}

	// Where each budget is heading at this month's pace.
	local := now.In(ist.Loc)
	dom := local.Day()
	days := time.Date(local.Year(), local.Month()+1, 0, 0, 0, 0, 0, ist.Loc).Day()
	for _, b := range in.Budgets {
		// Two or fewer payments are rent-like: a straight line through them says nothing.
		if b.Limit <= 0 || b.Payments < 3 || dom < 5 {
			continue
		}
		proj := b.Spent * int64(days) / int64(dom)
		if proj*10 <= b.Limit*11 {
			continue
		}
		add(Finding{ID: forecastID(b.CategoryID, local), Kind: "budget_forecast", Type: "prediction", Pages: []string{"budgets"},
			Tone: "warn", StakePaise: proj - b.Limit, Href: "/budgets",
			Title:  b.Name + " is heading over budget",
			Body:   fmt.Sprintf("%s spent of %s. At this pace the month ends near %s.", rs(b.Spent), rs(b.Limit), rs(proj)),
			Action: Action{CategoryID: b.CategoryID, AmountPaise: proj}})
	}

	// Cash over the next 30 days: known money in and out, less a usual day's spending.
	week := st.WeekAhead(30)
	if week.LowestPaise < st.Buffer && st.AccountsTotal > 0 {
		low, _ := time.ParseInLocation("2006-01-02", week.LowestDate, ist.Loc)
		tone, title := "warn", "Cash will dip below your buffer"
		if week.LowestPaise < 0 {
			tone, title = "bad", "Cash may run out"
		}
		add(Finding{ID: id("cash_low", local.Format("2006-01")), Kind: "cash_low", Type: "prediction", Pages: []string{"accounts", "cards", "personal-finance"},
			Tone: tone, StakePaise: st.Buffer - week.LowestPaise, Href: "/copilot", Title: title,
			Body: fmt.Sprintf("Projected to reach %s around %s, counting known bills and your usual daily spending. Your buffer is %s.", rs(week.LowestPaise), day(low), rs(st.Buffer))})
	}

	for i := range st.Cards {
		c := &st.Cards[i]
		if s := c.Statement; s != nil && s.UnpaidPaise > st.Cash && st.AccountsTotal > 0 {
			add(Finding{ID: id("card_cover", c.ID.Hex(), s.DueDate), Kind: "card_cover", Type: "issue", Pages: []string{"cards"},
				Tone: "bad", StakePaise: s.UnpaidPaise - st.Cash, Href: "/cards",
				Title: "Not enough cash for the " + c.Name + " bill",
				Body:  fmt.Sprintf("%s is still unpaid and your accounts hold %s.", rs(s.UnpaidPaise), rs(st.Cash))})
		}
		if c.Utilisation != nil && *c.Utilisation >= highUse && c.SharedWithName == "" {
			add(Finding{ID: id("card_use", c.ID.Hex(), local.Format("2006-01")), Kind: "card_use", Type: "recommendation", Pages: []string{"cards"},
				Tone: "warn", Href: "/cards",
				Title: fmt.Sprintf("%s is %d%% used", c.Name, int(*c.Utilisation*100)),
				Body:  "High use of a card's limit can weigh on your credit score. Paying part of it before the statement date lowers what gets reported."})
		}
	}

	for _, a := range in.Accounts {
		if a.Paise < 0 {
			add(Finding{ID: id("negative_balance", a.ID), Kind: "negative_balance", Type: "issue", Pages: []string{"accounts"},
				Tone: "bad", StakePaise: -a.Paise, Href: "/accounts/" + a.ID,
				Title: a.Name + " shows a negative balance",
				Body:  fmt.Sprintf("It reads %s. A credit is probably missing, or the opening balance is wrong.", rs(a.Paise))})
		}
	}

	for _, o := range in.Owed {
		if age := int(ist.Midnight(now).Sub(ist.Midnight(o.Since)).Hours() / 24); age >= owedAfter && o.Paise > 0 {
			add(Finding{ID: id("owed_old", o.Person, o.Since.Format("2006-01-02")), Kind: "owed_old", Type: "recommendation", Pages: []string{"owed"},
				Tone: "info", StakePaise: o.Paise, Href: "/owed",
				Title: "Remind " + o.Person,
				Body:  fmt.Sprintf("%s has been outstanding for %d days.", rs(o.Paise), age)})
		}
	}

	if st.Salary > 0 && st.EmiMonthly*10 > st.Salary*4 {
		add(Finding{ID: id("emi_load", local.Format("2006-01")), Kind: "emi_load", Type: "recommendation", Pages: []string{"emis"},
			Tone: "warn", StakePaise: st.EmiMonthly, Href: "/emis",
			Title: fmt.Sprintf("EMIs take %d%% of your salary", st.EmiMonthly*100/st.Salary),
			Body:  fmt.Sprintf("%s a month of %s. Avoid a new EMI until this is lower.", rs(st.EmiMonthly), rs(st.Salary))})
	}

	// Money sitting idle: what is left after the buffer, 60 days of known bills and 60 days of usual spending.
	var bills int64
	for _, e := range st.Events(60) {
		if e.Paise < 0 {
			bills -= e.Paise
		}
	}
	idle := st.Cash - st.Buffer - bills - 60*st.PaceDaily()
	enough := st.Salary > 0 && len(st.Days) >= 30 // with less history the spending side is a guess
	if enough && idle >= max(idleMin, st.Salary) {
		if in.LoanName != "" && in.LoanRate >= highLoanPct {
			add(Finding{ID: id("prepay", in.LoanName, local.Format("2006-01")), Kind: "prepay", Type: "recommendation", Pages: []string{"emis", "accounts"},
				Tone: "good", StakePaise: idle, Href: "/emis",
				Title: "Consider prepaying " + in.LoanName,
				Body:  fmt.Sprintf("About %s is spare after your buffer and 60 days of bills and spending, and this loan charges %.4g%% a year. Check for a prepayment fee first.", rs(idle), in.LoanRate)})
		} else {
			add(Finding{ID: id("idle_cash", local.Format("2006-01")), Kind: "idle_cash", Type: "recommendation", Pages: []string{"accounts", "portfolio"},
				Tone: "good", StakePaise: idle, Href: "/portfolio",
				Title: "Money is sitting idle",
				Body:  fmt.Sprintf("About %s is spare after your buffer and 60 days of bills and spending. It could earn more in a deposit or liquid fund.", rs(idle))})
		}
	}

	slices.SortStableFunc(out, func(a, b Finding) int { return int(min(max(b.StakePaise-a.StakePaise, -1), 1)) })
	return out
}

func forecastID(category string, month time.Time) string {
	return id("budget_forecast", category, month.In(ist.Loc).Format("2006-01"))
}
