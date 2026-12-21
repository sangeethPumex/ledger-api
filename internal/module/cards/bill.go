package cards

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"go.mongodb.org/mongo-driver/v2/bson"

	"ledger-backend/internal/db"
	"ledger-backend/internal/ist"
)

// Bill is a statement as the lender printed it, read from an uploaded PDF. Money is paise. Dates are days (IST midnight when read back).
type Bill struct {
	ID       bson.ObjectID `db:"id"`
	CardID   bson.ObjectID `db:"card_id"`
	From     time.Time     `db:"period_from"`
	To       time.Time     `db:"period_to"` // last day billed
	Date     time.Time     `db:"statement_date"`
	Due      time.Time     `db:"due_date"`
	TotalDue int64         `db:"total_due_paise"`
	MinDue   int64         `db:"min_due_paise"`
	Opening  int64         `db:"opening_paise"`
	Spends   int64         `db:"spends_paise"`
	Charges  int64         `db:"charges_paise"`
	Credits  int64         `db:"credits_paise"`
}

// Day is a calendar day at IST midnight.
func Day(y int, m time.Month, d int) time.Time { return time.Date(y, m, d, 0, 0, 0, 0, ist.Loc) }

// Statement shows the bill with what was paid since its date. paid counts bank payments linked to the card and payments recorded by hand.
func (b Bill) Statement(paid int64, apr float64, now time.Time) *Statement {
	s := newStatement(b.From, b.Date, b.Due, b.TotalDue, paid, max(b.MinDue-max(paid, 0), 0), apr, now)
	s.Imported, s.Stale = true, !now.Before(b.Date.AddDate(0, 1, 0))
	s.Breakdown = &Breakdown{b.Opening, b.Spends, b.Charges, b.Credits}
	return s
}

// SaveBill stores a statement (a second upload of the same statement date replaces it) and teaches the card what the statement shows:
// its statement and due days, and its limit and last 4 digits when it has none.
func (s *Service) SaveBill(ctx context.Context, b Bill, limitPaise int64, last4 string) error {
	b.ID = bson.NewObjectID()
	return s.db.Tx(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO ledger.card_statements (user_id, id, card_id, period_from, period_to, statement_date, due_date, total_due_paise, min_due_paise,
				opening_paise, spends_paise, charges_paise, credits_paise) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)
			ON CONFLICT (user_id, card_id, statement_date) DO UPDATE SET period_from = EXCLUDED.period_from, period_to = EXCLUDED.period_to, due_date = EXCLUDED.due_date,
				total_due_paise = EXCLUDED.total_due_paise, min_due_paise = EXCLUDED.min_due_paise, opening_paise = EXCLUDED.opening_paise,
				spends_paise = EXCLUDED.spends_paise, charges_paise = EXCLUDED.charges_paise, credits_paise = EXCLUDED.credits_paise`,
			s.db.UserID, b.ID, b.CardID, b.From, b.To, b.Date, b.Due, b.TotalDue, b.MinDue, b.Opening, b.Spends, b.Charges, b.Credits); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE ledger.credit_cards SET billing_day = $3, due_day = $4,
				limit_paise = CASE WHEN limit_paise = 0 AND shared_with IS NULL THEN $5 ELSE limit_paise END,
				last4 = CASE WHEN last4 = '' THEN $6 ELSE last4 END
			WHERE user_id = $1 AND id = $2`, s.db.UserID, b.CardID, b.Date.Day(), b.Due.Day(), limitPaise, last4)
		return err
	})
}

// latestBills is each card's newest statement.
func (s *Service) latestBills(ctx context.Context) (map[bson.ObjectID]Bill, error) {
	all, err := db.All[Bill](ctx, s.db, `SELECT DISTINCT ON (card_id) id, card_id, period_from, period_to, statement_date, due_date, total_due_paise, min_due_paise,
			opening_paise, spends_paise, charges_paise, credits_paise
		FROM ledger.card_statements WHERE user_id = $1 ORDER BY card_id, statement_date DESC`, s.db.UserID)
	out := make(map[bson.ObjectID]Bill, len(all))
	for _, b := range all {
		b.From, b.To, b.Date, b.Due = Day(b.From.Year(), b.From.Month(), b.From.Day()), Day(b.To.Year(), b.To.Month(), b.To.Day()), Day(b.Date.Year(), b.Date.Month(), b.Date.Day()), Day(b.Due.Year(), b.Due.Month(), b.Due.Day())
		out[b.CardID] = b
	}
	return out, err
}

// afterBill is what happened on a card after the last day its statement billed: spends (cash withdrawals included), refunds and bill payments.
type afterBill struct{ spent, refunded, paid int64 }

// afterBills reads that for every card that has a statement. Payments are linked bank transactions and ones recorded by hand.
func (s *Service) afterBills(ctx context.Context, bills map[bson.ObjectID]Bill) (map[bson.ObjectID]afterBill, error) {
	out := map[bson.ObjectID]afterBill{}
	var ids []bson.ObjectID
	var since []time.Time
	for id, b := range bills {
		ids, since = append(ids, id), append(since, b.To.AddDate(0, 0, 1)) // everything after the last day billed
	}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := s.db.Query(ctx, `
		SELECT c.card,
			coalesce(sum(t.amount_paise) FILTER (WHERE t.type IN ('expense', 'atm')), 0)::bigint,
			coalesce(sum(t.amount_paise) FILTER (WHERE t.type = 'refund'), 0)::bigint,
			(coalesce(sum(t.amount_paise) FILTER (WHERE t.type = 'card_bill_payment'), 0)
				+ coalesce((SELECT sum(amount_paise) FROM ledger.card_payments p WHERE p.user_id = $1 AND p.card_id = c.card AND p.paid_at >= c.since), 0))::bigint
		FROM unnest($2::text[], $3::timestamptz[]) AS c(card, since)
		LEFT JOIN LATERAL `+fmt.Sprintf(cardTxns, "occurred_at")+` t ON true
		GROUP BY c.card, c.since`, s.db.UserID, ids, since)
	if err != nil {
		return nil, err
	}
	var id bson.ObjectID
	var a afterBill
	_, err = pgx.ForEachRow(rows, []any{&id, &a.spent, &a.refunded, &a.paid}, func() error { out[id] = a; return nil })
	return out, err
}

// BillPoint is one statement of one card, for the history chart. Dates are YYYY-MM-DD, money is paise.
type BillPoint struct {
	CardID   bson.ObjectID `db:"card_id" json:"card_id"`
	Date     string        `db:"date" json:"date"`
	TotalDue int64         `db:"total_due_paise" json:"total_due_paise"`
	Spends   int64         `db:"spends_paise" json:"spends_paise"`
	Charges  int64         `db:"charges_paise" json:"charges_paise"`
}

// BillHistory is every saved statement, oldest first.
func (s *Service) BillHistory(ctx context.Context) ([]BillPoint, error) {
	return db.All[BillPoint](ctx, s.db, `SELECT card_id, to_char(statement_date, 'YYYY-MM-DD') AS date, total_due_paise, spends_paise, charges_paise
		FROM ledger.card_statements WHERE user_id = $1 ORDER BY statement_date, card_id`, s.db.UserID)
}
