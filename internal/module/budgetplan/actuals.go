// What a month really cost, for Plan vs Actual. Totals only, from the planner owner's own transactions: a partner's are
// never read, and no payee or single payment leaves here.
package budgetplan

import (
	"context"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"ledger-backend/internal/db"
	"ledger-backend/internal/ist"
)

// Kinds of actual spending, matching the groups of a plan.
const (
	ActualSpend      = "spend"
	ActualInvestment = "investment"
	ActualWedding    = "wedding" // linked to a wedding expense, so kept out of the ordinary categories
)

type ActualCategory struct {
	CategoryID *bson.ObjectID `json:"category_id" db:"category_id"` // nil: not categorised
	Name       string         `json:"name" db:"name"`
	Kind       string         `json:"kind" db:"-"`
	Wedding    bool           `json:"-" db:"wedding"`
	Paise      int64          `json:"paise" db:"paise"`
}

type Actuals struct {
	Month      string           `json:"month"`
	Categories []ActualCategory `json:"categories"`
	// Money paid towards card bills. It settles purchases that are already counted by category, so it is never added to them.
	CardBillsPaise int64 `json:"card_bills_paise"`
}

func kindOf(name string, wedding bool) string {
	switch {
	case wedding:
		return ActualWedding
	case investNames.MatchString(name):
		return ActualInvestment
	}
	return ActualSpend
}

// Actuals reads one month (YYYY-MM) in India's time. It works whether or not the month has a plan.
func (s *Service) Actuals(ctx context.Context, month string) (Actuals, error) {
	start, err := time.ParseInLocation("2006-01", month, ist.Loc)
	if err != nil {
		return Actuals{}, err
	}
	from, to := start.UTC(), start.AddDate(0, 1, 0).UTC()
	out := Actuals{Month: month}
	out.Categories, err = db.All[ActualCategory](ctx, s.db, `SELECT p.category_id, coalesce(c.name, '') AS name,
			EXISTS (SELECT 1 FROM ledger.wedding_links w WHERE w.user_id = p.user_id AND w.transaction_id = p.id) AS wedding, sum(p.paise)::bigint AS paise
		FROM ledger.spend_parts p
		LEFT JOIN ledger.categories c ON c.user_id = p.user_id AND c.id = p.category_id
		WHERE p.user_id = $1 AND p.occurred_at >= $2 AND p.occurred_at < $3
		GROUP BY 1, 2, 3 ORDER BY 4 DESC, 2`, s.db.UserID, from, to)
	if err != nil {
		return Actuals{}, err
	}
	for i := range out.Categories {
		c := &out.Categories[i]
		c.Kind = kindOf(c.Name, c.Wedding)
	}
	// Both ways a bill gets recorded, as the cards page counts them: a bank debit marked as a bill payment, and one entered by hand.
	err = s.db.QueryRow(ctx, `SELECT (
			coalesce((SELECT sum(amount_paise) FROM ledger.transactions WHERE user_id = $1 AND occurred_at >= $2 AND occurred_at < $3
				AND type = 'card_bill_payment' AND direction <> 'credit'), 0)
			+ coalesce((SELECT sum(amount_paise) FROM ledger.card_payments WHERE user_id = $1 AND paid_at >= $2 AND paid_at < $3), 0))::bigint`,
		s.db.UserID, from, to).Scan(&out.CardBillsPaise)
	return out, err
}
