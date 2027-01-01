package findings

import (
	"errors"
	"log"
	"net/http"
	"time"

	"ledger-backend/internal/db"
	"ledger-backend/internal/httpx"
)

// RegisterRoutes serves the findings. They are never cached: an answer must show at once.
func RegisterRoutes(mux *http.ServeMux, s *Service, auth func(http.Handler) http.Handler) {
	mux.Handle("GET /findings", auth(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		o, err := s.Overview(r.Context(), time.Now())
		if err != nil {
			log.Printf("findings: %v", err)
			httpx.Err(w, 500, "could not load findings")
			return
		}
		httpx.WriteJSON(w, 200, o)
	})))
	// The check runs in the background: the model may take a while.
	mux.Handle("POST /findings/refresh", auth(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.Poke()
		w.WriteHeader(202)
	})))
	mux.Handle("POST /findings/{id}", auth(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var a Answer
		if !httpx.Decode(w, r, &a) {
			return
		}
		var bad ErrAnswer
		switch err := s.Answer(r.Context(), r.PathValue("id"), a, time.Now()); {
		case err == nil:
			w.WriteHeader(204)
		case errors.As(err, &bad):
			httpx.Err(w, 400, bad.Error())
		case errors.Is(err, db.ErrNotFound):
			httpx.Err(w, 404, "no longer open")
		default:
			log.Printf("findings: answer: %v", err)
			httpx.Err(w, 500, "could not do that")
		}
	})))
}
