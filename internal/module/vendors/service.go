package vendors

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"go.mongodb.org/mongo-driver/v2/bson"

	"ledger-backend/internal/db"
)

var ErrInvalid = errors.New("invalid vendor")

// Files is where vendor photos live (an S3 bucket); *vehicles.Store fits.
type Files interface {
	Put(ctx context.Context, key, ctype string, data []byte) error
	Get(ctx context.Context, key string) (io.ReadCloser, error)
	Delete(ctx context.Context, keys ...string) error
}

var ErrNoStore = errors.New("file storage is not set up")

type Service struct {
	db *db.DB
	// Files stays a true nil without a bucket; photo endpoints then answer 503.
	Files Files
	// OnChange runs after any write that can change how transactions resolve.
	OnChange func(ctx context.Context)
}

func NewService(d *db.DB) *Service { return &Service{db: d} }

// cols reads a vendor with its aliases in the order they were added.
const cols = `id, name, category_id, lat, lng, description, photo <> '' AS has_photo, ARRAY(SELECT a.alias FROM ledger.vendor_aliases a
	WHERE a.user_id = v.user_id AND a.vendor_id = v.id ORDER BY a.position) AS aliases`

func (s *Service) changed(ctx context.Context) {
	if s.OnChange != nil {
		s.OnChange(ctx)
	}
}

func cleanAliases(in []string) []string {
	out := []string{}
	for _, a := range in {
		if a = Normalize(a); a != "" && !slices.Contains(out, a) {
			out = append(out, a)
		}
	}
	return out
}

// addAliases appends the ones the vendor lacks. An alias another vendor holds breaks the unique rule.
func addAliases(ctx context.Context, tx pgx.Tx, userID int64, id bson.ObjectID, aliases []string) error {
	_, err := tx.Exec(ctx, `INSERT INTO ledger.vendor_aliases (user_id, vendor_id, alias, position)
		SELECT $1, $2::text, a, n + coalesce((SELECT max(position) FROM ledger.vendor_aliases WHERE user_id = $1 AND vendor_id = $2::text), 0)
		FROM unnest($3::text[]) WITH ORDINALITY u(a, n)
		WHERE NOT EXISTS (SELECT 1 FROM ledger.vendor_aliases WHERE user_id = $1 AND vendor_id = $2::text AND alias = a)`, userID, id, aliases)
	return err
}

func (s *Service) Create(ctx context.Context, name string, cat *bson.ObjectID, aliases []string) (*Vendor, error) {
	v := &Vendor{ID: bson.NewObjectID(), Name: strings.TrimSpace(name), CategoryID: cat, Aliases: cleanAliases(aliases)}
	if v.Name == "" {
		return nil, ErrInvalid
	}
	err := s.db.Tx(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO ledger.vendors (user_id, id, name, category_id) VALUES ($1, $2, $3, $4)`, s.db.UserID, v.ID, v.Name, cat); err != nil {
			return err
		}
		return addAliases(ctx, tx, s.db.UserID, v.ID, v.Aliases)
	})
	if db.IsMissingRef(err) {
		return nil, ErrInvalid // no such category
	}
	if err != nil {
		return nil, err
	}
	s.changed(ctx)
	return v, nil
}

// Update changes whichever of name, category, aliases, location and description are non-nil. Aliases replace the whole list.
func (s *Service) Update(ctx context.Context, id bson.ObjectID, name *string, cat *bson.ObjectID, aliases *[]string, loc *Location, desc *string) error {
	if desc != nil {
		d := strings.TrimSpace(*desc)
		if len(d) > 2000 {
			return ErrInvalid
		}
		desc = &d
	}
	if name != nil {
		n := strings.TrimSpace(*name)
		if n == "" {
			return ErrInvalid
		}
		name = &n
	}
	if name == nil && cat == nil && aliases == nil && loc == nil && desc == nil {
		return ErrInvalid
	}
	if loc != nil && (loc.Lat == nil) != (loc.Lng == nil) || loc != nil && loc.Lat != nil && (*loc.Lat < -90 || *loc.Lat > 90 || *loc.Lng < -180 || *loc.Lng > 180) {
		return ErrInvalid
	}
	err := s.db.Tx(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE ledger.vendors SET name = coalesce($3, name), category_id = coalesce($4, category_id), description = coalesce($5, description) WHERE user_id = $1 AND id = $2`,
			s.db.UserID, id, name, cat, desc)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return db.ErrNotFound
		}
		if loc != nil {
			if _, err := tx.Exec(ctx, `UPDATE ledger.vendors SET lat = $3, lng = $4 WHERE user_id = $1 AND id = $2`, s.db.UserID, id, loc.Lat, loc.Lng); err != nil {
				return err
			}
		}
		if aliases == nil {
			return nil
		}
		if _, err := tx.Exec(ctx, `DELETE FROM ledger.vendor_aliases WHERE user_id = $1 AND vendor_id = $2`, s.db.UserID, id); err != nil {
			return err
		}
		return addAliases(ctx, tx, s.db.UserID, id, cleanAliases(*aliases))
	})
	if db.IsMissingRef(err) {
		return ErrInvalid
	}
	if err == nil {
		s.changed(ctx)
	}
	return err
}

