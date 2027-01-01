// The choices behind the money-flow view: which account pays a line, who it goes to, and where each salary lands.
package budgetplan

import (
	"context"

	"go.mongodb.org/mongo-driver/v2/bson"

	"ledger-backend/internal/db"
)

// Account is what the planner needs of a bank account: its label, never its balance.
type Account struct {
	ID    bson.ObjectID `json:"id" db:"id"`
	Name  string        `json:"name" db:"name"`
	Bank  string        `json:"bank" db:"bank"`
	Last4 string        `json:"last4" db:"last4"`
}

type Vendor struct {
	ID         bson.ObjectID  `json:"id" db:"id"`
	Name       string         `json:"name" db:"name"`
	CategoryID *bson.ObjectID `json:"category_id" db:"category_id"`
}

// Accounts lists the planner owner's accounts. A partner it is shared with gets only those the planner already uses.
func (s *Service) Accounts(ctx context.Context) ([]Account, error) {
	return db.All[Account](ctx, s.db, `SELECT id, name, bank, last4 FROM ledger.accounts a WHERE user_id = $1 AND (NOT $2::boolean
			OR EXISTS (SELECT 1 FROM ledger.budget_lines l WHERE l.user_id = a.user_id AND l.account_id = a.id)
			OR EXISTS (SELECT 1 FROM ledger.budget_members m WHERE m.user_id = a.user_id AND m.salary_account_id = a.id))
		ORDER BY name, id`, s.db.UserID, isGuest(ctx))
}

// Vendors lists the planner owner's vendors, with the same limit for a partner: who the owner pays is otherwise private.
func (s *Service) Vendors(ctx context.Context) ([]Vendor, error) {
	return db.All[Vendor](ctx, s.db, `SELECT id, name, category_id FROM ledger.vendors v WHERE user_id = $1 AND (NOT $2::boolean
			OR EXISTS (SELECT 1 FROM ledger.budget_lines l WHERE l.user_id = v.user_id AND l.vendor_id = v.id))
		ORDER BY name, id`, s.db.UserID, isGuest(ctx))
}

// SetSalaryAccount says which account a partner's salary lands in; nil clears it. ErrNotFound (no household), ErrBadRef.
func (s *Service) SetSalaryAccount(ctx context.Context, slot string, account *bson.ObjectID) (Household, error) {
	err := s.db.One(ctx, `UPDATE ledger.budget_members SET salary_account_id = $3 WHERE user_id = $1 AND slot = $2`, s.db.UserID, slot, account)
	if db.IsMissingRef(err) {
		return Household{}, ErrBadRef
	}
	if err != nil {
		return Household{}, err
	}
	return s.Household(ctx)
}
