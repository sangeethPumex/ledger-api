package budgetplan

import (
	"errors"
	"log"
	"net/http"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"ledger-backend/internal/db"
	"ledger-backend/internal/httpx"
)

type Controller struct{ svc *Service }

func NewController(svc *Service) *Controller { return &Controller{svc} }

// fail replies for an error from the service and says whether it did.
func fail(w http.ResponseWriter, what string, err error) bool {
	switch {
	case err == nil:
		return false
	case errors.Is(err, db.ErrNotFound):
		httpx.Err(w, 404, "not found")
	case errors.Is(err, ErrNoHousehold), errors.Is(err, ErrExists), errors.Is(err, ErrTooMany),
		errors.Is(err, ErrLocked), errors.Is(err, ErrTooEarly), errors.Is(err, ErrTransition):
		httpx.Err(w, 409, err.Error())
	case errors.Is(err, ErrBadRef):
		httpx.Err(w, 400, err.Error())
	default:
		log.Printf("budgetplan: %s: %v", what, err)
		httpx.Err(w, 500, "could not "+what)
	}
	return true
}

func month(w http.ResponseWriter, r *http.Request) (string, bool) {
	m := r.PathValue("month")
	if !ParseMonth(m) {
		httpx.Err(w, 400, "month must look like 2027-01")
		return "", false
	}
	return m, true
}

func (c *Controller) getHousehold(w http.ResponseWriter, r *http.Request) {
	h, err := c.svc.Household(r.Context())
	if !fail(w, "load the household", err) {
		httpx.WriteJSON(w, 200, h)
	}
}

func (c *Controller) putHousehold(w http.ResponseWriter, r *http.Request) {
	var in HouseholdInput
	if !httpx.Decode(w, r, &in) {
		return
	}
	if msg := in.Clean(); msg != "" {
		httpx.Err(w, 400, msg)
		return
	}
	h, err := c.svc.SaveHousehold(r.Context(), in)
	if !fail(w, "save the household", err) {
		httpx.WriteJSON(w, 200, h)
	}
}

func (c *Controller) listPeople(w http.ResponseWriter, r *http.Request) {
	out, err := c.svc.People(r.Context())
	if !fail(w, "list people", err) {
		httpx.WriteJSON(w, 200, out)
	}
}

// listCategories is the planner owner's categories, which its lines point to.
func (c *Controller) listCategories(w http.ResponseWriter, r *http.Request) {
	out, err := c.svc.src.Cats.List(r.Context())
	if !fail(w, "list categories", err) {
		httpx.WriteJSON(w, 200, out)
	}
}

func (c *Controller) listAccounts(w http.ResponseWriter, r *http.Request) {
	out, err := c.svc.Accounts(r.Context())
	if !fail(w, "list accounts", err) {
		httpx.WriteJSON(w, 200, out)
	}
}

func (c *Controller) listVendors(w http.ResponseWriter, r *http.Request) {
	out, err := c.svc.Vendors(r.Context())
	if !fail(w, "list vendors", err) {
		httpx.WriteJSON(w, 200, out)
	}
}

func (c *Controller) putSalaryAccount(w http.ResponseWriter, r *http.Request) {
	slot := r.PathValue("slot")
	if slot != "a" && slot != "b" {
		httpx.Err(w, 400, "slot must be a or b")
		return
	}
	var in struct {
		AccountID *bson.ObjectID `json:"account_id"`
	}
	if !httpx.Decode(w, r, &in) {
		return
	}
	h, err := c.svc.SetSalaryAccount(r.Context(), slot, in.AccountID)
	if !fail(w, "save the salary account", err) {
		httpx.WriteJSON(w, 200, h)
	}
}

func (c *Controller) listPlans(w http.ResponseWriter, r *http.Request) {
	out, err := c.svc.Plans(r.Context())
	if !fail(w, "list plans", err) {
		httpx.WriteJSON(w, 200, out)
	}
}

func (c *Controller) createPlan(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Month string `json:"month"`
	}
	if !httpx.Decode(w, r, &req) {
		return
	}
	if !ParseMonth(req.Month) {
		httpx.Err(w, 400, "month must look like 2027-01")
		return
	}
	d, err := c.svc.CreatePlan(r.Context(), req.Month)
	if !fail(w, "create the plan", err) {
		httpx.WriteJSON(w, 201, d)
	}
}

func (c *Controller) getPlan(w http.ResponseWriter, r *http.Request) {
	m, ok := month(w, r)
	if !ok {
		return
	}
	d, err := c.svc.Plan(r.Context(), m)
	if !fail(w, "load the plan", err) {
		httpx.WriteJSON(w, 200, d)
	}
}

func (c *Controller) patchPlan(w http.ResponseWriter, r *http.Request) {
	m, ok := month(w, r)
	if !ok {
		return
	}
	var in PlanPatch
	if !httpx.Decode(w, r, &in) {
		return
	}
	if msg := in.Clean(); msg != "" {
		httpx.Err(w, 400, msg)
		return
	}
	d, err := c.svc.UpdatePlan(r.Context(), m, in)
	if !fail(w, "save the plan", err) {
		httpx.WriteJSON(w, 200, d)
	}
}

func (c *Controller) setStatus(w http.ResponseWriter, r *http.Request) {
	m, ok := month(w, r)
	if !ok {
		return
	}
	var req struct {
		Status string `json:"status"`
	}
	if !httpx.Decode(w, r, &req) {
		return
	}
	if req.Status != StatusDraft && req.Status != StatusFinalised && req.Status != StatusClosed {
		httpx.Err(w, 400, "status must be draft, finalised or closed")
		return
	}
	d, err := c.svc.SetStatus(r.Context(), m, req.Status, time.Now())
	if !fail(w, "change the plan's status", err) {
		httpx.WriteJSON(w, 200, d)
	}
}

