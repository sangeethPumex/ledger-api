package cards

import (
	"context"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"go.mongodb.org/mongo-driver/v2/bson"

	"ledger-backend/internal/db"
)

// ManualPayment is a bill payment recorded by hand, for a payment whose bank SMS never arrived or was not recognised.
// It is a payment record only: no bank transaction is made, so spending and account balances are untouched.
// AdjustedPaise is how much it took off a manually entered outstanding, so deleting it can put the same amount back.
type ManualPayment struct {
	ID            bson.ObjectID
	CardID        bson.ObjectID
	AmountPaise   int64
	PaidAt        time.Time
	AccountID     *bson.ObjectID
	Note          string
	AdjustedPaise int64
	CreatedAt     time.Time
}

// PaymentInput is a request to record a payment. PaidAt is an instant (the client sends the chosen day at IST midnight).
type PaymentInput struct {
	AmountPaise int64     `json:"amount_paise"`
	PaidAt      time.Time `json:"paid_at"`
	AccountID   string    `json:"account_id"`
	Note        string    `json:"note"`
}

// Validate returns a message when the payment cannot be recorded.
func (p *PaymentInput) Validate(now time.Time) string {
	switch {
	case p.AmountPaise <= 0 || p.AmountPaise > maxPaise:
		return "amount must be more than zero"
	case p.PaidAt.IsZero():
		return "payment date required"
	case p.PaidAt.After(now.Add(24 * time.Hour)):
		return "payment date cannot be in the future"
	case p.AccountID != "" && !validID(p.AccountID):
		return "account_id is not a valid account id"
	case len(p.Note) > 200:
		return "note is too long (max 200 characters)"
	}
	return ""
}

// RecordPayment stores a manual payment for the card. When the card's outstanding was entered by hand it comes down by the same amount
// (never below zero), since that figure would otherwise stay stale.
func (s *Service) RecordPayment(ctx context.Context, cardID bson.ObjectID, in PaymentInput) (*ManualPayment, error) {
	p := ManualPayment{ID: bson.NewObjectID(), CardID: cardID, AmountPaise: in.AmountPaise, PaidAt: in.PaidAt.UTC(), Note: strings.TrimSpace(in.Note), CreatedAt: time.Now().UTC()}
	if in.AccountID != "" {
		id, _ := bson.ObjectIDFromHex(in.AccountID)
		p.AccountID = &id
	}
	err := s.db.Tx(ctx, func(tx pgx.Tx) error {
		var outstanding *int64
		if err := tx.QueryRow(ctx, `SELECT outstanding_paise FROM ledger.credit_cards WHERE user_id = $1 AND id = $2 FOR UPDATE`, s.db.UserID, cardID).Scan(&outstanding); err != nil {
			return err
		}
		if outstanding != nil {
			p.AdjustedPaise = min(in.AmountPaise, *outstanding)
			if _, err := tx.Exec(ctx, `UPDATE ledger.credit_cards SET outstanding_paise = outstanding_paise - $3 WHERE user_id = $1 AND id = $2`,
				s.db.UserID, cardID, p.AdjustedPaise); err != nil {
				return err
			}
		}
		_, err := tx.Exec(ctx, `INSERT INTO ledger.card_payments (user_id, id, card_id, amount_paise, paid_at, account_id, note, adjusted_paise, created_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)`, s.db.UserID, p.ID, cardID, p.AmountPaise, p.PaidAt, p.AccountID, p.Note, p.AdjustedPaise, p.CreatedAt)
		return err
	})
	if err != nil {
		return nil, err
	}
	return &p, nil
}

// DeletePayment removes a manual payment and restores what it took off a manual outstanding.
func (s *Service) DeletePayment(ctx context.Context, cardID, id bson.ObjectID) error {
	return s.db.Tx(ctx, func(tx pgx.Tx) error {
		var adjusted int64
		if err := tx.QueryRow(ctx, `DELETE FROM ledger.card_payments WHERE user_id = $1 AND card_id = $2 AND id = $3 RETURNING adjusted_paise`,
			s.db.UserID, cardID, id).Scan(&adjusted); err != nil {
			return err
		}
		if adjusted <= 0 {
			return nil
		}
		_, err := tx.Exec(ctx, `UPDATE ledger.credit_cards SET outstanding_paise = outstanding_paise + $3 WHERE user_id = $1 AND id = $2 AND outstanding_paise IS NOT NULL`,
			s.db.UserID, cardID, adjusted)
		return err
	})
}

// Activity is one line of a card's recent history: a purchase, a refund or a payment.
type Activity struct {
	ID          bson.ObjectID `json:"id" db:"id"`
	At          time.Time     `json:"at" db:"at"`
	AmountPaise int64         `json:"amount_paise" db:"amount_paise"`
	Kind        string        `json:"kind" db:"kind"` // purchase | refund | payment
	Vendor      string        `json:"vendor" db:"vendor"`
	Source      string        `json:"source,omitempty" db:"source"` // for a payment: the bank it left
	Category    string        `json:"category,omitempty" db:"category"`
	Imported    bool          `json:"imported,omitempty" db:"imported"` // read from a card statement, not an SMS
	NeedsReview bool          `json:"needs_review,omitempty" db:"needs_review"`
}

// Activity lists the card's latest transactions: spends and refunds on it, and bank payments linked to it. Newest first.
// A saved vendor's name beats the raw SMS payee.
func (s *Service) Activity(ctx context.Context, id bson.ObjectID, limit int64) ([]Activity, error) {
	return db.All[Activity](ctx, s.db, `
		SELECT t.id, t.received_at AS at, t.amount_paise,
			CASE WHEN t.paid_card_id IS NOT NULL THEN 'payment' WHEN t.type = 'refund' THEN 'refund' ELSE 'purchase' END AS kind,
			CASE WHEN t.paid_card_id IS NOT NULL THEN 'Card payment' ELSE coalesce(v.name, nullif(t.raw_vendor, ''), nullif(t.upi_id, ''), 'Unknown') END AS vendor,
			CASE WHEN t.paid_card_id IS NOT NULL THEN t.bank ELSE '' END AS source,
			coalesce(c.name, '') AS category, t.model = 'statement-import' AS imported, t.needs_review
		FROM ledger.transactions t
		LEFT JOIN ledger.vendors v ON v.user_id = t.user_id AND v.id = t.vendor_id
		LEFT JOIN ledger.categories c ON c.user_id = t.user_id AND c.id = t.category_id
		WHERE t.user_id = $1 AND (t.card_id = $2 AND t.type IN ('expense', 'atm', 'refund') OR t.paid_card_id = $2)
		ORDER BY t.occurred_at DESC, t.id DESC LIMIT $3`, s.db.UserID, id, limit)
}
