// Package cardimport reads a credit card statement PDF and records it: the bill itself (its total due anchors the card's outstanding)
// and the transactions the SMS pipeline missed. Layouts read so far: Federal Bank One (parse.go), HDFC Bank (hdfc.go) and Axis Bank Neo (axis.go).
package cardimport

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"ledger-backend/internal/module/cards"
)

// Row is one line of the transaction history. Kind is spend, refund or payment.
type Row struct {
	Date     time.Time
	Vendor   string
	Category string
	Paise    int64
	Kind     string
}

// Parsed is a statement as printed. Money is paise.
type Parsed struct {
	Bank                                               string
	Last4                                              string
	From, To, Date, Due                                time.Time
	Limit, TotalDue, MinDue, Opening, Spends, Interest int64
	Fees, Repayments, EMI, Points                      int64
	Rows                                               []Row
	NoBill                                             bool   // a list of transactions only (Amazon Pay): there is no bill to keep
	RowsError                                          string // why Rows cannot be trusted; the bill itself is still good
}

// Bill is what is kept of the statement.
func (p *Parsed) Bill() cards.Bill {
	return cards.Bill{From: p.From, To: p.To, Date: p.Date, Due: p.Due, TotalDue: p.TotalDue, MinDue: p.MinDue, Opening: p.Opening,
		Spends: p.Spends, Charges: p.Interest + p.Fees, Credits: p.Repayments + p.EMI + p.Points}
}

const amt = `([\d,]+\.\d\d)`

var (
	period    = regexp.MustCompile(`Federal Bank One Credit Card Statement \((\d{2} \w{3} \d{4}) - (\d{2} \w{3} \d{4})\)`)
	cardNo    = regexp.MustCompile(`One Credit Card Number\s+[\dX]{4}-[\dX]{4}-[\dX]{4}-(\d{4})`)
	stmtDate  = regexp.MustCompile(`Statement Date\s+(\d{2} \w{3} \d{4})`)
	dueDateRe = regexp.MustCompile(`Payment Due Date\s+(\d{2} \w{3} \d{4})`)
	limitRe   = regexp.MustCompile(`Credit Limit\s+` + amt)
	totalRe   = regexp.MustCompile(`Total Amount Due\s+` + amt)
	minRe     = regexp.MustCompile(`Minimum Amount Due\s+` + amt)
	openRe    = regexp.MustCompile(`Opening Balance \(as on [^)]*\)\s+` + amt)
	spendRe   = regexp.MustCompile(`Spends \([^)]*\)\s+\+\s+` + amt)
	intRe     = regexp.MustCompile(`Interest Charges \([^)]*\)\s+\+\s+` + amt)
	feeRe     = regexp.MustCompile(`Fees & Charges \([^)]*\)\s+\+\s+` + amt)
	repayRe   = regexp.MustCompile(`Repayments & Refunds\s+-\s+` + amt)
	emiRe     = regexp.MustCompile(`New EMI\s+-\s+` + amt)
	pointsRe  = regexp.MustCompile(`Paid via points\s+-\s+` + amt)

	rowRe      = regexp.MustCompile(`^(\d{2}) (Jan|Feb|Mar|Apr|May|Jun|Jul|Aug|Sep|Oct|Nov|Dec) ([A-Za-z].*)$`) // a year after the month means a header date, not a row
	amountOnly = regexp.MustCompile(`^` + amt + `$`)
	pointsTail = regexp.MustCompile(`\s+\d+\.\d\d$`)
	typeToken  = regexp.MustCompile(`\s(?:TOKEN_[A-Z]+|POS|ECOM|ATM|NFC|MOTO|QR)(?:\s.*)?$`)
)

// categories are the labels the statement prints beside a merchant, longest first so "Food & Dining" is not cut at "Dining".
var categories = []string{"Bills & Utilities", "Food & Dining", "Entertainment", "Electronics", "Repayments", "Groceries", "Insurance", "Education",
	"Utilities", "Shopping", "Services", "Travel", "Health", "Dining", "Fuel", "Bills", "Rent", "Fees", "Food", "Others"}

