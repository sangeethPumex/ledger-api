// Package amazonpay reads the "Your transactions" page of amazon.in/gp/payment/statement, printed to PDF from a browser.
// Only the Amazon Pay Later and UPI rows are kept: those are the ones that touch a bill or a bank account.
package amazonpay

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"ledger-backend/internal/ist"
)

// Row is one transaction. Credit marks the "+" rows (money added), which the page prints in green.
type Row struct {
	Date          time.Time
	Method, Title string // "Amazon Pay Later" or "UPI"; "Paid on Amazon", "Paid on Zomato APL", "Added Money"
	Paise         int64
	Credit        bool
	failed        bool
}

var (
	dateRe = regexp.MustCompile(`^\d{2} [A-Z][a-z]{2} \d{4}, \d{2}:\d{2} [AP]M$`)
	amtRe  = regexp.MustCompile(`^(\+\s*)?₹\s*([\d,]+(?:\.\d\d)?)$`) // the rupee sign is what tells an amount from a page number
)

type page struct {
	toks     []string // amounts, and "Failed" where a row's amount is struck through
	ents     []ent
	tailMeth string // the two lines after the page's last date: a row cut off by the page break has its method and title here
	tailName string
}

type ent struct {
	method, title string
	date          time.Time
	frag          bool // only a date: the rest of the row is on the previous page
}

// Parse reads the text `pdftotext -raw -enc UTF-8` gives for the page. That text lists each page's amounts apart from the
// rows, in the same order, so the two are paired by position and the counts must agree or nothing is returned.
// A row cut by a page break comes out in two ways: method and title on one page and the date on the next, or the whole
// row repeated at the top of the next page (that is where a failed payment's struck amount shows). Both are joined.
func Parse(text string) ([]Row, error) {
	var pages []page
	for _, pg := range strings.Split(strings.ReplaceAll(text, "\r", ""), "\f") {
		p, err := readPage(pg)
		if err != nil {
			return nil, err
		}
		pages = append(pages, p)
	}
	var all []Row
	for k, p := range pages {
		ents := p.ents
		if len(ents) > 0 && ents[0].frag {
			if k == 0 || !pages[k-1].hasTail() {
				return nil, fmt.Errorf("page %d starts with a date that belongs to no row", k+1)
			}
			all[len(all)-1].Date = ents[0].date
			ents = ents[1:]
		}
		if k+1 < len(pages) && len(pages[k+1].ents) > 0 && pages[k+1].ents[0].frag {
			ents = append(ents, ent{method: p.tailMeth, title: p.tailName})
		}
		if len(ents) != len(p.toks) {
			return nil, fmt.Errorf("page %d: %d rows but %d amounts, so they cannot be paired", k+1, len(ents), len(p.toks))
		}
		for j, e := range ents {
			if prev := len(all) - 1; j == 0 && prev >= 0 && e.method == all[prev].Method && e.title == all[prev].Title && e.date.Equal(all[prev].Date) {
				all[prev].failed = all[prev].failed || p.toks[j] == "Failed"
				continue
			}
			r := Row{Date: e.date, Method: e.method, Title: e.title}
			if p.toks[j] == "Failed" {
				r.failed = true
			} else {
				m := amtRe.FindStringSubmatch(p.toks[j])
				f, err := strconv.ParseFloat(strings.ReplaceAll(m[2], ",", ""), 64)
				if err != nil {
					return nil, err
				}
				r.Paise, r.Credit = int64(f*100+0.5), m[1] != ""
			}
			all = append(all, r)
		}
	}
	if len(all) == 0 {
		return nil, errors.New("no transactions found: extract the text with pdftotext -raw -enc UTF-8")
	}
	var rows []Row
	for _, r := range all {
		if r.Date.IsZero() {
			return nil, fmt.Errorf("a %q row has no date", r.Title)
		}
		if !r.failed && (r.Method == "Amazon Pay Later" || r.Method == "UPI") {
			rows = append(rows, r)
		}
	}
	return rows, nil
}

func (p page) hasTail() bool { return p.tailMeth != "" }

func isTok(l string) bool { return l == "Failed" || amtRe.MatchString(l) }

func readPage(text string) (page, error) {
	var lines []string
	for _, l := range strings.Split(text, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			lines = append(lines, l)
		}
	}
	var p page
	last := -1
	for i, l := range lines {
		switch {
		case dateRe.MatchString(l):
			d, err := time.ParseInLocation("02 Jan 2006, 03:04 PM", l, ist.Loc)
			if err != nil {
				return p, err
			}
			e := ent{date: d, frag: true}
			if i >= 2 && !isTok(lines[i-1]) {
				e = ent{date: d, method: lines[i-2], title: lines[i-1]}
			}
			p.ents, last = append(p.ents, e), i
		case isTok(l) && !(i > 0 && dateRe.MatchString(lines[i-1])): // an amount right after a date is the struck one of a failed row, already marked "Failed"
			p.toks = append(p.toks, l)
		}
	}
	if last >= 0 && last+2 < len(lines) {
		p.tailMeth, p.tailName = lines[last+1], lines[last+2]
	}
	return p, nil
}
