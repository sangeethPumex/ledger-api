// Package debts holds money people owe the user that no bank payment backs (a GPay group, cash lent).
// It stays apart from transactions, so it never touches balances or spending.
package debts

import (
	"errors"
	"ledger-backend/internal/db"
	"net/http"
	"strings"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"ledger-backend/internal/httpx"
)

const Collection = "debts"

type Debt struct {
	ID          bson.ObjectID `json:"id" db:"id"`
	Person      string        `json:"person" db:"person"`
	Group       string        `json:"group,omitempty" db:"group_name"` // the UPI app's group name
	Source      string        `json:"source" db:"source"`              // GPay, PhonePe, Paytm, UPI, Cash, Other
	Note        string        `json:"note,omitempty" db:"note"`
	AmountPaise int64         `json:"amount_paise" db:"amount_paise"`
	PaidAt      *time.Time    `json:"paid_at,omitempty" db:"paid_at"`
	CreatedAt   time.Time     `json:"created_at" db:"created_at"`
}

type Input struct {
	Person, Group, Source, Note string
	AmountPaise                 int64
}

// Clean trims in and returns what is wrong with it, or "". Pure.
func Clean(in *Input) string {
	in.Person, in.Group, in.Source, in.Note = strings.TrimSpace(in.Person), strings.TrimSpace(in.Group), strings.TrimSpace(in.Source), strings.TrimSpace(in.Note)
	switch {
	case in.Person == "" || in.Source == "":
		return "person and source are required"
	case len(in.Person) > 60 || len(in.Group) > 60 || len(in.Source) > 30 || len(in.Note) > 300:
		return "text is too long"
	case in.AmountPaise <= 0:
		return "amount must be above zero"
	}
	return ""
}

type Service struct{ db *db.DB }

func NewService(d *db.DB) *Service { return &Service{d} }

type Controller struct{ svc *Service }

func NewController(svc *Service) *Controller { return &Controller{svc} }

func RegisterRoutes(mux *http.ServeMux, c *Controller, auth func(http.Handler) http.Handler) {
	mux.Handle("POST /debts", auth(http.HandlerFunc(c.create)))
	mux.Handle("GET /debts", auth(http.HandlerFunc(c.list)))
	mux.Handle("PATCH /debts/{id}", auth(http.HandlerFunc(c.setPaid)))
	mux.Handle("DELETE /debts/{id}", auth(http.HandlerFunc(c.delete)))
}

func (c *Controller) create(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Person      string `json:"person"`
		Group       string `json:"group"`
		Source      string `json:"source"`
		Note        string `json:"note"`
		AmountPaise int64  `json:"amount_paise"`
	}
	if !httpx.Decode(w, r, &req) {
		return
	}
	in := Input{req.Person, req.Group, req.Source, req.Note, req.AmountPaise}
	if msg := Clean(&in); msg != "" {
		httpx.Err(w, 400, msg)
		return
	}
	d := Debt{ID: bson.NewObjectID(), Person: in.Person, Group: in.Group, Source: in.Source, Note: in.Note, AmountPaise: in.AmountPaise, CreatedAt: time.Now().UTC()}
	pg := c.svc.db
	if _, err := pg.Exec(r.Context(), `INSERT INTO ledger.debts (user_id, id, person, group_name, source, note, amount_paise, created_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`, pg.UserID, d.ID, d.Person, d.Group, d.Source, d.Note, d.AmountPaise, d.CreatedAt); err != nil {
		httpx.Err(w, 500, "could not save")
		return
	}
	httpx.WriteJSON(w, 201, d)
}

func (c *Controller) list(w http.ResponseWriter, r *http.Request) {
	out, err := db.All[Debt](r.Context(), c.svc.db, `SELECT id, person, group_name, source, note, amount_paise, paid_at, created_at
		FROM ledger.debts WHERE user_id = $1 ORDER BY created_at DESC LIMIT 1000`, c.svc.db.UserID)
	if err != nil {
		httpx.Err(w, 500, "could not list")
		return
	}
	httpx.WriteJSON(w, 200, out)
}

// setPaid marks a debt paid (now) or unpaid again.
func (c *Controller) setPaid(w http.ResponseWriter, r *http.Request) {
	id, ok := httpx.PathID(w, r)
	if !ok {
		return
	}
	var req struct {
		Paid bool `json:"paid"`
	}
	if !httpx.Decode(w, r, &req) {
		return
	}
	var at *time.Time
	if req.Paid {
		now := time.Now().UTC()
		at = &now
	}
	switch err := c.svc.db.One(r.Context(), `UPDATE ledger.debts SET paid_at = $3 WHERE user_id = $1 AND id = $2`, c.svc.db.UserID, id, at); {
	case errors.Is(err, db.ErrNotFound):
		httpx.Err(w, 404, "not found")
	case err != nil:
		httpx.Err(w, 500, "could not update")
	default:
		w.WriteHeader(204)
	}
}

func (c *Controller) delete(w http.ResponseWriter, r *http.Request) {
	id, ok := httpx.PathID(w, r)
	if !ok {
		return
	}
	if _, err := c.svc.db.Exec(r.Context(), `DELETE FROM ledger.debts WHERE user_id = $1 AND id = $2`, c.svc.db.UserID, id); err != nil {
		httpx.Err(w, 500, "could not delete")
		return
	}
	w.WriteHeader(204)
}
