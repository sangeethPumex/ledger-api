// Package weddinglinks ties bank payments to wedding expenses, so wedding money can be told apart from everyday spending.
package weddinglinks

import (
	"context"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"go.mongodb.org/mongo-driver/v2/bson"

	"ledger-backend/internal/db"
	"ledger-backend/internal/httpx"
)

type Service struct{ db *db.DB }

func NewService(d *db.DB) *Service { return &Service{d} }

// Payment is one of the user's own linked bank payments.
type Payment struct {
	ID    string    `json:"id" db:"id"`
	Payee string    `json:"payee" db:"payee"`
	At    time.Time `json:"at" db:"at"`
	Paise int64     `json:"paise" db:"paise"`
}

// link accepts any money going out except a card bill, whose purchases are the real payments. A transfer is allowed: vendors are often paid that way.
func (s *Service) link(ctx context.Context, txn, expense bson.ObjectID) (bool, error) {
	tag, err := s.db.Exec(ctx, `INSERT INTO ledger.wedding_links (user_id, transaction_id, expense_id)
		SELECT user_id, id, $3 FROM ledger.transactions WHERE user_id = $1 AND id = $2 AND direction <> 'credit' AND type NOT IN ('card_bill_payment', 'income', 'refund')
		ON CONFLICT (user_id, transaction_id) DO UPDATE SET expense_id = excluded.expense_id`, s.db.UserID, txn, expense)
	return tag.RowsAffected() > 0, err
}

func (s *Service) unlink(ctx context.Context, txn bson.ObjectID) error {
	_, err := s.db.Exec(ctx, `DELETE FROM ledger.wedding_links WHERE user_id = $1 AND transaction_id = $2`, s.db.UserID, txn)
	return err
}

func (s *Service) payments(ctx context.Context, expense bson.ObjectID) ([]Payment, error) {
	rows, err := s.db.Query(ctx, `SELECT t.id, coalesce(v.name, nullif(t.raw_vendor, ''), nullif(t.upi_id, ''), 'Unknown') AS payee, t.occurred_at AS at, t.amount_paise AS paise
		FROM ledger.wedding_links l
		JOIN ledger.transactions t ON t.user_id = l.user_id AND t.id = l.transaction_id
		LEFT JOIN ledger.vendors v ON v.user_id = t.user_id AND v.id = t.vendor_id
		WHERE l.user_id = $1 AND l.expense_id = $2 ORDER BY t.occurred_at, t.id`, s.db.UserID, expense)
	if err != nil {
		return nil, err
	}
	out, err := pgx.CollectRows(rows, pgx.RowToStructByName[Payment])
	if out == nil {
		out = []Payment{}
	}
	return out, err
}

func (s *Service) sums(ctx context.Context, query string, args ...any) (map[string]int64, error) {
	rows, err := s.db.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	out := map[string]int64{}
	var key string
	var paise int64
	_, err = pgx.ForEachRow(rows, []any{&key, &paise}, func() error {
		out[key] = paise
		return nil
	})
	return out, err
}

// Totals is what this user's linked payments add up to, per expense.
func (s *Service) Totals(ctx context.Context) (map[string]int64, error) {
	return s.sums(ctx, `SELECT l.expense_id, sum(t.amount_paise)::bigint FROM ledger.wedding_links l
		JOIN ledger.transactions t ON t.user_id = l.user_id AND t.id = l.transaction_id
		WHERE l.user_id = $1 GROUP BY l.expense_id`, s.db.UserID)
}

// ByDay is the part of everyday spending that was really the wedding, per IST day in [from, to).
func (s *Service) ByDay(ctx context.Context, from, to time.Time) (map[string]int64, error) {
	return s.sums(ctx, `SELECT to_char(s.occurred_at AT TIME ZONE 'Asia/Kolkata', 'YYYY-MM-DD'), sum(s.paise)::bigint FROM ledger.spend s
		JOIN ledger.wedding_links l ON l.user_id = s.user_id AND l.transaction_id = s.id
		WHERE s.user_id = $1 AND s.occurred_at >= $2 AND s.occurred_at < $3 GROUP BY 1`, s.db.UserID, from.UTC(), to.UTC())
}

// Forget drops everyone's links to a deleted expense. Deliberately not filtered by user: the expense is shared.
func (s *Service) Forget(ctx context.Context, expense string) error {
	_, err := s.db.Exec(ctx, `DELETE FROM ledger.wedding_links WHERE expense_id = $1`, expense)
	return err
}

type status struct {
	http.ResponseWriter
	code int
}

func (s *status) WriteHeader(code int) { s.code = code; s.ResponseWriter.WriteHeader(code) }

// CleanUp wraps the planner's routes: once an expense is deleted its links go too, so those payments count as everyday spending again.
func (s *Service) CleanUp(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, ok := strings.CutPrefix(r.URL.Path, "/planner/expenses/")
		if r.Method != http.MethodDelete || !ok {
			h.ServeHTTP(w, r)
			return
		}
		rec := &status{w, 200}
		h.ServeHTTP(rec, r)
		if rec.code == 200 {
			if err := s.Forget(context.WithoutCancel(r.Context()), id); err != nil {
				log.Printf("wedding links: forget %s: %v", id, err)
			}
		}
	})
}

// RegisterRoutes serves the user's own links. changed is called after a write, so cached figures are worked out again.
func RegisterRoutes(mux *http.ServeMux, s *Service, changed func(), auth func(http.Handler) http.Handler) {
	fail := func(w http.ResponseWriter, err error) {
		log.Printf("wedding links: %v", err)
		httpx.Err(w, 500, "could not do that with the wedding links")
	}
	handle := func(pattern string, h http.HandlerFunc) { mux.Handle(pattern, auth(h)) }
	handle("GET /wedding-links", func(w http.ResponseWriter, r *http.Request) {
		expense, err := bson.ObjectIDFromHex(r.URL.Query().Get("expense_id"))
		if err != nil {
			httpx.Err(w, 400, "expense_id is not valid")
			return
		}
		out, err := s.payments(r.Context(), expense)
		if err != nil {
			fail(w, err)
			return
		}
		httpx.WriteJSON(w, 200, out)
	})
	handle("GET /wedding-links/totals", func(w http.ResponseWriter, r *http.Request) {
		out, err := s.Totals(r.Context())
		if err != nil {
			fail(w, err)
			return
		}
		httpx.WriteJSON(w, 200, out)
	})
	handle("PUT /wedding-links/{id}", func(w http.ResponseWriter, r *http.Request) {
		txn, ok := httpx.PathID(w, r)
		if !ok {
			return
		}
		var in struct {
			ExpenseID string `json:"expense_id"`
		}
		if !httpx.Decode(w, r, &in) {
			return
		}
		expense, err := bson.ObjectIDFromHex(in.ExpenseID)
		if err != nil {
			httpx.Err(w, 400, "expense_id is not valid")
			return
		}
		found, err := s.link(r.Context(), txn, expense)
		switch {
		case err != nil:
			fail(w, err)
		case !found:
			httpx.Err(w, 404, "no such outgoing payment")
		default:
			changed()
			httpx.WriteJSON(w, 200, map[string]string{"id": txn.Hex()})
		}
	})
	handle("DELETE /wedding-links/{id}", func(w http.ResponseWriter, r *http.Request) {
		txn, ok := httpx.PathID(w, r)
		if !ok {
			return
		}
		if err := s.unlink(r.Context(), txn); err != nil {
			fail(w, err)
			return
		}
		changed()
		httpx.WriteJSON(w, 200, map[string]string{"id": txn.Hex()})
	})
}
