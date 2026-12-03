package emis

import (
	"context"
	"errors"
	"sort"
	"time"

	"github.com/jackc/pgx/v5"
	"go.mongodb.org/mongo-driver/v2/bson"

	"ledger-backend/internal/db"
	"ledger-backend/internal/ist"
)

// ErrNoCard is returned when an EMI is linked to a card that does not exist.
var ErrNoCard = errors.New("linked card not found")

type Service struct{ db *db.DB }

func NewService(d *db.DB) *Service { return &Service{d} }

// Money is paise in Postgres and rupees in this module; the queries convert both ways. A loan's history comes back with it as JSON, so
// one query reads any number of loans.
const (
	baseCols = `e.id, e.name, e.kind, e.amount_paise / 100.0 AS amount, e.due_day, e.total, e.paid, e.rate::float8 AS rate,
		e.balance_paise / 100.0 AS balance, e.original_paise / 100.0 AS original, e.card_id, e.rate_type`
	historyCols = `,
		(SELECT json_agg(json_build_object('id', p.id, 'date', to_char(p.paid_at AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS"Z"'), 'kind', p.kind,
			'amount', p.amount_paise / 100.0, 'principal', p.principal_paise / 100.0, 'interest', p.interest_paise / 100.0,
			'fees', p.fees_paise / 100.0, 'reduced', p.reduced_paise / 100.0) ORDER BY p.position)
		 FROM ledger.emi_payments p WHERE p.user_id = e.user_id AND p.emi_id = e.id) AS payments,
		(SELECT json_agg(json_build_object('from', coalesce(r.from_day::text, ''), 'rate', r.rate) ORDER BY r.position)
		 FROM ledger.emi_rates r WHERE r.user_id = e.user_id AND r.emi_id = e.id) AS rates,
		(SELECT json_agg(json_build_object('from', l.from_day, 'to', l.to_day, 'interest', l.interest_paise / 100.0, 'emi', l.emi_paise / 100.0,
			'extra', l.extra_paise / 100.0, 'principal', l.principal_paise / 100.0, 'closing', l.closing_paise / 100.0) ORDER BY l.position)
		 FROM ledger.emi_periods l WHERE l.user_id = e.user_id AND l.emi_id = e.id) AS ledger`
)

type row struct {
	Emi
	CardName string `db:"card_name"`
}

func (s *Service) get(ctx context.Context, id bson.ObjectID) (*Emi, error) {
	r, err := db.Get[row](ctx, s.db, `SELECT `+baseCols+historyCols+` FROM ledger.emis e WHERE e.user_id = $1 AND e.id = $2`, s.db.UserID, id)
	if err != nil {
		return nil, err
	}
	return &r.Emi, nil
}

// All lists every loan with its history, by name.
func (s *Service) all(ctx context.Context) ([]row, error) {
	return db.All[row](ctx, s.db, `SELECT `+baseCols+historyCols+`, coalesce(c.name, '') AS card_name FROM ledger.emis e
		LEFT JOIN ledger.credit_cards c ON c.user_id = e.user_id AND c.id = e.card_id
		WHERE e.user_id = $1 ORDER BY e.name`, s.db.UserID)
}

// Linked is the loans charged to any credit card, for the cards module.
func (s *Service) Linked(ctx context.Context) ([]Emi, error) {
	rows, err := db.All[row](ctx, s.db, `SELECT `+baseCols+` FROM ledger.emis e WHERE e.user_id = $1 AND e.card_id IS NOT NULL ORDER BY e.name`, s.db.UserID)
	out := make([]Emi, len(rows))
	for i, r := range rows {
		out[i] = r.Emi
	}
	return out, err
}

