package vendors

import (
	"errors"
	"io"
	"log"
	"net/http"
	"strings"

	"go.mongodb.org/mongo-driver/v2/bson"

	"ledger-backend/internal/db"
	"ledger-backend/internal/httpx"
)

type Controller struct{ svc *Service }

func NewController(svc *Service) *Controller { return &Controller{svc} }

func (c *Controller) fail(w http.ResponseWriter, err error, what string) {
	switch {
	case errors.Is(err, ErrInvalid):
		httpx.Err(w, 400, "invalid input")
	case errors.Is(err, db.ErrNotFound):
		httpx.Err(w, 404, "vendor not found")
	case errors.Is(err, ErrNoStore):
		httpx.Err(w, 503, err.Error())
	case db.IsDuplicate(err):
		httpx.Err(w, 409, "name or alias already used by a vendor")
	default:
		httpx.Err(w, 500, "could not "+what)
	}
}

func (c *Controller) Create(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name       string         `json:"name"`
		CategoryID *bson.ObjectID `json:"category_id"`
		Aliases    []string       `json:"aliases"`
	}
	if !httpx.Decode(w, r, &req) {
		return
	}
	v, err := c.svc.Create(r.Context(), req.Name, req.CategoryID, req.Aliases)
	if err != nil {
		c.fail(w, err, "create vendor")
		return
	}
	httpx.WriteJSON(w, 201, v)
}

func (c *Controller) List(w http.ResponseWriter, r *http.Request) {
	vs, err := c.svc.List(r.Context())
	if err != nil {
		c.fail(w, err, "list vendors")
		return
	}
	httpx.WriteJSON(w, 200, vs)
}

var sortFields = map[string]string{"name": "lower(name)", "created": "id"}

// Search is the Vendors page's list: POST {page, limit, search, sort:{field,dir}, filter:{category_id, category}}.
// sort.field is name | created; filter.category_id is a category id and filter.category is none | set.
func (c *Controller) Search(w http.ResponseWriter, r *http.Request) {
	var req httpx.PageQuery
	if !httpx.Decode(w, r, &req) {
		return
	}
	if msg := req.Check(10, 100); msg != "" {
		httpx.Err(w, 400, msg)
		return
	}
	sort, msg := req.SortBy(sortFields, "lower(name), id")
	if msg != "" {
		httpx.Err(w, 400, msg)
		return
	}
	f := PageFilter{Search: strings.TrimSpace(req.Search)}
	if s, _ := req.Filter["category_id"].(string); s != "" {
		id, err := bson.ObjectIDFromHex(s)
		if err != nil {
			httpx.Err(w, 400, "category_id is not a valid id")
			return
		}
		f.CategoryID = &id
	}
	if f.Category, _ = req.Filter["category"].(string); f.Category != "" && f.Category != "none" && f.Category != "set" {
		httpx.Err(w, 400, "category must be none or set")
		return
	}
	items, total, err := c.svc.Page(r.Context(), f, sort, req.Skip(), req.Limit)
	if err != nil {
		c.fail(w, err, "list vendors")
		return
	}
	httpx.WriteJSON(w, 200, req.Reply(items, total))
}

func (c *Controller) Update(w http.ResponseWriter, r *http.Request) {
	id, ok := httpx.PathID(w, r)
	if !ok {
		return
	}
	var req struct {
		Name       *string        `json:"name"`
		CategoryID *bson.ObjectID `json:"category_id"`
		Aliases    *[]string      `json:"aliases"`
		Location    *Location      `json:"location"` // nil leaves it; both coordinates null clears it
		Description *string        `json:"description"`
	}
	if !httpx.Decode(w, r, &req) {
		return
	}
	if err := c.svc.Update(r.Context(), id, req.Name, req.CategoryID, req.Aliases, req.Location, req.Description); err != nil {
		c.fail(w, err, "update vendor")
		return
	}
	w.WriteHeader(204)
}

const maxPhoto = 10 << 20

var photoTypes = map[string]bool{"image/png": true, "image/jpeg": true, "image/webp": true}

