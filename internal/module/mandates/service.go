package mandates

import (
	"context"
	"github.com/jackc/pgx/v5"
	"ledger-backend/internal/db"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
)

type Service struct{ db *db.DB }

func NewService(d *db.DB) *Service { return &Service{d} }

// all lists the mandates by name, each with the payments linked to it. A due date is stored as a date and read as its IST midnight.
func (s *Service) all(ctx context.Context) ([]Mandate, error) {
	return db.All[Mandate](ctx, s.db, `SELECT id, name, amount_paise, frequency, next_due::timestamp AT TIME ZONE 'Asia/Kolkata' AS next_due,
			account_id, category_id, created_at,
			(SELECT json_object_agg(p.due_day, p.transaction_id) FROM ledger.mandate_payments p WHERE p.user_id = m.user_id AND p.mandate_id = m.id) AS paid
		FROM ledger.mandates m WHERE user_id = $1 ORDER BY name, id`, s.db.UserID)
}

// Plan is every mandate with its next date, the 12-month calendar and the totals, as of now.
func (s *Service) Plan(ctx context.Context, now time.Time) (Plan, error) {
	ms, err := s.all(ctx)
	if err != nil {
		return Plan{}, err
	}
	p := BuildPlan(ms, now)
	return p, s.check(ctx, p.Items, now)
}

// check sets each mandate's payment status for its latest due date: the transaction the user linked, else a debit of the same amount
// (from the mandate's account when it names one) made from 3 days before the due date until now. All unlinked ones take one query.
func (s *Service) check(ctx context.Context, items []View, now time.Time) error {
	var (
		at       []int32
		since    []time.Time
		paise    []int64
		accounts []string
	)
	for i := range items {
		v := &items[i]
		d, ok := v.LatestDue(now)
		if !ok {
			continue
		}
		v.LastDue, v.Status = d.Format(day), "unpaid"
		if id, linked := v.Paid[v.LastDue]; linked {
			v.Status, v.TxnID = "paid", id.Hex()
			continue
		}
		account := ""
		if v.AccountID != nil {
			account = v.AccountID.Hex()
		}
		at, since, paise, accounts = append(at, int32(i)), append(since, d.AddDate(0, 0, -3).UTC()), append(paise, v.AmountPaise), append(accounts, account)
	}
	if len(at) == 0 {
		return nil
	}
	rows, err := s.db.Query(ctx, `SELECT q.i, t.id
		FROM unnest($2::int[], $3::timestamptz[], $4::bigint[], $5::text[]) AS q (i, since, paise, account)
		CROSS JOIN LATERAL (SELECT id FROM ledger.transactions
			WHERE user_id = $1 AND occurred_at >= q.since AND direction <> 'credit' AND amount_paise = q.paise
			  AND (q.account = '' OR account_id = q.account)
			ORDER BY occurred_at LIMIT 1) t`, s.db.UserID, at, since, paise, accounts)
	if err != nil {
		return err
	}
	var i int
	var id bson.ObjectID
	_, err = pgx.ForEachRow(rows, []any{&i, &id}, func() error {
		items[i].Status, items[i].TxnID = "paid", id.Hex()
		return nil
	})
	return err
}

// MarkPaid links a transaction as the payment for the mandate's due date; an empty txn removes the link.
func (s *Service) MarkPaid(ctx context.Context, id bson.ObjectID, dueDate string, txn *bson.ObjectID) error {
	if txn == nil {
		return s.db.One(ctx, `WITH gone AS (DELETE FROM ledger.mandate_payments WHERE user_id = $1 AND mandate_id = $2 AND due_day = $3::date)
			SELECT 1 FROM ledger.mandates WHERE user_id = $1 AND id = $2`, s.db.UserID, id, dueDate)
	}
	_, err := s.db.Exec(ctx, `INSERT INTO ledger.mandate_payments (user_id, mandate_id, due_day, transaction_id) VALUES ($1, $2, $3::date, $4)
		ON CONFLICT (user_id, mandate_id, due_day) DO UPDATE SET transaction_id = EXCLUDED.transaction_id`, s.db.UserID, id, dueDate, *txn)
	if db.IsMissingRef(err) { // no such mandate or transaction
		return db.ErrNotFound
	}
	return err
}

func (s *Service) Create(ctx context.Context, m Mandate) error {
	_, err := s.db.Exec(ctx, `INSERT INTO ledger.mandates (user_id, id, name, amount_paise, frequency, next_due, account_id, category_id)
		VALUES ($1, $2, $3, $4, $5, ($6::timestamptz AT TIME ZONE 'Asia/Kolkata')::date, $7, $8)`,
		s.db.UserID, bson.NewObjectID(), m.Name, m.AmountPaise, m.Frequency, m.NextDue, m.AccountID, m.CategoryID)
	return err
}

func (s *Service) Update(ctx context.Context, id bson.ObjectID, m Mandate) error {
	return s.db.One(ctx, `UPDATE ledger.mandates SET name = $3, amount_paise = $4, frequency = $5,
			next_due = ($6::timestamptz AT TIME ZONE 'Asia/Kolkata')::date, account_id = $7, category_id = $8
		WHERE user_id = $1 AND id = $2`, s.db.UserID, id, m.Name, m.AmountPaise, m.Frequency, m.NextDue, m.AccountID, m.CategoryID)
}

func (s *Service) Delete(ctx context.Context, id bson.ObjectID) error {
	return s.db.One(ctx, `DELETE FROM ledger.mandates WHERE user_id = $1 AND id = $2`, s.db.UserID, id)
}

// Suggestions looks through the last 14 months of spending for payments that repeat at a regular interval and are not yet mandates.
func (s *Service) Suggestions(ctx context.Context, now time.Time) ([]Suggestion, error) {
	ms, err := s.all(ctx)
	if err != nil {
		return nil, err
	}
	known := make([]string, len(ms))
	for i, m := range ms {
		known[i] = m.Name
	}
	samples, err := db.All[Sample](ctx, s.db, `SELECT coalesce(nullif(raw_vendor, ''), upi_id) AS label, amount_paise AS paise, occurred_at AS at
		FROM ledger.transactions WHERE user_id = $1 AND occurred_at >= $2 AND type = 'expense' AND direction <> 'credit'`,
		s.db.UserID, now.AddDate(0, -14, 0).UTC())
	if err != nil {
		return nil, err
	}
	return Detect(samples, known, now), nil
}