// insert writes the loan itself.
func (s *Service) insert(ctx context.Context, tx pgx.Tx, e *Emi) error {
	_, err := tx.Exec(ctx, `INSERT INTO ledger.emis (user_id, id, name, kind, amount_paise, due_day, total, paid, rate, balance_paise, original_paise, card_id, rate_type)
		VALUES ($1, $2, $3, $4, round($5::numeric * 100), $6, $7, $8, $9, round($10::numeric * 100), round($11::numeric * 100), $12, $13)
		ON CONFLICT (user_id, id) DO UPDATE SET name = EXCLUDED.name, kind = EXCLUDED.kind, amount_paise = EXCLUDED.amount_paise,
			due_day = EXCLUDED.due_day, total = EXCLUDED.total, paid = EXCLUDED.paid, rate = EXCLUDED.rate, balance_paise = EXCLUDED.balance_paise,
			original_paise = EXCLUDED.original_paise, card_id = EXCLUDED.card_id, rate_type = EXCLUDED.rate_type`,
		s.db.UserID, e.ID, e.Name, e.Kind, e.Amount, e.DueDay, e.Total, e.Paid, e.Rate, e.Balance, e.Original, e.CardID, e.RateType)
	if db.IsMissingRef(err) {
		return ErrNoCard
	}
	return err
}

// save writes the loan and replaces its payments and rate history. The lender's statement is only ever imported.
func (s *Service) save(ctx context.Context, tx pgx.Tx, e *Emi) error {
	if err := s.insert(ctx, tx, e); err != nil {
		return err
	}
	b := &pgx.Batch{}
	b.Queue(`DELETE FROM ledger.emi_payments WHERE user_id = $1 AND emi_id = $2`, s.db.UserID, e.ID)
	b.Queue(`DELETE FROM ledger.emi_rates WHERE user_id = $1 AND emi_id = $2`, s.db.UserID, e.ID)
	b.Queue(`INSERT INTO ledger.emi_payments (user_id, emi_id, id, position, paid_at, kind, amount_paise, principal_paise, interest_paise, fees_paise, reduced_paise)
		SELECT $1, $2::text, x.id, a.n, x.date::timestamptz, x.kind, round(x.amount * 100), round(x.principal * 100), round(x.interest * 100),
			round(x.fees * 100), round(x.reduced * 100)
		FROM jsonb_array_elements($3::jsonb) WITH ORDINALITY a(v, n),
			jsonb_to_record(a.v) AS x(id text, date text, kind text, amount numeric, principal numeric, interest numeric, fees numeric, reduced numeric)`,
		s.db.UserID, e.ID, orEmpty(e.Payments))
	b.Queue(`INSERT INTO ledger.emi_rates (user_id, emi_id, position, from_day, rate)
		SELECT $1, $2::text, a.n, nullif(a.v->>'from', '')::date, (a.v->>'rate')::numeric FROM jsonb_array_elements($3::jsonb) WITH ORDINALITY a(v, n)`,
		s.db.UserID, e.ID, orEmpty(e.Rates))
	return tx.SendBatch(ctx, b).Close()
}

func orEmpty[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

// modify reads a loan with its row locked, lets change edit it and saves it when change says so.
func (s *Service) modify(ctx context.Context, id bson.ObjectID, change func(*Emi) (bool, error)) error {
	return s.db.Tx(ctx, func(tx pgx.Tx) error {
		var found bool
		if err := tx.QueryRow(ctx, `SELECT true FROM ledger.emis WHERE user_id = $1 AND id = $2 FOR UPDATE`, s.db.UserID, id).Scan(&found); err != nil {
			return err
		}
		e, err := s.get(ctx, id) // the lock holds writers off, so this read is the current loan
		if err != nil {
			return err
		}
		save, err := change(e)
		if err != nil || !save {
			return err
		}
		return s.save(ctx, tx, e)
	})
}

func (s *Service) List(ctx context.Context, now time.Time) ([]View, error) {
	all, err := s.all(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]View, len(all))
	for i, r := range all {
		out[i] = ViewOf(r.Emi, now)
		out[i].CardName = r.CardName
	}
	return out, nil
}

