package middleware

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestBySession(t *testing.T) {
	say := func(s string) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(s)) })
	}
	userOf := func(_ context.Context, token string) (int64, bool, error) {
		if token == "down" {
			return 0, false, errors.New("no database")
		}
		id, ok := map[string]int64{"a": 1, "b": 2, "gone": 3}[token]
		return id, ok, nil
	}
	h := BySession(userOf, map[int64]http.Handler{1: say("A"), 2: say("B")})
	for header, want := range map[string]struct {
		code int
		body string
	}{"Bearer a": {200, "A"}, "Bearer b": {200, "B"}, "Bearer c": {401, ""}, "Bearer gone": {401, ""}, "Bearer ": {401, ""}, "a": {401, ""}, "": {401, ""}, "Bearer down": {503, ""}} {
		r := httptest.NewRequest("GET", "/", nil)
		r.Header.Set("Authorization", header)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want.code || want.body != "" && w.Body.String() != want.body {
			t.Errorf("%q: code %d body %q", header, w.Code, w.Body.String())
		}
	}
}
