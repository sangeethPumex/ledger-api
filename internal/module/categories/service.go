package categories

import (
	"context"
	"strings"

	"go.mongodb.org/mongo-driver/v2/bson"

	"ledger-backend/internal/db"
)

type Service struct{ db *db.DB }

func NewService(ctx context.Context, d *db.DB) (*Service, error) {
	// Always present: the app links card payments through it.
	_, err := d.Exec(ctx, `INSERT INTO ledger.categories (user_id, id, name) VALUES ($1, $2, $3) ON CONFLICT (user_id, name) DO NOTHING`,
		d.UserID, bson.NewObjectID(), CardPayments)
	return &Service{d}, err
}

// CardPaymentsID is the id of the CardPayments category.
func (s *Service) CardPaymentsID(ctx context.Context) (id bson.ObjectID, err error) {
	err = s.db.QueryRow(ctx, `SELECT id FROM ledger.categories WHERE user_id = $1 AND name = $2`, s.db.UserID, CardPayments).Scan(&id)
	return id, err
}

// Exists reports whether a category with this id is there.
func (s *Service) Exists(ctx context.Context, id bson.ObjectID) (ok bool, err error) {
	err = s.db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM ledger.categories WHERE user_id = $1 AND id = $2)`, s.db.UserID, id).Scan(&ok)
	return ok, err
}

func (s *Service) Create(ctx context.Context, name, icon string) (*Category, error) {
	c := &Category{ID: bson.NewObjectID(), Name: strings.TrimSpace(name), Icon: icon}
	_, err := s.db.Exec(ctx, `INSERT INTO ledger.categories (user_id, id, name, icon) VALUES ($1, $2, $3, $4)`, s.db.UserID, c.ID, c.Name, c.Icon)
	if err != nil {
		return nil, err
	}
	return c, nil
}

// Update changes the name and/or the icon; nil leaves one alone and an empty icon removes it.
func (s *Service) Update(ctx context.Context, id bson.ObjectID, name, icon *string) error {
	if name == nil && icon == nil {
		return db.ErrNotFound
	}
	if name != nil {
		n := strings.TrimSpace(*name)
		name = &n
	}
	return s.db.One(ctx, `UPDATE ledger.categories SET name = coalesce($3, name), icon = coalesce($4, icon) WHERE user_id = $1 AND id = $2`,
		s.db.UserID, id, name, icon)
}

// Page is one page of categories whose name contains search (any case), plus the number matching.
func (s *Service) Page(ctx context.Context, search, order string, skip, limit int64) ([]Category, int64, error) {
	return db.Page[Category](ctx, s.db, `id, name, icon`, `ledger.categories WHERE user_id = $1 AND name ILIKE $2`, order, skip, limit,
		s.db.UserID, db.Like(search))
}

func (s *Service) List(ctx context.Context) ([]Category, error) {
	return db.All[Category](ctx, s.db, `SELECT id, name, icon FROM ledger.categories WHERE user_id = $1 ORDER BY name`, s.db.UserID)
}
