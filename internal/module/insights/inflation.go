package insights

import (
	"context"
	"ledger-backend/internal/db"
	"math"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"ledger-backend/internal/ist"
)

// RealMover is one category's last three full months against the three months before them.
// The frontend splits the change into price (the inflation over that gap) and volume (what is left).
type RealMover struct {
	CategoryID *bson.ObjectID `json:"category_id,omitempty" db:"category_id"`
	Name       string         `json:"name" db:"name"`
	Paise      int64          `json:"paise" db:"paise"`
	PrevPaise  int64          `json:"prev_paise" db:"prev_paise"` // the three months before
}

// Inflation is the price rise assumed for every category between the two windows (the yearly rate scaled to three months).
// There is no CPI feed, so the yearly rate is one configured number.
type Inflation struct {
	Pct    float64     `json:"pct"`        // over the three months between the windows
	Yearly float64     `json:"yearly_pct"` // the configured yearly rate
	Movers []RealMover `json:"movers"`
}

// inflation groups two three-month windows by category in one pass, the biggest eight first. Categories with no spend in the earlier window are left
// out: there is nothing to compare.
func (s *Service) inflation(ctx context.Context, now time.Time) (*Inflation, error) {
	n := now.In(ist.Loc)
	cur := time.Date(n.Year(), n.Month(), 1, 0, 0, 0, 0, ist.Loc)
	recent, priorFrom, priorTo := cur.AddDate(0, -3, 0), cur.AddDate(0, -6, 0), cur.AddDate(0, -3, 0)
	movers, err := db.All[RealMover](ctx, s.db, `SELECT p.category_id, coalesce(c.name, 'Uncategorised') AS name,
			coalesce(sum(p.paise) FILTER (WHERE p.occurred_at >= $4), 0)::bigint AS paise,
			coalesce(sum(p.paise) FILTER (WHERE p.occurred_at < $3), 0)::bigint AS prev_paise
		FROM ledger.spend_parts p LEFT JOIN ledger.categories c ON c.user_id = p.user_id AND c.id = p.category_id
		WHERE p.user_id = $1 AND p.occurred_at >= $2 AND p.occurred_at < $5 AND (p.occurred_at < $3 OR p.occurred_at >= $4)
		GROUP BY p.category_id, c.name
		HAVING sum(p.paise) FILTER (WHERE p.occurred_at < $3) > 0
		ORDER BY sum(p.paise) DESC, p.category_id LIMIT 8`, s.db.UserID, priorFrom.UTC(), priorTo.UTC(), recent.UTC(), cur.UTC())
	if err != nil {
		return nil, err
	}
	return &Inflation{Pct: (math.Pow(1+s.inflationPct/100, 0.25) - 1) * 100, Yearly: s.inflationPct, Movers: movers}, nil
}
