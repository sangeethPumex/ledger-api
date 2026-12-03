package funds

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
	"go.mongodb.org/mongo-driver/v2/bson"
)

// Money is paise in Postgres and rupees in this module; the queries convert both ways. A fund's SIP, its changes and its booked
// instalments come back with it as JSON, so one query reads any number of funds.
const cols = `f.id, f.code, f.name, f.fund_house, f.platform, coalesce(f.account_id, '') AS account_id, f.type, f.membership,
	f.units::float8 AS units, f.avg_nav::float8 AS avg_nav, f.invested_paise / 100.0 AS invested, f.nav::float8 AS nav,
	coalesce(f.nav_date::text, '') AS nav_date,
	CASE WHEN f.sip_amount_paise IS NOT NULL THEN json_build_object('amount', f.sip_amount_paise / 100.0, 'day', f.sip_day, 'status', f.sip_status) END AS sip,
	f.status, coalesce(f.joined_on::text, '') AS joined_on, coalesce(f.exited_on::text, '') AS exited_on, f.proceeds_paise / 100.0 AS proceeds,
	(SELECT json_agg(json_build_object('date', i.day, 'amount', i.amount_paise / 100.0) ORDER BY i.position)
	   FROM ledger.fund_instalments i WHERE i.user_id = f.user_id AND i.fund_id = f.id) AS instalments,
	(SELECT json_agg(json_build_object('date', c.day, 'from', c.from_paise / 100.0, 'to', c.to_paise / 100.0) ORDER BY c.position)
	   FROM ledger.sip_changes c WHERE c.user_id = f.user_id AND c.fund_id = f.id) AS changes`

type querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// read returns the user's funds; tail narrows and orders them, its parameters numbered from $2.
func (s *Service) read(ctx context.Context, q querier, tail string, args ...any) ([]Fund, error) {
	rows, err := q.Query(ctx, `SELECT `+cols+` FROM ledger.funds f WHERE f.user_id = $1 `+tail, append([]any{s.db.UserID}, args...)...)
	if err != nil {
		return nil, err
	}
	type row struct {
		Fund
		Changes []SipChange `db:"changes"` // Sip hides these from JSON, so they travel apart
	}
	got, err := pgx.CollectRows(rows, pgx.RowToStructByNameLax[row])
	if err != nil {
		return nil, err
	}
	out := make([]Fund, len(got))
	for i, r := range got {
		if r.Sip != nil {
			r.Sip.Changes = r.Changes
		}
		out[i] = r.Fund
	}
	return out, nil
}

// All lists every fund, exited ones too, by name.
func (s *Service) All(ctx context.Context) ([]Fund, error) {
	return s.read(ctx, s.db, `ORDER BY f.name, f.id`)
}

func (s *Service) one(ctx context.Context, q querier, id bson.ObjectID, lock string) (*Fund, error) {
	fs, err := s.read(ctx, q, `AND f.id = $2 `+lock, id)
	if err == nil && len(fs) == 0 {
		err = pgx.ErrNoRows
	}
	if err != nil {
		return nil, err
	}
	return &fs[0], nil
}

func (s *Service) get(ctx context.Context, id bson.ObjectID) (*Fund, error) {
	return s.one(ctx, s.db, id, "")
}

// modify locks one fund, lets change work on it and saves it when change says so, all in one database transaction.
func (s *Service) modify(ctx context.Context, id bson.ObjectID, change func(*Fund) bool) (changed bool, err error) {
	err = s.db.Tx(ctx, func(tx pgx.Tx) error {
		f, err := s.one(ctx, tx, id, "FOR UPDATE")
		if err != nil {
			return err
		}
		if changed = change(f); !changed {
			return nil
		}
		return s.save(ctx, tx, f)
	})
	return changed && err == nil, err
}

