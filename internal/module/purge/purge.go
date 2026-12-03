// Package purge drops everything dated before a cut-off day: transactions and their raw messages, recorded net-worth months and daily
// snapshots. Account balances are kept exactly: the movement being deleted is first folded into each account's opening balance.
package purge

import (
	"context"
	"github.com/jackc/pgx/v5"
	"ledger-backend/internal/db"
	"net/http"
	"time"

	"ledger-backend/internal/httpx"
	"ledger-backend/internal/ist"
)

type Service struct{ db *db.DB }

func NewService(d *db.DB) *Service { return &Service{d} }

// Fold is how an account's opening moves so its balance stays the same. Paise.
type Fold struct {
	Account    string `json:"account"`
	Opening    int64  `json:"openingPaise"`
	NewOpening int64  `json:"newOpeningPaise"`
	Folded     int64  `json:"foldedPaise"` // net movement of the deleted transactions
}

// Report is what was (or, without apply, would be) removed.
type Report struct {
	Before       string `json:"before"`
	Applied      bool   `json:"applied"`
	Transactions int64  `json:"transactions"`
	Raw          int64  `json:"rawMessages"`
	NetWorth     int64  `json:"netWorthMonths"`
	Snapshots    int64  `json:"snapshots"`
	Accounts     []Fold `json:"accounts"`
}

// Run removes everything before the IST day `before` (YYYY-MM-DD). Without apply it only counts.
func (s *Service) Run(ctx context.Context, before string, apply bool) (*Report, error) {
	cut, err := time.ParseInLocation("2006-01-02", before, ist.Loc)
	if err != nil {
		return nil, err
	}
	var rep *Report
	// One snapshot for the sums and the deletes, and one commit: otherwise a failure or a late arrival could count old movement twice or lose it.
	err = pgx.BeginTxFunc(ctx, s.db.Pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead}, func(tx pgx.Tx) error {
		rep = &Report{Before: before, Applied: apply, Accounts: []Fold{}}
		type fold struct {
			ID      string
			Account string
			Opening int64
			Net     int64
		}
		rows, err := tx.Query(ctx, `SELECT a.id, a.name, a.opening_balance_paise,
				coalesce((SELECT sum(t.signed_paise) FROM ledger.transactions t
					WHERE t.user_id = a.user_id AND t.account_id = a.id AND t.received_at >= a.opening_at AND t.received_at < $2), 0)::bigint
			FROM ledger.accounts a WHERE a.user_id = $1 AND a.opening_at < $2 ORDER BY a.name`, s.db.UserID, cut)
		if err != nil {
			return err
		}
		folds, err := pgx.CollectRows(rows, pgx.RowToStructByPos[fold])
		if err != nil {
			return err
		}
		b := &pgx.Batch{}
		for _, f := range folds {
			rep.Accounts = append(rep.Accounts, Fold{Account: f.Account, Opening: f.Opening, NewOpening: f.Opening + f.Net, Folded: f.Net})
		}
		// The month holding the cut-off is kept.
		b.Queue(`SELECT (SELECT count(*) FROM ledger.transactions WHERE user_id = $1 AND received_at < $2),
				(SELECT count(*) FROM ledger.raw_transactions WHERE user_id = $1 AND received_at < $2),
				(SELECT count(*) FROM ledger.networth_months WHERE user_id = $1 AND month < date_trunc('month', $3::text::date)::date),
				(SELECT count(*) FROM ledger.daily_snapshots WHERE user_id = $1 AND day < $3::text::date)`, s.db.UserID, cut, before).
			QueryRow(func(row pgx.Row) error { return row.Scan(&rep.Transactions, &rep.Raw, &rep.NetWorth, &rep.Snapshots) })
		if apply {
			for _, f := range folds {
				b.Queue(`UPDATE ledger.accounts SET opening_balance_paise = $3, opening_at = $4 WHERE user_id = $1 AND id = $2`, s.db.UserID, f.ID, f.Opening+f.Net, cut)
			}
			b.Queue(`DELETE FROM ledger.transactions WHERE user_id = $1 AND received_at < $2`, s.db.UserID, cut)
			b.Queue(`DELETE FROM ledger.raw_transactions WHERE user_id = $1 AND received_at < $2`, s.db.UserID, cut)
			b.Queue(`DELETE FROM ledger.networth_months WHERE user_id = $1 AND month < date_trunc('month', $2::text::date)::date`, s.db.UserID, before)
			b.Queue(`DELETE FROM ledger.daily_snapshots WHERE user_id = $1 AND day < $2::text::date`, s.db.UserID, before)
		}
		return tx.SendBatch(ctx, b).Close()
	})
	if err != nil {
		return nil, err
	}
	return rep, nil
}

type Controller struct{ svc *Service }

func NewController(svc *Service) *Controller { return &Controller{svc} }

// Purge is POST /maintenance/purge {before: "2026-10-01", apply: false}. It only reports what would go unless apply is true.
func (c *Controller) Purge(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Before string `json:"before"`
		Apply  bool   `json:"apply"`
	}
	if !httpx.Decode(w, r, &req) {
		return
	}
	if _, err := time.Parse("2006-01-02", req.Before); err != nil {
		httpx.Err(w, 400, "before must be a date like 2026-10-01")
		return
	}
	rep, err := c.svc.Run(r.Context(), req.Before, req.Apply)
	if err != nil {
		httpx.Err(w, 500, "could not purge")
		return
	}
	httpx.WriteJSON(w, 200, rep)
}

func RegisterRoutes(mux *http.ServeMux, c *Controller, auth func(http.Handler) http.Handler) {
	mux.Handle("POST /maintenance/purge", auth(http.HandlerFunc(c.Purge)))
}
