package budgets

import (
	"context"
	"ledger-backend/internal/db"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"ledger-backend/internal/ist"
)

const Collection = "budgets"

// Alert levels: warn from 80% of the limit, over from 100%.
const (
	LevelOK   = "ok"
	LevelWarn = "warn"
	LevelOver = "over"
)

type Budget struct {
	ID         bson.ObjectID `json:"id" db:"id"`
	CategoryID bson.ObjectID `json:"category_id" db:"category_id"`
	LimitPaise int64         `json:"limit_paise" db:"limit_paise"`
}

// Status is a budget with this month's spending against it.
type Status struct {
	Budget
	SpentPaise int64   `json:"spent_paise" db:"spent_paise"`
	Ratio      float64 `json:"ratio" db:"-"` // spent / limit; above 1 once over
	Level      string  `json:"level" db:"-"`
}

type Service struct{ db *db.DB }

func NewService(d *db.DB) *Service { return &Service{d} }

// Set creates or replaces the monthly limit of a category in one atomic upsert. ErrNotFound when there is no such category.
func (s *Service) Set(ctx context.Context, cat bson.ObjectID, limit int64) error {
	_, err := s.db.Exec(ctx, `INSERT INTO ledger.budgets (user_id, id, category_id, limit_paise) VALUES ($1, $2, $3, $4)
		ON CONFLICT (user_id, category_id) DO UPDATE SET limit_paise = EXCLUDED.limit_paise`, s.db.UserID, bson.NewObjectID(), cat, limit)
	if db.IsMissingRef(err) {
		return db.ErrNotFound
	}
	return err
}

func (s *Service) Delete(ctx context.Context, cat bson.ObjectID) error {
	return s.db.One(ctx, `DELETE FROM ledger.budgets WHERE user_id = $1 AND category_id = $2`, s.db.UserID, cat)
}

func level(ratio float64) string {
	switch {
	case ratio >= 1:
		return LevelOver
	case ratio >= 0.8:
		return LevelWarn
	}
	return LevelOK
}

// Statuses is every budget with its spending so far this IST month, the most used first, split payments counted per category.
func (s *Service) Statuses(ctx context.Context, now time.Time) ([]Status, error) {
	start := ist.Midnight(now)
	start = time.Date(start.Year(), start.Month(), 1, 0, 0, 0, 0, ist.Loc)
	out, err := db.All[Status](ctx, s.db, `SELECT b.id, b.category_id, b.limit_paise, coalesce(sum(p.paise), 0)::bigint AS spent_paise
		FROM ledger.budgets b
		LEFT JOIN ledger.spend_parts p ON p.user_id = b.user_id AND p.category_id = b.category_id AND p.occurred_at >= $2 AND p.occurred_at < $3
		WHERE b.user_id = $1
		GROUP BY b.user_id, b.id
		ORDER BY coalesce(sum(p.paise), 0)::numeric / b.limit_paise DESC, b.id`, s.db.UserID, start, start.AddDate(0, 1, 0))
	for i := range out {
		out[i].Ratio = float64(out[i].SpentPaise) / float64(out[i].LimitPaise) // the table keeps limits above zero
		out[i].Level = level(out[i].Ratio)
	}
	return out, err
}
