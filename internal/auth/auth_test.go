package auth

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestCall(t *testing.T) {
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path != "/db/auth/sign-in/email" || r.Header.Get("Origin") != srv.URL:
			w.WriteHeader(403)
		case r.ContentLength > 50:
			w.WriteHeader(401)
		default:
			_, _ = w.Write([]byte(`{"token":"t","user":{"id":"u"}}`))
		}
	}))
	defer srv.Close()
	s := New(nil, nil, srv.URL+"/db/auth/")
	if a, err := s.CheckPassword(context.Background(), "a@b.c", "p"); err != nil || a.Token != "t" || a.User.ID != "u" {
		t.Fatal(a, err)
	}
	if _, err := s.CheckPassword(context.Background(), "a@b.c", "a much longer and wrong password"); !errors.Is(err, ErrDenied) {
		t.Error(err)
	}
}

func TestLimiter(t *testing.T) {
	var l limiter
	now := time.Now()
	for i := range maxTries {
		if !l.allow("a", now) {
			t.Fatal("refused try", i)
		}
	}
	if l.allow("a", now) || !l.allow("b", now) || !l.allow("a", now.Add(window+time.Second)) {
		t.Error("limit")
	}
}
