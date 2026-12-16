package transactions

import (
	"fmt"
	"ledger-backend/internal/db"
	"math"
	"net/url"
	"strconv"
	"strings"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
)

// Filter narrows the transaction list. Zero values mean "any".
type Filter struct {
	NeedsReview *bool
	AccountID   *bson.ObjectID
	CardID      *bson.ObjectID // spends made with this credit card
	CategoryID  *bson.ObjectID
	VendorID    *bson.ObjectID
	// VendorKeys picks payments with no vendor whose payee has one of these keys (see ledger.vendor_key), as the Vendors page groups them.
	VendorKeys  []string
	Q           string    // text found in the vendor or UPI id, any case
	Type        string    // one of validTypes
	Direction   string    // debit | credit
	From, To    time.Time // IST days, To inclusive; zero when unset
	MinPaise    int64
	MaxPaise    int64 // 0 = no cap
	Owed        bool  // only payments someone owes back
	HasLocation bool  // only payments with a place
	// Status picks what needs attention: "review" (new vendor, not confirmed), "uncategorised" (no category yet) or "attention" (either).
	Status string
	Limit  int64
	Skip   int64
	// Sort is an ORDER BY list that overrides the default newest-first order; empty keeps it. Never take it from a client unchecked.
	Sort string
}

func (f Filter) order() string {
	if f.Sort != "" {
		return f.Sort
	}
	return "received_at DESC, occurred_at DESC, id DESC"
}

// Where is the SQL condition for f over ledger.transactions as userID, and its arguments. Pure.
func (f Filter) Where(userID int64) (string, []any) {
	conds, args := []string{"user_id = $1"}, []any{userID}
	add := func(cond string, v any) {
		args = append(args, v)
		conds = append(conds, fmt.Sprintf(cond, len(args)))
	}
	if f.NeedsReview != nil {
		add("needs_review = $%d", *f.NeedsReview)
	}
	if f.AccountID != nil {
		add("account_id = $%d", *f.AccountID)
	}
	if f.CardID != nil {
		add("card_id = $%d", *f.CardID)
	}
	if f.CategoryID != nil {
		add("category_id = $%d", *f.CategoryID)
	}
	if f.VendorID != nil {
		add("vendor_id = $%d", *f.VendorID)
	}
	if len(f.VendorKeys) > 0 {
		add("vendor_id IS NULL AND type NOT IN ('transfer', 'card_bill_payment') AND ledger.vendor_key(raw_vendor, upi_id) = ANY($%d)", f.VendorKeys)
	}
	if f.Q != "" {
		// Also the saved vendor's name: "Swiggy Instamart" is what you remember, the bank printed something else.
		add("(raw_vendor ILIKE $%[1]d OR upi_id ILIKE $%[1]d OR EXISTS (SELECT 1 FROM ledger.vendors v WHERE v.user_id = t.user_id AND v.id = t.vendor_id AND v.name ILIKE $%[1]d))", db.Like(f.Q))
	}
	if f.Type != "" {
		add("type = $%d", f.Type)
	}
	if f.Direction != "" {
		add("direction = $%d", f.Direction)
	}
	if !f.From.IsZero() {
		add("received_at >= $%d", f.From.UTC())
	}
	if !f.To.IsZero() {
		add("received_at < $%d", f.To.AddDate(0, 0, 1).UTC())
	}
	if f.MinPaise > 0 {
		add("amount_paise >= $%d", f.MinPaise)
	}
	if f.MaxPaise > 0 {
		add("amount_paise <= $%d", f.MaxPaise)
	}
	if f.Owed {
		conds = append(conds, "owed_paise > 0")
	}
	if f.HasLocation {
		conds = append(conds, "(lat IS NOT NULL OR EXISTS (SELECT 1 FROM ledger.vendors v WHERE v.user_id = t.user_id AND v.id = t.vendor_id AND v.lat IS NOT NULL))")
	}
	switch f.Status {
	case "review":
		conds = append(conds, "needs_review")
	case "uncategorised":
		conds = append(conds, "category_id IS NULL")
	case "attention":
		conds = append(conds, "(needs_review OR category_id IS NULL)")
	}
	return strings.Join(conds, " AND "), args
}

// ParseFilter reads the list's query string; msg is non-empty (and safe to show) when a value is bad.
func ParseFilter(v url.Values) (f Filter, msg string) {
	f.Limit = 50
	if s := v.Get("needs_review"); s != "" {
		b, err := strconv.ParseBool(s)
		if err != nil {
			return f, "needs_review must be true or false"
		}
		f.NeedsReview = &b
	}
	if s := v.Get("limit"); s != "" {
		n, err := strconv.ParseInt(s, 10, 64)
		if err != nil || n < 1 || n > 1000 {
			return f, "limit must be 1-1000"
		}
		f.Limit = n
	}
	for name, dst := range map[string]**bson.ObjectID{"account_id": &f.AccountID, "card_id": &f.CardID, "category_id": &f.CategoryID, "vendor_id": &f.VendorID} {
		if s := v.Get(name); s != "" {
			id, err := bson.ObjectIDFromHex(s)
			if err != nil {
				return f, name + " is not a valid id"
			}
			*dst = &id
		}
	}
	if s := v.Get("vendor_keys"); s != "" {
		if f.VendorKeys = strings.Split(s, ","); len(f.VendorKeys) > 50 {
			return f, "vendor_keys takes at most 50 keys"
		}
		for i, k := range f.VendorKeys {
			if k == "-" { // payments with no payee name at all
				f.VendorKeys[i] = ""
			}
		}
	}
	if f.Q = v.Get("q"); len(f.Q) > 100 {
		return f, "q is too long"
	}
	if f.Type = v.Get("type"); f.Type != "" && !validTypes[f.Type] {
		return f, "type is not a known transaction type"
	}
	if f.Direction = v.Get("direction"); f.Direction != "" && f.Direction != "debit" && f.Direction != "credit" {
		return f, "direction must be debit or credit"
	}
	for name, dst := range map[string]*time.Time{"from": &f.From, "to": &f.To} {
		if s := v.Get(name); s != "" {
			t, err := time.ParseInLocation("2006-01-02", s, ist)
			if err != nil {
				return f, name + " must be a date like 2026-12-31"
			}
			*dst = t
		}
	}
	for name, dst := range map[string]*int64{"min": &f.MinPaise, "max": &f.MaxPaise} { // rupees in the URL
		if s := v.Get(name); s != "" {
			r, err := strconv.ParseFloat(s, 64)
			if err != nil || r < 0 || r > maxPaise/100 {
				return f, name + " must be an amount in rupees"
			}
			*dst = int64(math.Round(r * 100))
		}
	}
	f.Owed = v.Get("owed") == "true"
	f.HasLocation = v.Get("has_location") == "true"
	if f.Status = v.Get("status"); f.Status != "" && f.Status != "review" && f.Status != "uncategorised" && f.Status != "attention" {
		return f, "status must be review, uncategorised or attention"
	}
	return f, ""
}
