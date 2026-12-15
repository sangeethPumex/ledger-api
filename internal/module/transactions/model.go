package transactions

import (
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
)

const Collection = "transactions"

var validTypes = map[string]bool{
	"expense": true, "income": true, "transfer": true, "card_bill_payment": true,
	"refund": true, "atm": true, "emi": true,
}

// maxPaise is a sanity cap (10 crore rupees); anything above is a bad extraction.
const maxPaise = 10_000_000_000

// Split is one category's share of a payment.
type Split struct {
	CategoryID bson.ObjectID `json:"category_id" db:"category_id"`
	Paise      int64         `json:"paise" db:"paise"`
}

type Transaction struct {
	ID           bson.ObjectID  `json:"id" db:"id"`
	RawID        bson.ObjectID  `json:"raw_id" db:"raw_id"`
	Type         string         `json:"type" db:"type"`
	AmountPaise  int64          `json:"amount_paise" db:"amount_paise"`
	OccurredAt   time.Time      `json:"occurred_at" db:"occurred_at"`
	ReceivedAt   time.Time      `json:"received_at" db:"received_at"` // when the SMS arrived (raw_transactions.received_at): the real payment time
	Bank         string         `json:"bank,omitempty" db:"bank"`
	AccountLast4 string         `json:"account_last4,omitempty" db:"account_last4"`
	Direction    string         `json:"direction,omitempty" db:"direction"` // debit | credit
	AccountID    *bson.ObjectID `json:"account_id,omitempty" db:"account_id"`
	CardID       *bson.ObjectID `json:"card_id,omitempty" db:"card_id"`
	Ref          string         `json:"ref,omitempty" db:"ref"`
	RawVendor    string         `json:"raw_vendor,omitempty" db:"raw_vendor"`
	Note         string         `json:"note,omitempty" db:"note"` // typed by hand on a manual transaction
	UPIID        string         `json:"upi_id,omitempty" db:"upi_id"`
	VendorID     *bson.ObjectID `json:"vendor_id,omitempty" db:"vendor_id"`
	CategoryID   *bson.ObjectID `json:"category_id,omitempty" db:"category_id"`
	// PaidCardID is the credit card this payment settles (category "Credit card payments"). The type then becomes card_bill_payment
	// so the payment is not counted as spending; TypeBefore remembers the parsed type to restore when unlinked.
	PaidCardID *bson.ObjectID `json:"paid_card_id,omitempty" db:"paid_card_id"`
	TypeBefore string         `json:"-" db:"type_before"`
	// CategorySet marks a category chosen on this transaction, which vendor changes must not overwrite.
	CategorySet bool `json:"category_set,omitempty" db:"category_set"`
	// Owed: part of this payment someone else owes back (paid for a friend). It is not the user's own spending, so totals leave it out.
	OwedFrom    string `json:"owed_from,omitempty" db:"owed_from"`
	OwedPaise   int64  `json:"owed_paise,omitempty" db:"owed_paise"`
	RepaidPaise int64  `json:"repaid_paise,omitempty" db:"repaid_paise"`
	// Splits spreads one payment over several categories (Amazon: groceries plus a gift). They add up to the whole payment, so a split
	// payment cannot also be owed. Empty means the payment sits in CategoryID alone.
	Splits              []Split        `json:"splits,omitempty" db:"splits"`
	NeedsReview         bool           `json:"needs_review" db:"needs_review"`
	ReviewReason        string         `json:"review_reason,omitempty" db:"review_reason"`
	SuggestedCategoryID *bson.ObjectID `json:"suggested_category_id,omitempty" db:"suggested_category_id"`
	Model               string         `json:"model" db:"model"`
	PromptVersion       string         `json:"prompt_version" db:"prompt_version"`
	CreatedAt           time.Time      `json:"created_at" db:"created_at"`
	// Where the payment was made, when the phone sent it. Lat and Lng are set together; nil means unknown, not zero.
	Lat       *float64 `json:"lat,omitempty" db:"lat"`
	Lng       *float64 `json:"lng,omitempty" db:"lng"`
	AccuracyM *int     `json:"accuracy_m,omitempty" db:"location_accuracy_m"`
}