func (s *Service) Create(ctx context.Context, in Input) (*Emi, error) {
	e := &Emi{ID: bson.NewObjectID(), Name: trim(in.Name), Kind: in.Kind, Amount: in.Amount, DueDay: in.DueDay, Total: in.Total, Paid: in.Paid, Rate: in.Rate, Balance: in.Balance, Original: in.Original, CardID: in.CardID, RateType: in.RateType}
	if e.Kind == "card" {
		e.Total, e.Paid = 0, 0
	}
	return e, s.db.Tx(ctx, func(tx pgx.Tx) error { return s.insert(ctx, tx, e) })
}

// Update replaces the definition and keeps the payment history.
func (s *Service) Update(ctx context.Context, id bson.ObjectID, in Input) error {
	return s.modify(ctx, id, func(e *Emi) (bool, error) {
		e.Name, e.Kind, e.Amount, e.DueDay, e.Total, e.Paid = trim(in.Name), in.Kind, in.Amount, in.DueDay, in.Total, in.Paid
		if e.Rate != nil && in.Rate != nil && *e.Rate != *in.Rate { // keep the old rate in the history so a reset is visible
			if len(e.Rates) == 0 {
				e.Rates = []RateChange{{Rate: *e.Rate}}
			}
			e.Rates = append(e.Rates, RateChange{From: ist.Midnight(time.Now()).Format("2006-01-02"), Rate: *in.Rate})
		}
		e.Rate, e.Balance, e.Original, e.CardID, e.RateType = in.Rate, in.Balance, in.Original, in.CardID, in.RateType
		if e.Kind == "card" {
			e.Total, e.Paid = 0, 0
		}
		return true, nil
	})
}

func (s *Service) Delete(ctx context.Context, id bson.ObjectID) error {
	return s.db.One(ctx, `DELETE FROM ledger.emis WHERE user_id = $1 AND id = $2`, s.db.UserID, id)
}

// PaymentReq: kind "emi" records one ordinary instalment (split estimated); "extra" records what the user entered.
type PaymentReq struct {
	Kind     string  `json:"kind"`
	Amount   float64 `json:"amount"`
	Interest float64 `json:"interest"`
	Fees     float64 `json:"fees"`
}

// AddPayment applies a payment; the error text is safe to show for a 400.
func (s *Service) AddPayment(ctx context.Context, id bson.ObjectID, req PaymentReq) (msg string, err error) {
	err = s.modify(ctx, id, func(e *Emi) (bool, error) {
		p := Payment{ID: bson.NewObjectID().Hex(), Date: time.Now().UTC().Format(time.RFC3339), Kind: req.Kind}
		switch req.Kind {
		case "emi":
			p.Amount = e.Amount
			p.Principal, p.Interest = Split(e)
		case "extra":
			if req.Amount <= 0 || bad(req.Interest, req.Fees) || req.Interest+req.Fees > req.Amount {
				msg = "amount must be positive and cover interest and fees"
				return false, nil
			}
			p.Amount, p.Interest, p.Fees, p.Principal = req.Amount, req.Interest, req.Fees, r2(req.Amount-req.Interest-req.Fees)
		default:
			msg = "kind must be emi or extra"
			return false, nil
		}
		Apply(e, p)
		return true, nil
	})
	return msg, err
}

func (s *Service) UndoLast(ctx context.Context, id bson.ObjectID) (did bool, err error) {
	err = s.modify(ctx, id, func(e *Emi) (bool, error) {
		did = Undo(e)
		return did, nil
	})
	return did, err
}

// SetBalance reconciles the balance with a lender statement.
func (s *Service) SetBalance(ctx context.Context, id bson.ObjectID, balance float64) error {
	return s.db.One(ctx, `UPDATE ledger.emis SET balance_paise = round($3::numeric * 100) WHERE user_id = $1 AND id = $2`, s.db.UserID, id, r2(balance))
}

