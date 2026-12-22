package cardimport

import (
	"errors"
	"strings"

	"ledger-backend/internal/module/amazonpay"
)

// parseAmazon reads the Amazon Pay "Your transactions" page. It has no bill, only a list: the Amazon Pay Later spends become the
// card's rows. UPI rows are left out because the bank's own SMS already record those payments.
func parseAmazon(text string) (*Parsed, error) {
	all, err := amazonpay.Parse(text)
	if err != nil {
		return nil, err
	}
	p := &Parsed{Bank: "Amazon Pay", NoBill: true}
	for _, r := range all {
		if r.Method != "Amazon Pay Later" || r.Credit {
			continue
		}
		p.Rows = append(p.Rows, Row{Date: r.Date, Vendor: strings.TrimSpace(strings.TrimPrefix(r.Title, "Paid on ")), Paise: r.Paise, Kind: "spend"})
		if p.From.IsZero() || r.Date.Before(p.From) {
			p.From = r.Date
		}
		if r.Date.After(p.Date) {
			p.Date = r.Date
		}
	}
	if len(p.Rows) == 0 {
		return nil, errors.New("no Amazon Pay Later transactions found in this page")
	}
	p.To = p.Date
	return p, nil
}