func (c *Controller) listRevisions(w http.ResponseWriter, r *http.Request) {
	m, ok := month(w, r)
	if !ok {
		return
	}
	out, err := c.svc.Revisions(r.Context(), m)
	if !fail(w, "load the history", err) {
		httpx.WriteJSON(w, 200, out)
	}
}

func (c *Controller) copyPlan(w http.ResponseWriter, r *http.Request) {
	m, ok := month(w, r)
	if !ok {
		return
	}
	var req struct {
		From string `json:"from"`
	}
	if !httpx.Decode(w, r, &req) {
		return
	}
	if !ParseMonth(req.From) || req.From == m {
		httpx.Err(w, 400, "from must be another month, like 2026-12")
		return
	}
	d, err := c.svc.CopyFrom(r.Context(), m, req.From)
	if !fail(w, "copy the plan", err) {
		httpx.WriteJSON(w, 200, d)
	}
}

func (c *Controller) actuals(w http.ResponseWriter, r *http.Request) {
	m, ok := month(w, r)
	if !ok {
		return
	}
	out, err := c.svc.Actuals(r.Context(), m)
	if !fail(w, "load what was spent", err) {
		httpx.WriteJSON(w, 200, out)
	}
}

func (c *Controller) deletePlan(w http.ResponseWriter, r *http.Request) {
	m, ok := month(w, r)
	if !ok {
		return
	}
	if !fail(w, "delete the plan", c.svc.DeletePlan(r.Context(), m)) {
		w.WriteHeader(204)
	}
}

func (c *Controller) addLine(w http.ResponseWriter, r *http.Request) {
	m, ok := month(w, r)
	if !ok {
		return
	}
	var in LineInput
	if !httpx.Decode(w, r, &in) {
		return
	}
	if msg := in.Clean(); msg != "" {
		httpx.Err(w, 400, msg)
		return
	}
	l, err := c.svc.AddLine(r.Context(), m, in)
	if !fail(w, "add the line", err) {
		httpx.WriteJSON(w, 201, l)
	}
}

func (c *Controller) autofill(w http.ResponseWriter, r *http.Request) {
	m, ok := month(w, r)
	if !ok {
		return
	}
	d, err := c.svc.Autofill(r.Context(), m, time.Now())
	if !fail(w, "fill the plan", err) {
		httpx.WriteJSON(w, 200, d)
	}
}

func (c *Controller) putLine(w http.ResponseWriter, r *http.Request) {
	id, ok := httpx.PathID(w, r)
	if !ok {
		return
	}
	var in LineInput
	if !httpx.Decode(w, r, &in) {
		return
	}
	if msg := in.Clean(); msg != "" {
		httpx.Err(w, 400, msg)
		return
	}
	l, err := c.svc.UpdateLine(r.Context(), id, in)
	if !fail(w, "save the line", err) {
		httpx.WriteJSON(w, 200, l)
	}
}

func (c *Controller) deleteLine(w http.ResponseWriter, r *http.Request) {
	id, ok := httpx.PathID(w, r)
	if !ok {
		return
	}
	if !fail(w, "delete the line", c.svc.DeleteLine(r.Context(), id)) {
		w.WriteHeader(204)
	}
}

func RegisterRoutes(mux *http.ServeMux, c *Controller, auth func(http.Handler) http.Handler) {
	mux.Handle("GET /budget/household", auth(http.HandlerFunc(c.getHousehold)))
	mux.Handle("PUT /budget/household", auth(http.HandlerFunc(c.putHousehold)))
	mux.Handle("GET /budget/people", auth(http.HandlerFunc(c.listPeople)))
	mux.Handle("GET /budget/categories", auth(http.HandlerFunc(c.listCategories)))
	mux.Handle("GET /budget/accounts", auth(http.HandlerFunc(c.listAccounts)))
	mux.Handle("GET /budget/vendors", auth(http.HandlerFunc(c.listVendors)))
	mux.Handle("PUT /budget/members/{slot}/salary-account", auth(http.HandlerFunc(c.putSalaryAccount)))
	mux.Handle("GET /budget/plans", auth(http.HandlerFunc(c.listPlans)))
	mux.Handle("POST /budget/plans", auth(http.HandlerFunc(c.createPlan)))
	mux.Handle("GET /budget/plans/{month}", auth(http.HandlerFunc(c.getPlan)))
	mux.Handle("PATCH /budget/plans/{month}", auth(http.HandlerFunc(c.patchPlan)))
	mux.Handle("DELETE /budget/plans/{month}", auth(http.HandlerFunc(c.deletePlan)))
	mux.Handle("POST /budget/plans/{month}/lines", auth(http.HandlerFunc(c.addLine)))
	mux.Handle("POST /budget/plans/{month}/autofill", auth(http.HandlerFunc(c.autofill)))
	mux.Handle("PUT /budget/plans/{month}/status", auth(http.HandlerFunc(c.setStatus)))
	mux.Handle("GET /budget/plans/{month}/revisions", auth(http.HandlerFunc(c.listRevisions)))
	mux.Handle("POST /budget/plans/{month}/copy", auth(http.HandlerFunc(c.copyPlan)))
	mux.Handle("GET /budget/plans/{month}/actuals", auth(http.HandlerFunc(c.actuals)))
	mux.Handle("PUT /budget/lines/{id}", auth(http.HandlerFunc(c.putLine)))
	mux.Handle("DELETE /budget/lines/{id}", auth(http.HandlerFunc(c.deleteLine)))
}
