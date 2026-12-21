package cardimport

import (
	"errors"
	"io"
	"log"
	"net/http"

	"ledger-backend/internal/db"
	"ledger-backend/internal/httpx"
)

const maxUpload = 10 << 20

type Controller struct{ svc *Service }

func NewController(s *Service) *Controller { return &Controller{s} }

func RegisterRoutes(mux *http.ServeMux, c *Controller, auth func(http.Handler) http.Handler) {
	mux.Handle("POST /cards/{id}/statement", auth(http.HandlerFunc(c.Import)))
}

// Import takes a multipart form: one "file" (the statement PDF), an optional PDF "password", and apply=true to save.
// Without apply it only reports what the statement holds and what would be added.
func (c *Controller) Import(w http.ResponseWriter, r *http.Request) {
	id, ok := httpx.PathID(w, r)
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxUpload+1<<20)
	// Everything stays in memory: no part of a statement is left in temporary files.
	if err := r.ParseMultipartForm(maxUpload); err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			httpx.Err(w, http.StatusRequestEntityTooLarge, "the statement must be under 10 MB")
			return
		}
		httpx.Err(w, http.StatusBadRequest, "send the statement as a file upload")
		return
	}
	defer func() { _ = r.MultipartForm.RemoveAll() }()
	f, _, err := r.FormFile("file")
	if err != nil {
		httpx.Err(w, http.StatusBadRequest, "pick the statement file")
		return
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxUpload))
	if err != nil {
		httpx.Err(w, http.StatusBadRequest, "the file could not be read")
		return
	}
	rep, err := c.svc.Import(r.Context(), id, data, r.FormValue("password"), r.FormValue("apply") == "true")
	var input ErrInput
	switch {
	case errors.As(err, &input):
		httpx.Err(w, http.StatusUnprocessableEntity, input.Error())
	case errors.Is(err, db.ErrNotFound):
		httpx.Err(w, http.StatusNotFound, "card not found")
	case err != nil:
		log.Printf("card statement import: %v", err)
		httpx.Err(w, http.StatusInternalServerError, "could not import the statement")
	default:
		httpx.WriteJSON(w, http.StatusOK, rep)
	}
}
