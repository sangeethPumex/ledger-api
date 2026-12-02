package statements

import (
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"path/filepath"

	"go.mongodb.org/mongo-driver/v2/bson"

	"ledger-backend/internal/httpx"
)

const (
	maxFiles  = 12
	maxFile   = 10 << 20
	maxUpload = 30 << 20
)

type Controller struct{ svc *Service }

func NewController(s *Service) *Controller { return &Controller{s} }

func RegisterRoutes(mux *http.ServeMux, c *Controller, auth func(http.Handler) http.Handler) {
	mux.Handle("POST /statements/import", auth(http.HandlerFunc(c.Import)))
}

// Import takes a multipart form: account_id, one or more "files", an optional PDF "password", optional "edits" (JSON, row id to corrections), and apply=true to save.
// Without apply it only reports what would be added.
func (c *Controller) Import(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxUpload)
	// Everything stays in memory: no part of a statement is left in temporary files.
	if err := r.ParseMultipartForm(maxUpload); err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			httpx.Err(w, http.StatusRequestEntityTooLarge, "the upload must be under 30 MB")
			return
		}
		httpx.Err(w, http.StatusBadRequest, "send the statements as a file upload")
		return
	}
	defer func() { _ = r.MultipartForm.RemoveAll() }()
	account, err := bson.ObjectIDFromHex(r.FormValue("account_id"))
	if err != nil {
		httpx.Err(w, http.StatusBadRequest, "pick an account")
		return
	}
	headers := r.MultipartForm.File["files"]
	if len(headers) == 0 || len(headers) > maxFiles {
		httpx.Err(w, http.StatusBadRequest, "upload 1 to 12 files")
		return
	}
	files := make([]File, len(headers))
	for i, h := range headers {
		if h.Size > maxFile {
			httpx.Err(w, http.StatusRequestEntityTooLarge, "each file must be under 10 MB")
			return
		}
		f, err := h.Open()
		if err != nil {
			httpx.Err(w, http.StatusBadRequest, "a file could not be opened")
			return
		}
		data, err := io.ReadAll(f)
		_ = f.Close()
		if err != nil {
			httpx.Err(w, http.StatusBadRequest, "a file could not be read")
			return
		}
		files[i] = File{filepath.Base(h.Filename), data}
	}
	var edits map[string]Edit
	if v := r.FormValue("edits"); v != "" {
		if err := json.Unmarshal([]byte(v), &edits); err != nil {
			httpx.Err(w, http.StatusBadRequest, "the corrections could not be read")
			return
		}
	}
	rep, err := c.svc.Import(r.Context(), account, files, r.FormValue("password"), r.FormValue("apply") == "true", edits)
	var input ErrInput
	switch {
	case errors.As(err, &input):
		httpx.Err(w, http.StatusUnprocessableEntity, input.Error())
	case err != nil:
		log.Printf("statement import: %v", err)
		httpx.Err(w, http.StatusInternalServerError, "could not import the statement")
	default:
		httpx.WriteJSON(w, http.StatusOK, rep)
	}
}
