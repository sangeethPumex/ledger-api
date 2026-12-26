package auth

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"ledger-backend/internal/db/dbtest"
)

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

func TestTokenHash(t *testing.T) {
	a, b := tokenHash("one"), tokenHash("two")
	if len(a) != 32 || string(a) == string(b) || string(a) != string(tokenHash("one")) {
		t.Error("hash")
	}
}

func TestSetPasswordRules(t *testing.T) {
	s := New(nil) // refused before the database is touched
	for _, c := range []struct{ email, password string }{
		{"no-at-sign", "long enough password"},
		{"a@b.c", "short"},
		{"a@b.c", strings.Repeat("x", maxPassword+1)},
	} {
		if err := s.SetPassword(context.Background(), 1, c.email, c.password); err == nil {
			t.Errorf("accepted %q / %d bytes", c.email, len(c.password))
		}
	}
}

// Set a password, sign in by name and by email, check and end the session. Needs DATABASE_TEST_URL.
func TestSignIn(t *testing.T) {
	d := dbtest.New(t)
	ctx := context.Background()
	s := New(d.Pool)
	var name string
	if err := d.Pool.QueryRow(ctx, `SELECT name FROM ledger.users WHERE id = $1`, d.UserID).Scan(&name); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.SignIn(ctx, name, "anything at all"); !errors.Is(err, ErrDenied) {
		t.Fatal("a person without a password signed in:", err)
	}
	email := name + "@example.com"
	if err := s.SetPassword(ctx, d.UserID, email, "correct horse battery"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.SignIn(ctx, name, "wrong password"); !errors.Is(err, ErrDenied) {
		t.Fatal("wrong password:", err)
	}
	if _, _, err := s.SignIn(ctx, "nobody-"+name, "correct horse battery"); !errors.Is(err, ErrDenied) {
		t.Fatal("unknown name:", err)
	}
	for _, login := range []string{name, email} {
		token, got, err := s.SignIn(ctx, login, "correct horse battery")
		if err != nil || got != name || token == "" {
			t.Fatal(login, token, got, err)
		}
		if id, ok, err := s.UserID(ctx, token); err != nil || !ok || id != d.UserID {
			t.Fatal("session did not resolve:", id, ok, err)
		}
		if err := s.End(ctx, token); err != nil {
			t.Fatal(err)
		}
		if _, ok, _ := s.UserID(ctx, token); ok {
			t.Fatal("session survived sign-out")
		}
	}
	// An expired session is refused, and a new password signs the person out everywhere.
	token, _, _ := s.SignIn(ctx, name, "correct horse battery")
	if _, err := d.Pool.Exec(ctx, `UPDATE ledger.sessions SET expires_at = now() - interval '1 second' WHERE user_id = $1`, d.UserID); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := s.UserID(ctx, token); ok {
		t.Fatal("expired session accepted")
	}
	token, _, _ = s.SignIn(ctx, name, "correct horse battery")
	if err := s.SetPassword(ctx, d.UserID, email, "a brand new password"); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := s.UserID(ctx, token); ok {
		t.Fatal("old session survived a password change")
	}
}
