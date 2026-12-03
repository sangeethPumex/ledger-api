package middleware

import (
	"crypto/sha256"
	"crypto/subtle"
	"net/http"
)

// Tenant is one user's handler, reached by that user's API key. Only the key's sha256 is held (ledger.users.api_key_hash).
type Tenant struct {
	KeyHash []byte
	Handler http.Handler
}

// ByKey sends each request to the tenant whose key matches X-API-Key; no match is a 401.
func ByKey(ts []Tenant) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got := sha256.Sum256([]byte(r.Header.Get("X-API-Key")))
		var hit http.Handler
		for _, t := range ts { // no early exit, so timing does not reveal which key was close
			if subtle.ConstantTimeCompare(got[:], t.KeyHash) == 1 {
				hit = t.Handler
			}
		}
		if hit == nil {
			http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
			return
		}
		hit.ServeHTTP(w, r)
	})
}