func (s *Service) photoKey(ctx context.Context, id bson.ObjectID) (string, error) {
	if s.Files == nil {
		return "", ErrNoStore
	}
	var key string
	err := s.db.QueryRow(ctx, `SELECT photo FROM ledger.vendors WHERE user_id = $1 AND id = $2`, s.db.UserID, id).Scan(&key)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", db.ErrNotFound
	}
	return key, err
}

// SetPhoto stores the image under a new key (so browsers never keep a stale one) and drops the old one.
func (s *Service) SetPhoto(ctx context.Context, id bson.ObjectID, ctype string, data []byte) error {
	old, err := s.photoKey(ctx, id)
	if err != nil {
		return err
	}
	key := fmt.Sprintf("vendors/%s/%d", id.Hex(), time.Now().UnixMilli())
	if err := s.Files.Put(ctx, key, ctype, data); err != nil {
		return err
	}
	if err := s.db.One(ctx, `UPDATE ledger.vendors SET photo = $3 WHERE user_id = $1 AND id = $2`, s.db.UserID, id, key); err != nil {
		return err
	}
	if old != "" {
		if err := s.Files.Delete(ctx, old); err != nil {
			log.Printf("vendors: old photo %s left in the bucket: %v", old, err)
		}
	}
	return nil
}

// Photo opens the vendor's image; the caller closes it.
func (s *Service) Photo(ctx context.Context, id bson.ObjectID) (io.ReadCloser, error) {
	key, err := s.photoKey(ctx, id)
	if err != nil {
		return nil, err
	}
	if key == "" {
		return nil, db.ErrNotFound
	}
	return s.Files.Get(ctx, key)
}

func (s *Service) DeletePhoto(ctx context.Context, id bson.ObjectID) error {
	key, err := s.photoKey(ctx, id)
	if err != nil || key == "" {
		return err
	}
	if err := s.Files.Delete(ctx, key); err != nil {
		return err
	}
	return s.db.One(ctx, `UPDATE ledger.vendors SET photo = '' WHERE user_id = $1 AND id = $2`, s.db.UserID, id)
}

// Delete removes a vendor. Its transactions go back to review, unless another vendor still matches them.
func (s *Service) Delete(ctx context.Context, id bson.ObjectID) error {
	err := s.db.Tx(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE ledger.transactions SET vendor_id = NULL, category_id = NULL, needs_review = true, review_reason = 'unknown_vendor'
			WHERE user_id = $1 AND vendor_id = $2`, s.db.UserID, id); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `DELETE FROM ledger.vendors WHERE user_id = $1 AND id = $2`, s.db.UserID, id)
		if err == nil && tag.RowsAffected() == 0 {
			return db.ErrNotFound
		}
		return err
	})
	if err == nil {
		s.changed(ctx)
	}
	return err
}

// Merge folds vendor `from` into `into` ("SWIGGY" into "Swiggy Instamart"): its transactions move over, and its name and aliases become aliases
// of the target so later messages still resolve. All of it commits together or not at all, so a failure halfway never leaves
// transactions pointing at a deleted vendor. The target's category then reaches the moved transactions via OnChange.
func (s *Service) Merge(ctx context.Context, from, into bson.ObjectID) error {
	if from == into {
		return ErrInvalid
	}
	err := s.db.Tx(ctx, func(tx pgx.Tx) error {
		var name string
		var aliases []string
		// FOR UPDATE keeps a second merge of the same vendor waiting.
		if err := tx.QueryRow(ctx, `SELECT name, ARRAY(SELECT alias FROM ledger.vendor_aliases WHERE user_id = $1 AND vendor_id = $2 ORDER BY position)
			FROM ledger.vendors WHERE user_id = $1 AND id = $2 FOR UPDATE`, s.db.UserID, from).Scan(&name, &aliases); err != nil {
			return err
		}
		var found bool
		if err := tx.QueryRow(ctx, `SELECT true FROM ledger.vendors WHERE user_id = $1 AND id = $2 FOR UPDATE`, s.db.UserID, into).Scan(&found); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE ledger.transactions SET vendor_id = $3 WHERE user_id = $1 AND vendor_id = $2`, s.db.UserID, from, into); err != nil {
			return err
		}
		// Delete first: aliases are unique across vendors, so the target cannot take them while the source still holds them.
		if _, err := tx.Exec(ctx, `DELETE FROM ledger.vendors WHERE user_id = $1 AND id = $2`, s.db.UserID, from); err != nil {
			return err
		}
		return addAliases(ctx, tx, s.db.UserID, into, cleanAliases(append(aliases, name)))
	})
	if err == nil {
		s.changed(ctx)
	}
	return err
}

