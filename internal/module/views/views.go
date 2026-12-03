// Package views stores saved transaction searches, so they follow the user across devices.
package views

import (
	"context"
	"errors"
	"ledger-backend/internal/db"
	"log"
	"net/http"
	"strings"

	"go.mongodb.org/mongo-driver/v2/bson"

	"ledger-backend/internal/httpx"
)

var ErrInvalid = errors.New("invalid view")

// maxViews and the filter keys below bound what a view can hold; keys are the transactions list's query parameters.
const maxViews = 30

var filterKeys = map[string]bool{"q": true, "category_id": true, "account_id": true, "direction": true, "from": true, "to": true, "min": true, "max": true, "owed": true, "type": true}

type View struct {
	ID     bson.ObjectID     `db:"id" json:"id"`
	Name   string            `db:"name" json:"name"`
	Filter map[string]string `db:"filter" json:"filter"`
}

type Service struct{ db *db.DB }

func NewService(d *db.DB) *Service { return &Service{d} }

// Save stores the view under its name, replacing an older view of that name (one upsert, so a double click cannot make two).
func (s *Service) Save(ctx context.Context, name string, filter map[string]string) error {
	name = strings.TrimSpace(name)
	if name == "" || len(name) > 60 || len(filter) == 0 {
		return ErrInvalid
	}
	for k, v := range filter {
		if !filterKeys[k] || len(v) > 100 {
			return ErrInvalid
		}
	}
	// An existing name is always replaced; a new one only while there is room.
	err := s.db.One(ctx, `INSERT INTO ledger.saved_views (user_id, id, name, filter)
		SELECT $1, $2, $3::text, $4::jsonb WHERE (SELECT count(*) FROM ledger.saved_views WHERE user_id = $1 AND name <> $3::text) < $5
		ON CONFLICT (user_id, name) DO UPDATE SET filter = excluded.filter`, s.db.UserID, bson.NewObjectID(), name, filter, maxViews)
	if errors.Is(err, db.ErrNotFound) {
		return ErrInvalid
	}
	return err
}

func (s *Service) Delete(ctx context.Context, id bson.ObjectID) error {
	return s.db.One(ctx, `DELETE FROM ledger.saved_views WHERE user_id = $1 AND id = $2`, s.db.UserID, id)
}

func (s *Service) List(ctx context.Context) ([]View, error) {
	return db.All[View](ctx, s.db, `SELECT id, name, filter FROM ledger.saved_views WHERE user_id = $1 ORDER BY name`, s.db.UserID)
}

type Controller struct{ svc *Service }

func NewController(svc *Service) *Controller { return &Controller{svc} }

func (c *Controller) List(w http.ResponseWriter, r *http.Request) {
	vs, err := c.svc.List(r.Context())
	if err != nil {
		log.Printf("views: %v", err)
		httpx.Err(w, 500, "could not list views")
		return
	}
	httpx.WriteJSON(w, 200, vs)
}

func (c *Controller) Save(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name   string            `json:"name"`
		Filter map[string]string `json:"filter"`
	}
	if !httpx.Decode(w, r, &req) {
		return
	}
	switch err := c.svc.Save(r.Context(), req.Name, req.Filter); {
	case err == nil:
		w.WriteHeader(204)
	case errors.Is(err, ErrInvalid):
		httpx.Err(w, 400, "give the view a name and at least one filter (at most 30 views)")
	default:
		httpx.Err(w, 500, "could not save view")
	}
}

func (c *Controller) Delete(w http.ResponseWriter, r *http.Request) {
	id, ok := httpx.PathID(w, r)
	if !ok {
		return
	}
	switch err := c.svc.Delete(r.Context(), id); {
	case err == nil:
		w.WriteHeader(204)
	case errors.Is(err, db.ErrNotFound):
		httpx.Err(w, 404, "view not found")
	default:
		httpx.Err(w, 500, "could not delete view")
	}
}

func RegisterRoutes(mux *http.ServeMux, c *Controller, auth func(http.Handler) http.Handler) {
	mux.Handle("GET /views", auth(http.HandlerFunc(c.List)))
	mux.Handle("PUT /views", auth(http.HandlerFunc(c.Save)))
	mux.Handle("DELETE /views/{id}", auth(http.HandlerFunc(c.Delete)))
}
