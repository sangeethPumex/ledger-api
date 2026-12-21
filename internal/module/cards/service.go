package cards

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"go.mongodb.org/mongo-driver/v2/bson"

	"ledger-backend/internal/db"
	"ledger-backend/internal/module/emis"
)

type Service struct {
	db   *db.DB
	emis *emis.Service
}

func NewService(d *db.DB) *Service { return &Service{d, emis.NewService(d)} }

const cols = `id, name, kind, bank, last4, network, limit_paise, billing_day, due_day, apr::float8 AS apr, outstanding_paise, outstanding_at, shared_with, created_at`

// ErrShare is returned, with a message safe to show, when a limit cannot be shared as asked.
type ErrShare string

func (e ErrShare) Error() string { return string(e) }

// checkShare allows card `self` (nil for a card not yet made) to draw its limit from `owner`: the owner must exist and not share itself,
// and self must not already be the owner of a shared limit.
func (s *Service) checkShare(ctx context.Context, self *bson.ObjectID, owner bson.ObjectID) error {
	if self != nil && *self == owner {
		return ErrShare("a card cannot share its limit with itself")
	}
	var name string
	var shares, owns bool
	err := s.db.QueryRow(ctx, `SELECT name, shared_with IS NOT NULL,
			EXISTS (SELECT 1 FROM ledger.credit_cards WHERE user_id = $1 AND shared_with = $3::text)
		FROM ledger.credit_cards WHERE user_id = $1 AND id = $2`, s.db.UserID, owner, self).Scan(&name, &shares, &owns)
	switch {
	case errors.Is(err, db.ErrNotFound):
		return ErrShare("the card to share a limit with was not found")
	case err != nil:
		return err
	case shares:
		return ErrShare(name + " already shares another card's limit; pick the card that owns it")
	case owns:
		return ErrShare("other cards share this card's limit, so it cannot share another")
	}
	return nil
}

func (s *Service) Create(ctx context.Context, c Card) (*Card, error) {
	if c.SharedWith != nil {
		if err := s.checkShare(ctx, nil, *c.SharedWith); err != nil {
			return nil, err
		}
		c.LimitPaise = 0
	}
	c.ID, c.CreatedAt, c.Name = bson.NewObjectID(), time.Now().UTC(), strings.TrimSpace(c.Name)
	c.Bank, c.Last4 = strings.TrimSpace(c.Bank), strings.TrimSpace(c.Last4)
	if c.Kind == "" {
		c.Kind = KindCredit
	}
	err := s.db.Tx(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO ledger.credit_cards (user_id, id, name, kind, bank, last4, network, limit_paise, billing_day, due_day, apr,
				outstanding_paise, outstanding_at, shared_with, created_at) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15)`,
			s.db.UserID, c.ID, c.Name, c.Kind, c.Bank, c.Last4, c.Network, c.LimitPaise, c.BillingDay, c.DueDay, c.Apr,
			c.OutstandingPaise, c.OutstandingAt, c.SharedWith, c.CreatedAt); err != nil {
			return err
		}
		if c.Last4 == "" {
			return nil
		}
		_, err := tx.Exec(ctx, `UPDATE ledger.transactions SET card_id = $2 WHERE user_id = $1 AND account_last4 = $3 AND account_id IS NULL AND card_id IS NULL`,
			s.db.UserID, c.ID, c.Last4)
		return err
	})
	if err != nil {
		return nil, err
	}
	return &c, nil
}

// Update applies the patch. Empty strings and zero numbers clear an optional field; a negative outstanding clears the manual one.
func (s *Service) Update(ctx context.Context, id bson.ObjectID, p Patch) error {
	if p == (Patch{}) {
		return db.ErrNotFound
	}
	trimmed := func(v *string) *string {
		if v == nil {
			return nil
		}
		t := strings.TrimSpace(*v)
		return &t
	}
	var owner *bson.ObjectID
	if p.SharedWith != nil && *p.SharedWith != "" {
		o, _ := bson.ObjectIDFromHex(*p.SharedWith)
		if err := s.checkShare(ctx, &id, o); err != nil {
			return err
		}
		owner = &o
		zero := int64(0)
		p.LimitPaise = &zero // the owner's limit applies instead
	}
	return s.db.One(ctx, `UPDATE ledger.credit_cards SET
			name = coalesce($3, name), kind = coalesce($4, kind), bank = coalesce($5, bank), last4 = coalesce($6, last4), network = coalesce($7, network),
			limit_paise = coalesce($8, limit_paise), billing_day = coalesce($9, billing_day), due_day = coalesce($10, due_day), apr = coalesce($11, apr),
			outstanding_paise = CASE WHEN $12::bigint IS NULL THEN outstanding_paise WHEN $12 >= 0 THEN $12 END,
			outstanding_at = CASE WHEN $12::bigint IS NULL THEN outstanding_at WHEN $12 >= 0 THEN now() END,
			shared_with = CASE WHEN $13 THEN $14 ELSE shared_with END
		WHERE user_id = $1 AND id = $2`,
		s.db.UserID, id, trimmed(p.Name), p.Kind, trimmed(p.Bank), trimmed(p.Last4), p.Network, p.LimitPaise, p.BillingDay, p.DueDay, p.Apr,
		p.OutstandingPaise, p.SharedWith != nil, owner)
}

// Exists reports whether a card with this id is there.
func (s *Service) Exists(ctx context.Context, id bson.ObjectID) (ok bool, err error) {
	err = s.db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM ledger.credit_cards WHERE user_id = $1 AND id = $2)`, s.db.UserID, id).Scan(&ok)
	return ok, err
}

