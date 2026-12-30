// Sharing: the owner links a partner to their sign-in, and that person then sees and edits the owner's budget planner.
// Only /budget/ routes cross over; every other page of both accounts stays private.
package budgetplan

import (
	"context"
	"errors"
	"log"
	"net/http"

	"github.com/jackc/pgx/v5"

	"ledger-backend/internal/db"
	"ledger-backend/internal/httpx"
)

type guestKey struct{}

// isGuest says the request is a partner working in the owner's planner.
func isGuest(ctx context.Context) bool { v, _ := ctx.Value(guestKey{}).(bool); return v }

// sharedBy is the user who has linked the signed-in one as a partner; ok is false when nobody has.
func (s *Service) sharedBy(ctx context.Context) (owner int64, ok bool, err error) {
	// The one query that looks past this user's own rows: it reads only who has named them.
	err = s.db.QueryRow(ctx, `SELECT user_id FROM ledger.budget_members WHERE linked_user_id = $1 AND user_id <> $1 ORDER BY user_id LIMIT 1`, s.db.UserID).Scan(&owner)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, false, nil
	}
	return owner, err == nil, err
}

// Shared answers a user's /budget/ requests from the owner's planner when an owner has linked them, else from their own.
// apiOf is looked up on each request, so linking and unlinking take effect at once. s belongs to the signed-in user.
func Shared(s *Service, own http.Handler, apiOf func(userID int64) http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		owner, ok, err := s.sharedBy(r.Context())
		if err != nil {
			log.Printf("budgetplan: who shares: %v", err)
			httpx.Err(w, 503, "could not open the planner")
			return
		}
		if ok {
			if h := apiOf(owner); h != nil {
				h.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), guestKey{}, true)))
				return
			}
		}
		own.ServeHTTP(w, r)
	})
}

// Person is someone the planner can be shared with.
type Person struct {
	ID   int64  `json:"id" db:"id"`
	Name string `json:"name" db:"name"`
}

// People lists the other users of this app.
func (s *Service) People(ctx context.Context) ([]Person, error) {
	return db.All[Person](ctx, s.db, `SELECT id, name FROM ledger.users WHERE id <> $1 ORDER BY name`, s.db.UserID)
}