// SetPhoto takes the image as the raw body with its Content-Type (PNG, JPEG or WebP).
func (c *Controller) SetPhoto(w http.ResponseWriter, r *http.Request) {
	id, ok := httpx.PathID(w, r)
	if !ok {
		return
	}
	ctype := strings.TrimSpace(strings.Split(r.Header.Get("Content-Type"), ";")[0])
	if !photoTypes[ctype] {
		httpx.Err(w, 400, "use a PNG, JPEG or WebP image")
		return
	}
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxPhoto))
	if err != nil {
		httpx.Err(w, 413, "photos must be under 10 MB")
		return
	}
	if len(data) == 0 {
		httpx.Err(w, 400, "the file is empty")
		return
	}
	if err := c.svc.SetPhoto(r.Context(), id, ctype, data); err != nil {
		c.fail(w, err, "save photo")
		return
	}
	w.WriteHeader(204)
}

func (c *Controller) Photo(w http.ResponseWriter, r *http.Request) {
	id, ok := httpx.PathID(w, r)
	if !ok {
		return
	}
	body, err := c.svc.Photo(r.Context(), id)
	if err != nil {
		c.fail(w, err, "open photo")
		return
	}
	defer body.Close()
	// The URL stays the same when the photo is replaced, so the browser must ask again.
	w.Header().Set("Cache-Control", "private, no-cache")
	if _, err := io.Copy(w, body); err != nil {
		log.Printf("vendors: send photo: %v", err)
	}
}

func (c *Controller) DeletePhoto(w http.ResponseWriter, r *http.Request) {
	id, ok := httpx.PathID(w, r)
	if !ok {
		return
	}
	if err := c.svc.DeletePhoto(r.Context(), id); err != nil {
		c.fail(w, err, "delete photo")
		return
	}
	w.WriteHeader(204)
}

func (c *Controller) Delete(w http.ResponseWriter, r *http.Request) {
	id, ok := httpx.PathID(w, r)
	if !ok {
		return
	}
	if err := c.svc.Delete(r.Context(), id); err != nil {
		c.fail(w, err, "delete vendor")
		return
	}
	w.WriteHeader(204)
}

func (c *Controller) Merge(w http.ResponseWriter, r *http.Request) {
	id, ok := httpx.PathID(w, r)
	if !ok {
		return
	}
	var req struct {
		Into bson.ObjectID `json:"into"`
	}
	if !httpx.Decode(w, r, &req) {
		return
	}
	if err := c.svc.Merge(r.Context(), id, req.Into); err != nil {
		c.fail(w, err, "merge vendors")
		return
	}
	w.WriteHeader(204)
}

func (c *Controller) AddAlias(w http.ResponseWriter, r *http.Request) {
	id, ok := httpx.PathID(w, r)
	if !ok {
		return
	}
	var req struct {
		Alias string `json:"alias"`
	}
	if !httpx.Decode(w, r, &req) {
		return
	}
	if err := c.svc.AddAlias(r.Context(), id, req.Alias); err != nil {
		c.fail(w, err, "add alias")
		return
	}
	w.WriteHeader(204)
}

// Unmatched is the payees with no vendor yet, grouped, flagged and with a likely vendor each, plus vendors that look duplicated.
func (c *Controller) Unmatched(w http.ResponseWriter, r *http.Request) {
	u, err := c.svc.Unmatched(r.Context())
	if err != nil {
		c.fail(w, err, "list unmatched payees")
		return
	}
	httpx.WriteJSON(w, 200, u)
}

// Link puts the payments under keys on a vendor: POST {keys, vendor_id} for one that exists, or {keys, name, category_id} for a new one.
func (c *Controller) Link(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Keys       []string       `json:"keys"`
		VendorID   *bson.ObjectID `json:"vendor_id"`
		Name       string         `json:"name"`
		CategoryID *bson.ObjectID `json:"category_id"`
	}
	if !httpx.Decode(w, r, &req) {
		return
	}
	res, err := c.svc.Link(r.Context(), req.Keys, req.VendorID, req.Name, req.CategoryID)
	if errors.Is(err, db.ErrNotFound) {
		httpx.Err(w, 404, "nothing left to link: the vendor is gone or these payments were already linked")
		return
	}
	if err != nil {
		c.fail(w, err, "link payments")
		return
	}
	httpx.WriteJSON(w, 200, res)
}