func (s *Service) Match(ctx context.Context, bank, last4 string) (*Card, error) {
	if last4 == "" {
		return nil, nil
	}
	all, err := db.All[Card](ctx, s.db, `SELECT `+cols+` FROM ledger.credit_cards WHERE user_id = $1 AND last4 = $2`, s.db.UserID, last4)
	if err != nil {
		return nil, err
	}
	if len(all) == 1 {
		return &all[0], nil
	}
	for i := range all {
		if strings.EqualFold(all[i].Bank, bank) {
			return &all[i], nil
		}
	}
	return nil, nil
}

func (s *Service) List(ctx context.Context) ([]Card, error) {
	return db.All[Card](ctx, s.db, `SELECT `+cols+` FROM ledger.credit_cards WHERE user_id = $1 ORDER BY name`, s.db.UserID)
}

// sums is one card's money in the running cycle (spent, n, paid) and in the cycle before it (billed).
// Spend is expenses and cash withdrawals less refunds; EMI debits are not new spends, so they are left out.
// Paid is bill payments, counted only in the running cycle: one made before the statement date settled an earlier bill.
type sums struct {
	spent, billed, paid int64
	n                   int
}

// cardTxns is, for the card c.card since c.since, the spends on it and the payments the user linked to it from a bank account
// (paid_card_id; their type is card_bill_payment). A linked payment belongs to the card it paid, whatever account it left. Each half is
// served by its own partial index. %s is the column that dates a row.
const cardTxns = `(
	SELECT type, amount_paise, occurred_at, received_at FROM ledger.transactions
	WHERE user_id = $1 AND card_id = c.card AND paid_card_id IS NULL AND %[1]s >= c.since AND type IN ('expense', 'atm', 'refund', 'card_bill_payment')
	UNION ALL
	SELECT type, amount_paise, occurred_at, received_at FROM ledger.transactions WHERE user_id = $1 AND paid_card_id = c.card AND %[1]s >= c.since)`

