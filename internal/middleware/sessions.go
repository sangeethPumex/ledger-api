package middleware

import (
	"ledger-backend/internal/activity"
	"context"
	"log"
	"net/http"
	"strings"
)

// BySession sends each request to the handler of the user whose session token it bears; no session is a 401.
func BySession(userOf func(context.Context, string) (int64, bool, error), users map[int64]http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		var hit http.Handler
		if ok && token != "" {
			id, found, err := userOf(r.Context(), token)
			if err != nil { // not a 401: the database being away must not sign everyone out
				log.Printf("session check: %v", err)
				http.Error(w, `{"error":"could not check the session"}`, http.StatusServiceUnavailable)
				return
			}
			if found {
				activity.Touch()
				hit = users[id]
			}
		}
		if hit == nil {
			http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
			return
		}
		hit.ServeHTTP(w, r)
	})
}