func (s *Service) Impact(ctx context.Context, id bson.ObjectID, extra float64) (map[string]any, error) {
	e, err := s.get(ctx, id)
	if err != nil {
		return nil, err
	}
	saved, months, left, ok := Impact(e, extra)
	if !ok {
		return map[string]any{"available": false}, nil
	}
	return map[string]any{"available": true, "interestSaved": saved, "monthsSaved": months, "monthsLeft": left}, nil
}

type Brief struct {
	Name   string  `json:"name"`
	Amount float64 `json:"amount"`
	DueDay int     `json:"dueDay"`
}

type Next struct {
	Name   string  `json:"name"`
	Amount float64 `json:"amount"`
	Days   int     `json:"days"`
}

type Summary struct {
	Monthly       float64 `json:"monthly" db:"monthly"`         // sum of active instalments
	Outstanding   float64 `json:"outstanding" db:"outstanding"` // amount left across active ones
	ActiveCount   int     `json:"activeCount" db:"active_count"`
	PaidSoFar     float64 `json:"paidSoFar" db:"paid_so_far"`
	PrincipalPaid float64 `json:"principalPaid" db:"principal_paid"`
	InterestPaid  float64 `json:"interestPaid" db:"interest_paid"` // interest and fees
	Active        []Brief `json:"active" db:"active"`
	Next          *Next   `json:"next,omitempty" db:"-"`
}

// Summary totals every EMI in one query; per-loan figures are not needed here. A loan with a tracked balance is active while it is
// above zero, otherwise while instalments remain. Paid so far is the logged payments, or instalments counted when none were logged.
func (s *Service) Summary(ctx context.Context, now time.Time) (*Summary, error) {
	out, err := db.Get[Summary](ctx, s.db, `
		WITH loan AS (
			SELECT e.name, e.amount_paise, e.due_day,
				CASE WHEN e.balance_paise IS NOT NULL THEN e.balance_paise > 0 ELSE e.paid < e.total END AS active,
				coalesce(e.balance_paise, e.amount_paise * (e.total - e.paid)) AS left_paise,
				coalesce(p.amount, e.amount_paise * e.paid) AS paid_paise, coalesce(p.principal, 0) AS principal, coalesce(p.interest, 0) AS interest
			FROM ledger.emis e
			LEFT JOIN LATERAL (SELECT sum(amount_paise) AS amount, sum(principal_paise) AS principal, sum(interest_paise + fees_paise) AS interest
				FROM ledger.emi_payments WHERE user_id = e.user_id AND emi_id = e.id) p ON true
			WHERE e.user_id = $1
		)
		SELECT coalesce(sum(amount_paise) FILTER (WHERE active), 0) / 100.0 AS monthly,
			coalesce(sum(left_paise) FILTER (WHERE active), 0) / 100.0 AS outstanding,
			count(*) FILTER (WHERE active) AS active_count,
			coalesce(sum(paid_paise), 0) / 100.0 AS paid_so_far,
			coalesce(sum(principal), 0) / 100.0 AS principal_paid,
			coalesce(sum(interest), 0) / 100.0 AS interest_paid,
			coalesce(json_agg(json_build_object('name', name, 'amount', amount_paise / 100.0, 'dueDay', due_day) ORDER BY name) FILTER (WHERE active), '[]') AS active
		FROM loan`, s.db.UserID)
	if err != nil {
		return nil, err
	}
	sort.SliceStable(out.Active, func(i, j int) bool {
		return ist.DaysUntil(out.Active[i].DueDay, now) < ist.DaysUntil(out.Active[j].DueDay, now)
	})
	if len(out.Active) > 0 {
		a := out.Active[0]
		out.Next = &Next{Name: a.Name, Amount: a.Amount, Days: ist.DaysUntil(a.DueDay, now)}
	}
	return &out, nil
}
