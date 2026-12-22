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

// HDFC prints the rupee sign as "C", groups digits the Indian way (1,38,000) and rounds the total due to the rupee.
const rs = `C\s?([\d,]+(?:\.\d\d)?)`

var (
	hdfcTotal   = regexp.MustCompile(`TOTAL AMOUNT DUE\s+` + rs)
	hdfcMin     = regexp.MustCompile(`MINIMUM DUE\s+` + rs)
	hdfcDue     = regexp.MustCompile(`DUE DATE\s+(\d{2} \w{3}, \d{4}|Nil)`)                                // "Nil" when nothing is due
	hdfcPeriod  = regexp.MustCompile(`(\d{2} \w{3}, \d{4})\s+(\d{2} \w{3}, \d{4}) - (\d{2} \w{3}, \d{4})`) // statement date, then the billing period
	hdfcCard    = regexp.MustCompile(`\b\d{6,8}X{4}(\d{4})\b`)
	hdfcLimit   = regexp.MustCompile(`AVAILABLE CASH LIMIT\s+` + rs)
	hdfcFigures = regexp.MustCompile(`FINANCE CHARGES\s+` + rs + `\s+` + rs + `\s+` + rs + `\s+` + rs) // previous dues, payments, purchases, finance charges

	hdfcRow  = regexp.MustCompile(`^(\d{2}/\d{2}/\d{4})\s*\|\s*\d{2}:\d{2}\s*(.*)$`)
	hdfcTail = regexp.MustCompile(`^(.*?)\s*(\+\s+)?` + rs + `\s*l?$`) // "+" right before the amount marks a credit; "+ 44" earlier is reward points
	hdfcRef  = regexp.MustCompile(`\s*\(Ref#[^)]*\)`)
	hdfcPts  = regexp.MustCompile(`\s+\+\s*\d+$`)
)

func hdfcAmount(s string) (int64, error) {
	f, err := strconv.ParseFloat(strings.ReplaceAll(s, ",", ""), 64)
	return int64(f*100 + 0.5), err
}

func hdfcDay(s string) (time.Time, error) {
	d, err := time.Parse("02 Jan, 2006", s)
	return cards.Day(d.Year(), d.Month(), d.Day()), err
}

func parseHDFC(text string) (*Parsed, error) {
	p := &Parsed{Bank: "HDFC Bank"}
	m := hdfcPeriod.FindStringSubmatch(text)
	f := hdfcFigures.FindStringSubmatch(text)
	due, mn, tot, lim := hdfcDue.FindStringSubmatch(text), hdfcMin.FindStringSubmatch(text), hdfcTotal.FindStringSubmatch(text), hdfcLimit.FindStringSubmatch(text)
	if m == nil || f == nil || due == nil || mn == nil || tot == nil || lim == nil {
		return nil, errors.New("the statement could not be read: a figure is missing")
	}
	var err error
	nil0 := due[1] == "Nil" // nothing is due, so there is no due date: it is set to the statement date
	if nil0 {
		due[1] = m[1]
	}
	for _, d := range []struct {
		to  *time.Time
		src string
	}{{&p.Date, m[1]}, {&p.From, m[2]}, {&p.To, m[3]}, {&p.Due, due[1]}} {
		if *d.to, err = hdfcDay(d.src); err != nil {
			return nil, fmt.Errorf("the statement could not be read: bad date %q", d.src)
		}
	}
	for _, a := range []struct {
		to  *int64
		src string
	}{{&p.TotalDue, tot[1]}, {&p.MinDue, mn[1]}, {&p.Limit, lim[1]}, {&p.Opening, f[1]}, {&p.Repayments, f[2]}, {&p.Spends, f[3]}, {&p.Interest, f[4]}} {
		if *a.to, err = hdfcAmount(a.src); err != nil {
			return nil, fmt.Errorf("the statement could not be read: bad amount %q", a.src)
		}
	}
	if c := hdfcCard.FindStringSubmatch(text); c != nil {
		p.Last4 = c[1]
	}
	// HDFC rounds the total due to the rupee, so the sum may differ by up to 50 paise.
	if got := p.Opening + p.Spends + p.Interest - p.Repayments; got-p.TotalDue > 99 || p.TotalDue-got > 99 {
		return nil, fmt.Errorf("the statement's figures do not add up (%d, not %d, in paise): it was not read correctly", got, p.TotalDue)
	}
	if nil0 && p.TotalDue != 0 {
		return nil, errors.New("the statement has no due date but an amount due: it was not read correctly")
	}
	if !nil0 && !p.Due.After(p.Date) {
		return nil, errors.New("the due date is not after the statement date: the statement was not read correctly")
	}
	var e error
	if p.Rows, e = hdfcRows(text, p); e != nil {
		p.Rows, p.RowsError = nil, e.Error()
	}
	return p, nil
}

// hdfcRows reads the domestic and international transactions. A row starts with "dd/mm/yyyy | hh:mm" and ends with its amount, and its
// description may wrap over several lines. A "+" before the amount is a credit: a payment when it says so, else a refund.
func hdfcRows(text string, p *Parsed) ([]Row, error) {
	var rows []Row
	var cur *Row
	var desc string
	for _, l := range strings.Split(text, "\n") {
		l = strings.TrimSpace(l)
		if m := hdfcRow.FindStringSubmatch(l); m != nil {
			if cur != nil {
				return nil, errors.New("a transaction has no amount")
			}
			d, err := time.Parse("02/01/2006", m[1])
			if err != nil {
				return nil, err
			}
			cur, desc, l = &Row{Date: cards.Day(d.Year(), d.Month(), d.Day())}, "", m[2]
		} else if cur == nil || strings.HasPrefix(l, "Page ") {
			continue
		}
		desc = strings.TrimSpace(desc + " " + l)
		t := hdfcTail.FindStringSubmatch(desc)
		if t == nil {
			continue
		}
		var err error
		if cur.Paise, err = hdfcAmount(t[3]); err != nil {
			return nil, err
		}
		cur.Vendor = strings.TrimSpace(hdfcPts.ReplaceAllString(hdfcRef.ReplaceAllString(t[1], ""), ""))
		switch {
		case t[2] == "":
			cur.Kind = "spend"
		case strings.Contains(strings.ToUpper(cur.Vendor), "PAYMENT"):
			cur.Kind = "payment"
		default:
			cur.Kind = "refund"
		}
		rows, cur = append(rows, *cur), nil
	}
	if cur != nil {
		return nil, errors.New("a transaction has no amount")
	}
	if len(rows) == 0 {
		return nil, errors.New("no transactions found")
	}
	var spent, credited int64
	for _, r := range rows {
		if r.Kind == "spend" {
			spent += r.Paise
		} else {
			credited += r.Paise
		}
	}
	if spent != p.Spends+p.Interest || credited != p.Repayments {
		return nil, errors.New("the rows do not add up to the statement's totals")
	}
	return rows, nil
}