// cycleSums reads every card's figures in one query. Cards with a billing and due day look back one extra cycle for their statement.
// Payments recorded by hand count like linked bank payments.
func (s *Service) cycleSums(ctx context.Context, cards []Card, now time.Time) (map[bson.ObjectID]*sums, error) {
	out := map[bson.ObjectID]*sums{}
	var ids []bson.ObjectID
	var starts, sinces []time.Time
	for _, c := range cards {
		cs := CycleStart(c, now)
		since := cs
		if c.BillingDay > 0 && c.DueDay > 0 {
			since = CycleStart(c, cs.AddDate(0, 0, -1))
		}
		ids, starts, sinces = append(ids, c.ID), append(starts, cs), append(sinces, since)
		out[c.ID] = &sums{}
	}
	if len(cards) == 0 {
		return out, nil
	}
	rows, err := s.db.Query(ctx, `
		SELECT c.card,
			coalesce(sum(CASE t.type WHEN 'refund' THEN -t.amount_paise ELSE t.amount_paise END) FILTER (WHERE t.type <> 'card_bill_payment' AND t.occurred_at >= c.cur), 0)::bigint,
			count(*) FILTER (WHERE t.type <> 'card_bill_payment' AND t.occurred_at >= c.cur),
			coalesce(sum(CASE t.type WHEN 'refund' THEN -t.amount_paise ELSE t.amount_paise END) FILTER (WHERE t.type <> 'card_bill_payment' AND t.occurred_at < c.cur), 0)::bigint,
			(coalesce(sum(t.amount_paise) FILTER (WHERE t.type = 'card_bill_payment' AND t.occurred_at >= c.cur), 0)
				+ coalesce((SELECT sum(amount_paise) FROM ledger.card_payments p WHERE p.user_id = $1 AND p.card_id = c.card AND p.paid_at >= c.cur), 0))::bigint
		FROM unnest($2::text[], $3::timestamptz[], $4::timestamptz[]) AS c(card, cur, since)
		LEFT JOIN LATERAL `+fmt.Sprintf(cardTxns, "occurred_at")+` t ON true
		GROUP BY c.card, c.cur`, s.db.UserID, ids, starts, sinces)
	if err != nil {
		return nil, err
	}
	var id bson.ObjectID
	var t sums
	_, err = pgx.ForEachRow(rows, []any{&id, &t.spent, &t.n, &t.billed, &t.paid}, func() error {
		v := t
		out[id] = &v
		return nil
	})
	return out, err
}

// Payment is one bill payment for a card: a linked bank transaction (Source "transaction") or one recorded by hand ("manual").
// ID is the transaction's or the record's id; only manual payments can be deleted.
type Payment struct {
	ID           bson.ObjectID  `json:"id" db:"id"`
	Source       string         `json:"source" db:"source"`
	Note         string         `json:"note,omitempty" db:"note"`
	TxnID        *bson.ObjectID `json:"txn_id,omitempty" db:"txn_id"`
	At           time.Time      `json:"at" db:"at"` // when the payment message arrived
	AmountPaise  int64          `json:"amount_paise" db:"amount_paise"`
	AccountID    *bson.ObjectID `json:"account_id,omitempty" db:"account_id"` // the bank account it left
	Bank         string         `json:"bank,omitempty" db:"bank"`
	AccountLast4 string         `json:"account_last4,omitempty" db:"account_last4"`
	Payee        string         `json:"payee,omitempty" db:"payee"`
}

// Payments lists the bill payments on a card, linked from bank transactions or recorded by hand, newest first.
func (s *Service) Payments(ctx context.Context, id bson.ObjectID, limit int64) ([]Payment, error) {
	return db.All[Payment](ctx, s.db, `
		(SELECT id, 'transaction' AS source, '' AS note, id AS txn_id, received_at AS at, amount_paise, account_id, bank, account_last4, raw_vendor AS payee
		 FROM ledger.transactions WHERE user_id = $1 AND paid_card_id = $2 ORDER BY received_at DESC, id DESC LIMIT $3)
		UNION ALL
		(SELECT id, 'manual', note, NULL, paid_at, amount_paise, account_id, '', '', ''
		 FROM ledger.card_payments WHERE user_id = $1 AND card_id = $2 ORDER BY paid_at DESC LIMIT $3)
		ORDER BY at DESC LIMIT $3`, s.db.UserID, id, limit)
}

type lastPayment struct {
	n     int
	at    time.Time
	paise int64
}