func rupees(re *regexp.Regexp, text string) (int64, error) {
	m := re.FindStringSubmatch(text)
	if m == nil {
		return 0, fmt.Errorf("%q not found", strings.SplitN(re.String(), `\`, 2)[0])
	}
	f, err := strconv.ParseFloat(strings.ReplaceAll(m[1], ",", ""), 64)
	return int64(f*100 + 0.5), err
}

func day(re *regexp.Regexp, text string) (time.Time, error) {
	m := re.FindStringSubmatch(text)
	if m == nil {
		return time.Time{}, fmt.Errorf("%q not found", strings.SplitN(re.String(), `\`, 2)[0])
	}
	d, err := time.Parse("02 Jan 2006", m[1])
	if err != nil {
		return d, err
	}
	return cards.Day(d.Year(), d.Month(), d.Day()), nil
}

// Parse reads the text pdftotext -raw gives for the statement. The printed figures must add up, or nothing is returned.
func Parse(text string) (*Parsed, error) {
	text = strings.ReplaceAll(text, "\r", "")
	switch {
	case strings.Contains(text, "amazon.in/gp/payment/statement"):
		return parseAmazon(text)
	case strings.Contains(text, "Federal Bank One Credit Card Statement"):
		return parseOneCard(text)
	case strings.Contains(text, "HDFC Bank Credit Cards"):
		return parseHDFC(text)
	case strings.Contains(text, "Selected Statement Month") && strings.Contains(text, "Transaction Summary"):
		return parseAxis(text)
	}
	return nil, errors.New("this statement cannot be read: only Federal Bank One, HDFC Bank and Axis Bank Neo credit card statements and the Amazon Pay transactions page are supported")
}

func parseOneCard(text string) (*Parsed, error) {
	p := &Parsed{Bank: "Federal Bank"}
	var err error
	step := func(e error) {
		if err == nil {
			err = e
		}
	}
	var e error
	p.From, e = day(period, text)
	step(e)
	if m := period.FindStringSubmatch(text); m != nil {
		d, e := time.Parse("02 Jan 2006", m[2])
		step(e)
		p.To = cards.Day(d.Year(), d.Month(), d.Day())
	}
	p.Date, e = day(stmtDate, text)
	step(e)
	p.Due, e = day(dueDateRe, text)
	step(e)
	for _, f := range []struct {
		to *int64
		re *regexp.Regexp
	}{{&p.TotalDue, totalRe}, {&p.MinDue, minRe}, {&p.Opening, openRe}, {&p.Spends, spendRe}, {&p.Interest, intRe},
		{&p.Fees, feeRe}, {&p.Repayments, repayRe}, {&p.EMI, emiRe}, {&p.Points, pointsRe}} {
		*f.to, e = rupees(f.re, text)
		step(e)
	}
	if err != nil {
		return nil, fmt.Errorf("the statement could not be read: %w", err)
	}
	p.Limit, _ = rupees(limitRe, text) // some statements (June 2026) do not print the limit; 0 leaves the card's own limit alone
	if m := cardNo.FindStringSubmatch(text); m != nil {
		p.Last4 = m[1]
	}
	if got := p.Opening + p.Spends + p.Interest + p.Fees - p.Repayments - p.EMI - p.Points; got != p.TotalDue {
		return nil, fmt.Errorf("the statement's figures do not add up (%d, not %d, in paise): it was not read correctly", got, p.TotalDue)
	}
	if !p.Due.After(p.Date) {
		return nil, errors.New("the due date is not after the statement date: the statement was not read correctly")
	}
	if p.Rows, e = readRows(text, p); e != nil {
		p.Rows, p.RowsError = nil, e.Error()
	}
	return p, nil
}

// readRows pairs each page's rows with its amounts and decides which are spends, refunds and payments.
// pdftotext -raw lists a page's amounts bottom row first, away from their rows, and the text does not say a credit from a debit:
// payments carry the "Repayments" label, and the refunds are the rows that add up to what is left of the printed credit total.
func readRows(text string, p *Parsed) ([]Row, error) {
	var rows []Row
	for _, page := range strings.Split(text, "\f") {
		var lines, amts []string
		for _, l := range strings.Split(page, "\n") {
			l = strings.TrimSpace(l)
			switch {
			case rowRe.MatchString(l):
				lines = append(lines, l)
			case amountOnly.MatchString(l):
				amts = append(amts, l)
			}
		}
		if len(lines) == 0 {
			continue
		}
		if len(amts) < len(lines) {
			return nil, errors.New("rows and amounts could not be paired")
		}
		amts = amts[len(amts)-len(lines):] // any extra lone amounts are summary figures printed above the table
		for i, l := range lines {
			r, err := readRow(l, p.From)
			if err != nil {
				return nil, err
			}
			if r.Paise, err = rupees(amountOnly, amts[len(amts)-1-i]); err != nil {
				return nil, err
			}
			rows = append(rows, r)
		}
	}
	if len(rows) == 0 {
		return nil, errors.New("no transactions found")
	}
	return rows, classify(rows, p)
}

func readRow(line string, from time.Time) (Row, error) {
	m := rowRe.FindStringSubmatch(line)
	d, err := time.Parse("02 Jan 2006", m[1]+" "+m[2]+" "+strconv.Itoa(from.Year()))
	if err != nil {
		return Row{}, err
	}
	date := cards.Day(d.Year(), d.Month(), d.Day())
	if date.Before(from) {
		date = date.AddDate(1, 0, 0) // the statement crosses New Year
	}
	rest := pointsTail.ReplaceAllString(m[3], "")
	if t := typeToken.FindStringIndex(" " + rest); t != nil {
		rest = rest[:max(t[0]-1, 0)]
	}
	rest = strings.TrimSpace(rest)
	r := Row{Date: date, Vendor: rest}
	for _, c := range categories {
		if len(rest) > len(c) && strings.EqualFold(rest[len(rest)-len(c):], c) && rest[len(rest)-len(c)-1] == ' ' {
			r.Vendor, r.Category = strings.TrimSpace(rest[:len(rest)-len(c)]), c
			break
		}
	}
	return r, nil
}

// classify sets each row's Kind so the rows add up to the printed totals, or says why they cannot.
func classify(rows []Row, p *Parsed) error {
	var paid int64
	var rest []int
	for i := range rows {
		if rows[i].Category == "Repayments" {
			rows[i].Kind = "payment"
			paid += rows[i].Paise
		} else {
			rest = append(rest, i)
		}
	}
	refunds := p.Repayments + p.EMI + p.Points - paid
	if refunds < 0 {
		return errors.New("the payments listed are more than the statement's repayments")
	}
	picked, err := subset(rest, rows, refunds)
	if err != nil {
		return err
	}
	var spent int64
	for j, i := range rest {
		if picked[j] {
			rows[i].Kind = "refund"
		} else {
			rows[i].Kind, spent = "spend", spent+rows[i].Paise
		}
	}
	if spent != p.Spends+p.Interest+p.Fees {
		return errors.New("the rows do not add up to the statement's spends")
	}
	return nil
}

// subset picks, among the rows at idx, those whose amounts add up to target. The pick must be the only one, or a refund could be taken for a spend.
func subset(idx []int, rows []Row, target int64) ([]bool, error) {
	picked := make([]bool, len(idx))
	if target == 0 {
		return picked, nil
	}
	if len(idx) > 40 {
		return nil, errors.New("too many rows to tell refunds from spends")
	}
	type key struct {
		i int
		t int64
	}
	memo := map[key]int{}
	var ways func(i int, t int64) int // how many ways, counted up to 2
	ways = func(i int, t int64) int {
		switch {
		case t == 0:
			return 1
		case t < 0 || i == len(idx):
			return 0
		}
		if v, ok := memo[key{i, t}]; ok {
			return v
		}
		v := min(ways(i+1, t)+ways(i+1, t-rows[idx[i]].Paise), 2)
		memo[key{i, t}] = v
		return v
	}
	if n := ways(0, target); n != 1 {
		if n == 0 {
			return nil, errors.New("no rows add up to the statement's refunds")
		}
		return nil, errors.New("more than one set of rows could be the refunds")
	}
	for i, t := 0, target; i < len(idx) && t > 0; i++ {
		if ways(i+1, t-rows[idx[i]].Paise) == 1 {
			picked[i], t = true, t-rows[idx[i]].Paise
		}
	}
	return picked, nil
}