// save writes a fund with its instalments and SIP changes, replacing what was there.
func (s *Service) save(ctx context.Context, tx pgx.Tx, f *Fund) error {
	var amount *float64
	var day *int
	status := ""
	var changes []SipChange
	if f.Sip != nil {
		amount, day, status, changes = &f.Sip.Amount, &f.Sip.Day, f.Sip.Status, f.Sip.Changes
	}
	b := &pgx.Batch{}
	b.Queue(`INSERT INTO ledger.funds (user_id, id, code, name, fund_house, platform, account_id, type, membership, units, avg_nav, invested_paise,
			nav, nav_date, sip_amount_paise, sip_day, sip_status, status, joined_on, exited_on, proceeds_paise)
		VALUES ($1, $2, $3, $4, $5, $6, nullif($7, ''), $8, $9, $10, $11, round($12::numeric * 100), $13, nullif($14, '')::date,
			round($15::numeric * 100), $16, $17, $18, nullif($19, '')::date, nullif($20, '')::date, round($21::numeric * 100))
		ON CONFLICT (user_id, id) DO UPDATE SET code = EXCLUDED.code, name = EXCLUDED.name, fund_house = EXCLUDED.fund_house,
			platform = EXCLUDED.platform, account_id = EXCLUDED.account_id, type = EXCLUDED.type, membership = EXCLUDED.membership,
			units = EXCLUDED.units, avg_nav = EXCLUDED.avg_nav, invested_paise = EXCLUDED.invested_paise, nav = EXCLUDED.nav,
			nav_date = EXCLUDED.nav_date, sip_amount_paise = EXCLUDED.sip_amount_paise, sip_day = EXCLUDED.sip_day,
			sip_status = EXCLUDED.sip_status, status = EXCLUDED.status, joined_on = EXCLUDED.joined_on, exited_on = EXCLUDED.exited_on,
			proceeds_paise = EXCLUDED.proceeds_paise`,
		s.db.UserID, f.ID, f.Code, f.Name, f.FundHouse, f.Platform, f.AccountID, f.Type, f.Membership, f.Units, f.AvgNav, f.Invested,
		f.Nav, f.NavDate, amount, day, status, f.Status, f.JoinedAt, f.ExitedAt, f.Proceeds)
	b.Queue(`DELETE FROM ledger.fund_instalments WHERE user_id = $1 AND fund_id = $2`, s.db.UserID, f.ID)
	for i, in := range f.Instalments {
		b.Queue(`INSERT INTO ledger.fund_instalments (user_id, fund_id, position, day, amount_paise) VALUES ($1, $2, $3, $4::text::date, round($5::numeric * 100))`,
			s.db.UserID, f.ID, i, in.Date, in.Amount)
	}
	queueChanges(b, s.db.UserID, &f.ID, changes)
	return tx.SendBatch(ctx, b).Close()
}

// queueChanges replaces the SIP history of one fund, or of the Genius basket when fund is nil.
func queueChanges(b *pgx.Batch, userID int64, fund *bson.ObjectID, changes []SipChange) {
	b.Queue(`DELETE FROM ledger.sip_changes WHERE user_id = $1 AND fund_id IS NOT DISTINCT FROM $2`, userID, fund)
	for i, c := range changes {
		b.Queue(`INSERT INTO ledger.sip_changes (user_id, fund_id, position, day, from_paise, to_paise)
			VALUES ($1, $2, $3, $4::text::date, round($5::numeric * 100), round($6::numeric * 100))`, userID, fund, i, c.Date, c.From, c.To)
	}
}

const geniusSQL = `SELECT g.amount_paise / 100.0 AS amount, g.day, g.status, coalesce(g.account_id, '') AS account_id,
	(SELECT json_agg(json_build_object('date', c.day, 'from', c.from_paise / 100.0, 'to', c.to_paise / 100.0) ORDER BY c.position)
	   FROM ledger.sip_changes c WHERE c.user_id = g.user_id AND c.fund_id IS NULL) AS changes
	FROM ledger.genius_sips g WHERE g.user_id = $1`

func readGenius(ctx context.Context, q querier, userID int64, lock string) (*GeniusSip, error) {
	rows, err := q.Query(ctx, geniusSQL+" "+lock, userID)
	if err != nil {
		return nil, err
	}
	got, err := pgx.CollectRows(rows, pgx.RowToAddrOfStructByNameLax[GeniusSip])
	if err != nil || len(got) == 0 {
		return nil, err
	}
	return got[0], nil
}

// GeniusSip returns the basket SIP, nil when none is set.
func (s *Service) GeniusSip(ctx context.Context) (*GeniusSip, error) {
	return readGenius(ctx, s.db, s.db.UserID, "")
}

// SetGeniusSip stores the basket SIP; nil removes it, history and all.
func (s *Service) SetGeniusSip(ctx context.Context, g *GeniusSip) error {
	return s.db.Tx(ctx, func(tx pgx.Tx) error {
		b := &pgx.Batch{}
		if g == nil {
			b.Queue(`DELETE FROM ledger.genius_sips WHERE user_id = $1`, s.db.UserID)
			queueChanges(b, s.db.UserID, nil, nil)
			return tx.SendBatch(ctx, b).Close()
		}
		prev, err := readGenius(ctx, tx, s.db.UserID, "FOR UPDATE")
		if err != nil {
			return err
		}
		if prev != nil {
			Carry(&prev.Sip, &g.Sip, time.Now())
		}
		b.Queue(`INSERT INTO ledger.genius_sips (user_id, amount_paise, day, status, account_id) VALUES ($1, round($2::numeric * 100), $3, $4, nullif($5, ''))
			ON CONFLICT (user_id) DO UPDATE SET amount_paise = EXCLUDED.amount_paise, day = EXCLUDED.day, status = EXCLUDED.status,
				account_id = EXCLUDED.account_id`, s.db.UserID, g.Amount, g.Day, g.Status, g.AccountID)
		queueChanges(b, s.db.UserID, nil, g.Changes)
		return tx.SendBatch(ctx, b).Close()
	})
}
