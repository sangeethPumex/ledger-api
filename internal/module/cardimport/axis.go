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

// Axis Bank Neo (RuPay) prints the rupee sign before every amount (when pdftotext is asked for UTF-8), no statement date, no
// period and no summary of purchases: only the opening balance, the total and minimum due, the limit and the full list of
// transactions, each marked Debit or Credit. So the totals come from the rows, and the statement is dated by its last row.
// Layout read so far: one Neo statement.
var (
	axisCard    = regexp.MustCompile(`Credit Card Number:\s*\d{4}X+(\d{4})`)
	axisDue     = regexp.MustCompile(`Payment Due Date\s+(\d{2} \w{3} '\d{2})`)
	axisTotal   = regexp.MustCompile(`Total Payment Due\s+₹?\s*(-?[\d,]+\.\d\d)`)
	axisMin     = regexp.MustCompile(`Minimum Payment Due\s+₹?\s*(-?[\d,]+\.\d\d)`)
	axisLimit   = regexp.MustCompile(`Credit Limit\s+₹?\s*([\d,]+\.\d\d)`)
	axisOpening = regexp.MustCompile(`Opening Balance\s+₹?\s*(-?[\d,]+\.\d\d)`)

	axisRow  = regexp.MustCompile(`^(\d{2} \w{3} '\d{2})\s*(.*)$`)
	axisTail = regexp.MustCompile(`^(.*?)\s*₹?\s*([\d,]+\.\d\d)\s+(Debit|Credit)$`)
	axisRef  = regexp.MustCompile(`\s*#\S+`)
	// Some statements print the year of a row's date on a line of its own: "22 Sep\n'26".
	axisSplitDate = regexp.MustCompile(`(?m)^(\d{2} [A-Z][a-z]{2})[ \t]*\n[ \t]*('\d{2})[ \t]*$`)
)

// axisAmount reads "1,234.50" or "-0.00" (the printed total is negative when the card is in credit) into paise.
func axisAmount(s string) (int64, error) {
	neg := strings.HasPrefix(s, "-")
	f, err := strconv.ParseFloat(strings.ReplaceAll(strings.TrimPrefix(s, "-"), ",", ""), 64)
	p := int64(f*100 + 0.5)
	if neg {
		p = -p
	}
	return p, err
}

func axisDay(s string) (time.Time, error) {
	d, err := time.Parse("02 Jan '06", s)
	return cards.Day(d.Year(), d.Month(), d.Day()), err
}

func parseAxis(text string) (*Parsed, error) {
	p := &Parsed{Bank: "Axis Bank"}
	var err error
	amount := func(re *regexp.Regexp, to *int64) {
		m := re.FindStringSubmatch(text)
		if m == nil {
			err = errors.Join(err, fmt.Errorf("%q not found", strings.SplitN(re.String(), `\`, 2)[0]))
			return
		}
		var e error
		*to, e = axisAmount(m[1])
		err = errors.Join(err, e)
	}
	amount(axisTotal, &p.TotalDue)
	amount(axisMin, &p.MinDue)
	amount(axisLimit, &p.Limit)
	amount(axisOpening, &p.Opening)
	due := axisDue.FindStringSubmatch(text)
	if due == nil {
		err = errors.Join(err, errors.New(`"Payment Due Date" not found`))
	} else {
		var e error
		p.Due, e = axisDay(due[1])
		err = errors.Join(err, e)
	}
	if err != nil {
		return nil, fmt.Errorf("the statement could not be read: %w", err)
	}
	p.MinDue = max(p.MinDue, 0) // "-0.00" when nothing is due
	if c := axisCard.FindStringSubmatch(text); c != nil {
		p.Last4 = c[1]
	}
	rows, err := axisRows(text)
	if err != nil {
		return nil, fmt.Errorf("the statement could not be read: %w", err)
	}
	p.Rows = rows
	for _, r := range rows {
		if r.Kind == "spend" {
			p.Spends += r.Paise
		} else {
			p.Repayments += r.Paise
		}
	}
	if got := p.Opening + p.Spends - p.Repayments; got != p.TotalDue {
		return nil, fmt.Errorf("the statement's figures do not add up (%d, not %d, in paise): it was not read correctly", got, p.TotalDue)
	}
	// No date is printed: the last transaction stands for the statement date, and the first for the start of the period.
	p.From, p.To = rows[0].Date, rows[0].Date
	for _, r := range rows {
		if r.Date.Before(p.From) {
			p.From = r.Date
		}
		if r.Date.After(p.To) {
			p.To = r.Date
		}
	}
	p.Date = p.To
	if !p.Due.After(p.Date) {
		return nil, errors.New("the due date is not after the last transaction: the statement was not read correctly")
	}
	return p, nil
}

// axisRows reads the transaction table: a row starts with its date, may wrap over several lines, and ends with "amount Debit|Credit".
func axisRows(text string) ([]Row, error) {
	_, after, ok := strings.Cut(text, "Debit/Credit\n")
	if !ok {
		return nil, errors.New("no transactions found")
	}
	after = axisSplitDate.ReplaceAllString(strings.ReplaceAll(after, "\f", "\n"), "$1 $2") // a page break glues "\f" to the next date
	var rows []Row
	var cur *Row
	var desc string
	for _, l := range strings.Split(after, "\n") {
		l = strings.TrimSpace(l)
		if strings.HasPrefix(l, "**End of Transaction") {
			break
		}
		if m := axisRow.FindStringSubmatch(l); m != nil {
			if cur != nil {
				return nil, errors.New("a transaction has no amount")
			}
			d, err := axisDay(m[1])
			if err != nil {
				return nil, err
			}
			cur, desc, l = &Row{Date: d}, "", m[2]
		} else if cur == nil || l == "" {
			continue
		}
		desc = strings.TrimSpace(desc + " " + l)
		t := axisTail.FindStringSubmatch(desc)
		if t == nil {
			continue
		}
		var err error
		if cur.Paise, err = axisAmount(t[2]); err != nil {
			return nil, err
		}
		cur.Vendor = axisVendor(t[1])
		switch {
		case t[3] == "Debit":
			cur.Kind = "spend"
		case strings.Contains(strings.ToUpper(t[1]), "PAYMENT") && !strings.HasPrefix(t[1], "UPI"): // "UPI PAYMENT RECEIVED" is a merchant's reversal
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
	return rows, nil
}

// axisVendor is the merchant out of "UPI/<merchant>/<merchant's handle>/<your handle>"; anything else is kept as printed, minus its reference.
func axisVendor(desc string) string {
	if parts := strings.Split(desc, "/"); len(parts) >= 3 && parts[0] == "UPI" {
		return strings.Join(strings.Fields(parts[1]), " ")
	}
	return strings.TrimSpace(axisRef.ReplaceAllString(desc, ""))
}