// lastPayments is, per card, how many payments there are (linked and by hand) and the latest.
func (s *Service) lastPayments(ctx context.Context) (map[bson.ObjectID]lastPayment, error) {
	rows, err := s.db.Query(ctx, `
		SELECT DISTINCT ON (card) card, count(*) OVER (PARTITION BY card), at, paise FROM (
			SELECT paid_card_id AS card, id, received_at AS at, amount_paise AS paise FROM ledger.transactions WHERE user_id = $1 AND paid_card_id IS NOT NULL
			UNION ALL
			SELECT card_id, id, paid_at, amount_paise FROM ledger.card_payments WHERE user_id = $1) p
		ORDER BY card, at DESC, id DESC`, s.db.UserID)
	if err != nil {
		return nil, err
	}
	out := map[bson.ObjectID]lastPayment{}
	var id bson.ObjectID
	var p lastPayment
	_, err = pgx.ForEachRow(rows, []any{&id, &p.n, &p.at, &p.paise}, func() error { out[id] = p; return nil })
	return out, err
}

// sinceOutstanding is, per card with an entered outstanding, the net of spends (and cash withdrawals) less refunds and bill payments
// dated after the outstanding was entered. Positive means more is owed. SMS dates often have no time (midnight), so "after" is judged by
// when the message arrived.
func (s *Service) sinceOutstanding(ctx context.Context, cards []Card) (map[bson.ObjectID]int64, error) {
	out := map[bson.ObjectID]int64{}
	var ids []bson.ObjectID
	var at []time.Time
	for _, c := range cards {
		if c.OutstandingPaise != nil && c.OutstandingAt != nil {
			ids, at = append(ids, c.ID), append(at, *c.OutstandingAt)
		}
	}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := s.db.Query(ctx, `
		SELECT c.card, sum(CASE WHEN t.type IN ('refund', 'card_bill_payment') THEN -t.amount_paise ELSE t.amount_paise END)::bigint
		FROM unnest($2::text[], $3::timestamptz[]) AS c(card, since)
		CROSS JOIN LATERAL `+fmt.Sprintf(cardTxns, "received_at")+` t
		GROUP BY c.card`, s.db.UserID, ids, at)
	if err != nil {
		return nil, err
	}
	var id bson.ObjectID
	var paise int64
	_, err = pgx.ForEachRow(rows, []any{&id, &paise}, func() error { out[id] = paise; return nil })
	return out, err
}

// Views lists every card with its cycle spend, limit use, statement and linked loans: the same few queries however many cards there are.
func (s *Service) Views(ctx context.Context, now time.Time) ([]View, error) {
	cards, err := s.List(ctx)
	if err != nil {
		return nil, err
	}
	linked, err := s.emis.Linked(ctx)
	if err != nil {
		return nil, err
	}
	byCard := map[bson.ObjectID][]emis.Emi{}
	for _, e := range linked {
		if e.CardID != nil {
			byCard[*e.CardID] = append(byCard[*e.CardID], e)
		}
	}
	tot, err := s.cycleSums(ctx, cards, now)
	if err != nil {
		return nil, err
	}
	last, err := s.lastPayments(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]View, len(cards))
	since, err := s.sinceOutstanding(ctx, cards)
	if err != nil {
		return nil, err
	}
	bills, err := s.latestBills(ctx)
	if err != nil {
		return nil, err
	}
	after, err := s.afterBills(ctx, bills)
	if err != nil {
		return nil, err
	}
	for i, c := range cards {
		t := tot[c.ID]
		if c.OutstandingPaise != nil && c.OutstandingAt != nil {
			adj := max(*c.OutstandingPaise+since[c.ID], 0)
			c.OutstandingPaise = &adj // the lender's figure plus what happened after it was entered
		}
		out[i] = Compute(c, t.spent, t.n, byCard[c.ID], now)
		// A statement the user uploaded is the lender's own figure: owed = its total due plus everything since its date. It gives way only to an
		// outstanding the user typed in later.
		if b, ok := bills[c.ID]; ok && (c.OutstandingAt == nil || !c.OutstandingAt.After(b.Date)) {
			a := after[c.ID]
			out[i].Statement = b.Statement(a.paid, c.Apr, now)
			out[i].SetUsed(max(b.TotalDue+a.spent-a.refunded-a.paid, 0), "statement")
		} else {
			out[i].Statement = BuildStatement(c, t.billed, t.paid, now)
			out[i].AddUnpaidStatement()
		}
		if p := last[c.ID]; p.n > 0 {
			out[i].Payments, out[i].LastPaymentAt, out[i].LastPaymentPaise = p.n, &p.at, p.paise
		}
	}
	ApplyShared(out)
	return out, nil
}
