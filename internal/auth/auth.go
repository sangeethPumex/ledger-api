// Package auth signs people in with a password kept (as a bcrypt hash) on their row of ledger.users, and keeps sessions in
// ledger.sessions. A session is a random token; only its sha256 is stored. There is no sign-up: cmd/setlogin gives a person a
// password, and a row without one cannot sign in.
package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/crypto/bcrypt"

	"ledger-backend/internal/db"
	"ledger-backend/internal/httpx"
)

// ErrDenied is a wrong password, an unknown name or a person who has no password yet.
var ErrDenied = errors.New("wrong username, email or password")

const (
	sessionLife = 7 * 24 * time.Hour
	minPassword = 8
	maxPassword = 72 // bcrypt reads no further than this many bytes
)

type Service struct {
	pool    *pgxpool.Pool
	limiter limiter
}

func New(pool *pgxpool.Pool) *Service { return &Service{pool: pool} }

// dummyHash is checked when the name is unknown or has no password, so those answers take as long as a wrong password does.
var dummyHash = sync.OnceValue(func() []byte {
	h, _ := bcrypt.GenerateFromPassword([]byte("no such person"), bcrypt.DefaultCost)
	return h
})

func tokenHash(token string) []byte {
	h := sha256.Sum256([]byte(token))
	return h[:]
}

// SetPassword gives the person a sign-in email and password, and signs them out everywhere.
func (s *Service) SetPassword(ctx context.Context, userID int64, email, password string) error {
	email = strings.ToLower(strings.TrimSpace(email))
	switch {
	case !strings.Contains(email, "@"):
		return errors.New("that is not an email")
	case len(password) < minPassword || len(password) > maxPassword:
		return errors.New("the password must be 8 to 72 bytes long")
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return err
	}
	tag, err := s.pool.Exec(ctx, `UPDATE ledger.users SET email = $2, password_hash = $3 WHERE id = $1`, userID, email, string(hash))
	if db.IsDuplicate(err) {
		return errors.New("that email already belongs to another person")
	} else if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return errors.New("no such person")
	}
	_, err = s.pool.Exec(ctx, `DELETE FROM ledger.sessions WHERE user_id = $1`, userID)
	return err
}

// SignIn takes a username (ledger.users.name) or an email and returns a session token and the person's name.
func (s *Service) SignIn(ctx context.Context, login, password string) (token, name string, err error) {
	column := "name"
	if strings.Contains(login, "@") {
		column = "email"
	}
	var id int64
	var hash *string
	err = s.pool.QueryRow(ctx, `SELECT id, name, password_hash FROM ledger.users WHERE `+column+` = $1`, login).Scan(&id, &name, &hash)
	known := err == nil && hash != nil
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return "", "", err
	}
	stored := dummyHash()
	if known {
		stored = []byte(*hash)
	}
	if bcrypt.CompareHashAndPassword(stored, []byte(password)) != nil || !known {
		return "", "", ErrDenied
	}
	token, err = s.start(ctx, id)
	return token, name, err
}

// start opens a session for the person.
func (s *Service) start(ctx context.Context, userID int64) (string, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	token := base64.RawURLEncoding.EncodeToString(raw)
	if _, err := s.pool.Exec(ctx, `INSERT INTO ledger.sessions (token_hash, user_id, expires_at) VALUES ($1, $2, now() + make_interval(secs => $3))`,
		tokenHash(token), userID, sessionLife.Seconds()); err != nil {
		return "", err
	}
	// Expired sessions are only dead weight; clearing them on the way in keeps the table small without a background job.
	if _, err := s.pool.Exec(ctx, `DELETE FROM ledger.sessions WHERE expires_at < now()`); err != nil {
		log.Printf("clear old sessions: %v", err)
	}
	return token, nil
}

// UserID says whose session token this is.
func (s *Service) UserID(ctx context.Context, token string) (int64, bool, error) {
	var id int64
	err := s.pool.QueryRow(ctx, `SELECT user_id FROM ledger.sessions WHERE token_hash = $1 AND expires_at > now()`, tokenHash(token)).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, false, nil
	}
	return id, err == nil, err
}

// End removes a session.
func (s *Service) End(ctx context.Context, token string) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM ledger.sessions WHERE token_hash = $1`, tokenHash(token))
	return err
}

// limiter allows each login name a few wrong passwords per window.
// ponytail: in memory and per process; move to the database if the backend ever runs more than one instance.
type limiter struct {
	mu    sync.Mutex
	since time.Time
	tries map[string]int
}

const (
	window   = 15 * time.Minute
	maxTries = 10
	maxNames = 1000 // past this, made-up names are guessing at scale and everyone waits out the window
)

func (l *limiter) allow(name string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.tries == nil || now.Sub(l.since) > window {
		l.since, l.tries = now, map[string]int{}
	}
	if _, known := l.tries[name]; !known && len(l.tries) >= maxNames {
		return false
	}
	l.tries[name]++
	return l.tries[name] <= maxTries
}

func (l *limiter) forget(name string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.tries, name)
}

// Login is POST {login, password} -> {token, name}.
func (s *Service) Login(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Login    string `json:"login"`
		Password string `json:"password"`
	}
	if !httpx.Decode(w, r, &req) {
		return
	}
	req.Login = strings.ToLower(strings.TrimSpace(req.Login))
	if req.Login == "" || utf8.RuneCountInString(req.Login) > 200 || req.Password == "" {
		httpx.Err(w, 400, "username or email, and password are required")
		return
	}
	if !s.limiter.allow(req.Login, time.Now()) {
		httpx.Err(w, 429, "too many attempts; try again in a few minutes")
		return
	}
	token, name, err := s.SignIn(r.Context(), req.Login, req.Password)
	switch {
	case errors.Is(err, ErrDenied):
		httpx.Err(w, 401, ErrDenied.Error())
	case err != nil:
		log.Printf("sign in: %v", err)
		httpx.Err(w, 502, "could not sign in right now")
	default:
		s.limiter.forget(req.Login)
		httpx.WriteJSON(w, 200, map[string]string{"token": token, "name": name})
	}
}

// Logout is POST with the session as a bearer token.
func (s *Service) Logout(w http.ResponseWriter, r *http.Request) {
	if token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); ok {
		if err := s.End(r.Context(), token); err != nil {
			log.Printf("sign out: %v", err)
			httpx.Err(w, 500, "could not sign out")
			return
		}
	}
	w.WriteHeader(204)
}
