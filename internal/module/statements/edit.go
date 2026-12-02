package statements

import (
	"strings"
	"time"

	"ledger-backend/internal/ist"
)

// Edit is the person's correction to one previewed row, keyed by the row's id. Empty fields keep what was read.
type Edit struct {
	Skip      bool   `json:"skip"`
	Date      string `json:"date"`
	Name      string `json:"name"`
	Type      string `json:"type"`
	Direction string `json:"direction"`
	Paise     int64  `json:"paise"`
	VendorID  string `json:"vendor_id"` // a vendor from the app's list, chosen by hand
}

var editTypes = map[string]bool{"expense": true, "income": true, "transfer": true, "card_bill_payment": true, "refund": true, "atm": true, "emi": true}

// apply returns the row with the edit laid over it, or an error the person can fix.
func (e Edit) apply(r Row) (Row, error) {
	if e.Date != "" {
		d, err := time.ParseInLocation("2006-01-02", e.Date, ist.Loc)
		if err != nil || d.After(time.Now().Add(24*time.Hour)) {
			return r, ErrInput("a corrected date is not valid: " + e.Date)
		}
		r.Date = d
	}
	if e.Paise != 0 {
		if e.Paise < 0 || e.Paise > maxPaise {
			return r, ErrInput("a corrected amount is out of range")
		}
		r.Paise = e.Paise
	}
	switch e.Direction {
	case "":
	case "credit", "debit":
		r.Credit = e.Direction == "credit"
	default:
		return r, ErrInput("a corrected direction must be credit or debit")
	}
	if e.Type != "" {
		if !editTypes[e.Type] {
			return r, ErrInput("a corrected type is not valid: " + e.Type)
		}
		r.Type = e.Type
	}
	if n := strings.TrimSpace(e.Name); n != "" {
		r.Name = n
	}
	return r, nil
}
