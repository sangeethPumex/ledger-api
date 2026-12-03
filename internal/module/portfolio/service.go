package portfolio

import (
	"context"
	"errors"
	"ledger-backend/internal/db"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"golang.org/x/sync/errgroup"

	"ledger-backend/internal/module/accounts"
	"ledger-backend/internal/module/funds"
	"ledger-backend/internal/module/stocks"
)

type Service struct {
	db       *db.DB
	funds    *funds.Service
	stocks   *stocks.Service
	accounts *accounts.Service
}

func NewService(d *db.DB, f *funds.Service, st *stocks.Service, a *accounts.Service) *Service {
	return &Service{d, f, st, a}
}

// Overview is everything the portfolio page shows, from one read of each source, fetched concurrently.
type Overview struct {
	Allocation Allocation `json:"allocation"`
	Target     *Target    `json:"target,omitempty"`
	Returns    Returns    `json:"returns"`
	Sips       []SipCheck `json:"sips"`
}

func (s *Service) Overview(ctx context.Context, now time.Time) (*Overview, error) {
	var (
		fs      []funds.Fund
		p       *stocks.Portfolio
		accs    []accounts.View
		genius  *funds.GeniusSip
		target  *Target
		g, gctx = errgroup.WithContext(ctx)
	)
	g.Go(func() (err error) { fs, err = s.funds.All(gctx); return })
	g.Go(func() (err error) { p, err = s.stocks.Portfolio(gctx, now); return })
	g.Go(func() (err error) { accs, err = s.accounts.List(gctx); return })
	g.Go(func() (err error) { genius, err = s.funds.GeniusSip(gctx); return })
	g.Go(func() (err error) { target, err = s.Target(gctx); return })
	if err := g.Wait(); err != nil {
		return nil, err
	}
	var cash float64
	for _, a := range accs {
		cash += float64(a.BalancePaise) / 100
	}
	return &Overview{
		Allocation: Allocate(fs, p.Summary.Value, cash, target),
		Target:     target,
		Returns:    Rates(fs, p, now),
		Sips:       SipHealth(fs, genius, now),
	}, nil
}

// Target is the saved mix, nil when none was set.
func (s *Service) Target(ctx context.Context) (*Target, error) {
	t, err := db.Get[Target](ctx, s.db, `SELECT equity::float8 AS equity, debt::float8 AS debt, gold::float8 AS gold, cash::float8 AS cash
		FROM ledger.portfolio_targets WHERE user_id = $1`, s.db.UserID)
	if errors.Is(err, db.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &t, nil
}

// SetTarget saves the mix; nil removes it.
func (s *Service) SetTarget(ctx context.Context, t *Target) error {
	if t == nil {
		_, err := s.db.Exec(ctx, `DELETE FROM ledger.portfolio_targets WHERE user_id = $1`, s.db.UserID)
		return err
	}
	_, err := s.db.Exec(ctx, `INSERT INTO ledger.portfolio_targets (user_id, equity, debt, gold, cash) VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT (user_id) DO UPDATE SET equity = EXCLUDED.equity, debt = EXCLUDED.debt, gold = EXCLUDED.gold, cash = EXCLUDED.cash`,
		s.db.UserID, t.Equity, t.Debt, t.Gold, t.Cash)
	return err
}

// creditRe matches the SMS narrations of a dividend or interest credit.
const creditRe = `dividend|interest|int\.? ?(pd|paid|cr)`

// Income reads typed entries and matching income SMS from the start of last financial year. Both are summed in the database by month;
// only the 50 latest typed entries travel. A credit you both typed and received as an SMS counts twice, so type only what no SMS reports.
func (s *Service) Income(ctx context.Context, now time.Time) (*Income, error) {
	from := fyStart(now).AddDate(-1, 0, 0)
	var (
		rows    []row
		entries []Entry
		g, gctx = errgroup.WithContext(ctx)
	)
	g.Go(func() (err error) {
		rows, err = db.All[row](gctx, s.db, `
			SELECT to_char(day, 'YYYY-MM') AS ym, kind, sum(amount_paise) / 100.0 AS total
			FROM ledger.income WHERE user_id = $1 AND day >= $2::text::date GROUP BY 1, 2
			UNION ALL
			SELECT to_char(occurred_at AT TIME ZONE 'Asia/Kolkata', 'YYYY-MM'),
				CASE WHEN raw_vendor ~* 'dividend' THEN 'dividend' ELSE 'interest' END, sum(amount_paise) / 100.0
			FROM ledger.transactions WHERE user_id = $1 AND type = 'income' AND occurred_at >= $3 AND raw_vendor ~* $4 GROUP BY 1, 2`,
			s.db.UserID, from.Format("2006-01-02"), from, creditRe)
		return err
	})
	g.Go(func() (err error) {
		entries, err = db.All[Entry](gctx, s.db, `SELECT id, day::text AS day, kind, source, amount_paise / 100.0 AS amount
			FROM ledger.income WHERE user_id = $1 ORDER BY ledger.income.day DESC, id DESC LIMIT 50`, s.db.UserID)
		return err
	})
	if err := g.Wait(); err != nil {
		return nil, err
	}
	in := Summarize(rows, entries, now)
	return &in, nil
}

func (s *Service) AddEntry(ctx context.Context, in EntryInput) (*Entry, error) {
	e := &Entry{ID: bson.NewObjectID(), Date: in.Date, Kind: in.Kind, Source: in.Source, Amount: in.Amount}
	_, err := s.db.Exec(ctx, `INSERT INTO ledger.income (user_id, id, day, kind, source, amount_paise) VALUES ($1, $2, $3::text::date, $4, $5, round($6::numeric * 100))`,
		s.db.UserID, e.ID, e.Date, e.Kind, e.Source, e.Amount)
	return e, err
}

func (s *Service) DeleteEntry(ctx context.Context, id bson.ObjectID) error {
	return s.db.One(ctx, `DELETE FROM ledger.income WHERE user_id = $1 AND id = $2`, s.db.UserID, id)
}