func (s *Service) AddAlias(ctx context.Context, id bson.ObjectID, alias string) error {
	a := Normalize(alias)
	if a == "" {
		return ErrInvalid
	}
	err := s.db.Tx(ctx, func(tx pgx.Tx) error { return addAliases(ctx, tx, s.db.UserID, id, []string{a}) })
	if db.IsMissingRef(err) {
		return db.ErrNotFound
	}
	if err == nil {
		s.changed(ctx)
	}
	return err
}

func (s *Service) List(ctx context.Context) ([]Vendor, error) {
	return db.All[Vendor](ctx, s.db, `SELECT `+cols+` FROM ledger.vendors v WHERE user_id = $1 ORDER BY name`, s.db.UserID)
}

// PageFilter narrows a vendor page. Zero values mean "any".
type PageFilter struct {
	Search     string
	CategoryID *bson.ObjectID
	// Category: "" any, "none" only vendors without one, "set" only vendors with one. Ignored when CategoryID is set.
	Category string
}

// Page is one page of vendors plus the number matching the filter.
func (s *Service) Page(ctx context.Context, f PageFilter, order string, skip, limit int64) ([]Vendor, int64, error) {
	where, args := `ledger.vendors v WHERE user_id = $1`, []any{s.db.UserID}
	if f.Search != "" {
		args = append(args, db.Like(f.Search))
		where += ` AND (name ILIKE $2 OR EXISTS (SELECT 1 FROM ledger.vendor_aliases a WHERE a.user_id = v.user_id AND a.vendor_id = v.id AND a.alias ILIKE $2))`
	}
	switch {
	case f.CategoryID != nil:
		args = append(args, *f.CategoryID)
		where += fmt.Sprintf(` AND category_id = $%d`, len(args))
	case f.Category == "none":
		where += ` AND category_id IS NULL`
	case f.Category == "set":
		where += ` AND category_id IS NOT NULL`
	}
	return db.Page[Vendor](ctx, s.db, cols, where, order, skip, limit, args...)
}

// Match returns the first vendor whose name equals name or whose alias occurs
// in any of texts. nil means unknown. A short alias matches broadly, so use
// specific ones (a full UPI id, not "ola").
func (s *Service) Match(ctx context.Context, name string, texts ...string) (*Vendor, error) {
	all, err := s.List(ctx)
	if err != nil {
		return nil, err
	}
	return MatchIn(all, name, texts...), nil
}

// MatchIn is Match over vendors already loaded, so a batch of transactions reads the vendors once instead of once each. Pure.
func MatchIn(all []Vendor, name string, texts ...string) *Vendor {
	name = Normalize(name)
	key := Key(name) // "TransAsia" is the vendor "TRANS ASIA"
	if len(key) < minAlias {
		key = ""
	}
	lower := make([]string, len(texts))
	for i, t := range texts {
		lower[i] = strings.ToLower(t)
	}
	for i := range all {
		v := &all[i]
		if name != "" && Normalize(v.Name) == name || key != "" && Key(v.Name) == key {
			return v
		}
		for _, a := range v.Aliases {
			if key != "" && Key(a) == key {
				return v
			}
			for _, t := range lower {
				if strings.Contains(t, a) {
					return v
				}
			}
		}
	}
	return nil
}
