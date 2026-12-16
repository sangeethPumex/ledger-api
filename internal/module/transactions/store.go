package transactions

import (
	"context"
	"fmt"
	"ledger-backend/internal/module/raw_transactions"
	"maps"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"go.mongodb.org/mongo-driver/v2/bson"

	"ledger-backend/internal/db"
)

// A payment shows where the phone sent it from; with none, at its vendor's fixed place. Read, never copied, so changing a vendor's
// place moves every payment that had none of its own.
const (
	// The vendor's fixed place wins over the phone's: a restaurant is where the restaurant is, whatever the phone reported.
	placeLat = `coalesce((SELECT v.lat FROM ledger.vendors v WHERE v.user_id = t.user_id AND v.id = t.vendor_id), t.lat)`
	placeLng = `coalesce((SELECT v.lng FROM ledger.vendors v WHERE v.user_id = t.user_id AND v.id = t.vendor_id), t.lng)`
)

// Columns lists everything a Transaction holds, splits included, from a table aliased t.
const Columns = `id, raw_id, type, amount_paise, occurred_at, received_at, bank, account_last4, direction, account_id, card_id, ref,
	raw_vendor, note, upi_id, vendor_id, category_id, paid_card_id, type_before, category_set, owed_from, owed_paise, repaid_paise,
	needs_review, review_reason, suggested_category_id, model, prompt_version, created_at,
	`+placeLat+` AS lat, `+placeLng+` AS lng, location_accuracy_m,
	(SELECT json_agg(json_build_object('category_id', p.category_id, 'paise', p.paise) ORDER BY p.position)
	   FROM ledger.transaction_splits p WHERE p.user_id = t.user_id AND p.transaction_id = t.id) AS splits`

// Queue adds the insert of a new transaction (without splits) to b. A second transaction for one raw message is dropped.
func Queue(b *pgx.Batch, userID int64, t *Transaction) *pgx.QueuedQuery {
	return b.Queue(`INSERT INTO ledger.transactions (user_id, id, raw_id, type, amount_paise, occurred_at, received_at, bank, account_last4,
			direction, account_id, card_id, ref, raw_vendor, note, upi_id, vendor_id, category_id, paid_card_id, category_set, owed_from,
			owed_paise, needs_review, review_reason, suggested_category_id, model, prompt_version, created_at, type_before, lat, lng, location_accuracy_m)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21, $22, $23, $24, $25, $26, $27, $28, $29, $30, $31, $32)
		ON CONFLICT (user_id, raw_id) DO NOTHING`,
		userID, t.ID, t.RawID, t.Type, t.AmountPaise, t.OccurredAt, t.ReceivedAt, t.Bank, t.AccountLast4,
		t.Direction, t.AccountID, t.CardID, t.Ref, t.RawVendor, t.Note, t.UPIID, t.VendorID, t.CategoryID, t.PaidCardID, t.CategorySet, t.OwedFrom,
		t.OwedPaise, t.NeedsReview, t.ReviewReason, t.SuggestedCategoryID, t.Model, t.PromptVersion, t.CreatedAt, t.TypeBefore, t.Lat, t.Lng, t.AccuracyM)
}

// Imported reports whether a statement row with this stand-in message is already in.
func Imported(ctx context.Context, d *db.DB, message string) (found bool, err error) {
	err = d.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM ledger.raw_transactions WHERE user_id = $1 AND message = $2)`, d.UserID, message).Scan(&found)
	return found, err
}

// Import saves a transaction read from a statement together with its stand-in message, both or neither.
func Import(ctx context.Context, d *db.DB, message string, t *Transaction) error {
	b := &pgx.Batch{}
	raw_transactions.QueueParsed(b, d.UserID, t.RawID, message, t.ReceivedAt)
	Queue(b, d.UserID, t)
	return d.SendBatch(ctx, b).Close()
}

// Get reads one transaction.
func (s *Service) Get(ctx context.Context, id bson.ObjectID) (Transaction, error) {
	return db.Get[Transaction](ctx, s.db, `SELECT `+Columns+` FROM ledger.transactions t WHERE user_id = $1 AND id = $2`, s.db.UserID, id)
}

// change locks one transaction, asks plan what to do with it and applies that, all in one database transaction. A field in unset
// goes back to its column default. The key "splits", in either map, replaces the split rows. Keys are column names from this package.
func (s *Service) change(ctx context.Context, id bson.ObjectID, plan func(Transaction) (set, unset map[string]any, err error)) error {
	return s.db.Tx(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT `+Columns+` FROM ledger.transactions t WHERE user_id = $1 AND id = $2 FOR UPDATE`, s.db.UserID, id)
		if err != nil {
			return err
		}
		t, err := pgx.CollectOneRow(rows, pgx.RowToStructByNameLax[Transaction])
		if err != nil {
			return err
		}
		set, unset, err := plan(t)
		if err != nil {
			return err
		}
		args := []any{s.db.UserID, id}
		var assign []string
		for _, k := range slices.Sorted(maps.Keys(set)) {
			if k != "splits" {
				args = append(args, set[k])
				assign = append(assign, fmt.Sprintf("%s = $%d", k, len(args)))
			}
		}
		for _, k := range slices.Sorted(maps.Keys(unset)) {
			if k != "splits" {
				assign = append(assign, k+" = DEFAULT")
			}
		}
		b := &pgx.Batch{}
		if len(assign) > 0 {
			b.Queue(`UPDATE ledger.transactions SET `+strings.Join(assign, ", ")+` WHERE user_id = $1 AND id = $2`, args...)
		}
		parts, replace := set["splits"].([]Split)
		if _, clear := unset["splits"]; replace || clear {
			b.Queue(`DELETE FROM ledger.transaction_splits WHERE user_id = $1 AND transaction_id = $2`, s.db.UserID, id)
			for i, p := range parts {
				b.Queue(`INSERT INTO ledger.transaction_splits (user_id, transaction_id, position, category_id, paise) VALUES ($1, $2, $3, $4, $5)`,
					s.db.UserID, id, i, p.CategoryID, p.Paise)
			}
		}
		return tx.SendBatch(ctx, b).Close()
	})
}
