// Package auth signs people in with Neon Auth (Better Auth). Passwords and sessions live in schema neon_auth of the Neon
// database (NEON_AUTH_DATABASE_URL), apart from the app's own; ledger.users.auth_user_id says whose rows an account may see. Sign-up is open on Neon Auth, so an unlinked
// account gets nothing.
package auth

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"ledger-backend/internal/httpx"
)

// ErrDenied is a wrong password, an unknown name or an account that is not linked to anyone.
var ErrDenied = errors.New("wrong username, email or password")

type Service struct {
	pool    *pgxpool.Pool // the app's own database (ledger.users)
	neon    *pgxpool.Pool // the Neon Auth database (neon_auth.*): a different server, so nothing here can join across the two
	url     string
	client  *http.Client
	limiter limiter
}

// New takes the app pool, the Neon Auth database pool and Neon Auth's base URL.
func New(pool, neon *pgxpool.Pool, neonURL string) *Service {
	return &Service{pool: pool, neon: neon, url: strings.TrimRight(neonURL, "/"), client: &http.Client{Timeout: 20 * time.Second}}
}

// Account is a Neon Auth reply to a sign-in or sign-up.
type Account struct {
	Token string `json:"token"` // the session token, a row of neon_auth.session
	User  struct {
		ID string `json:"id"`
	} `json:"user"`
}

func (s *Service) call(ctx context.Context, path string, body map[string]string) (Account, error) {
	var out Account
	u, err := url.Parse(s.url)
	if err != nil {
		return out, errors.New("NEON_AUTH_URL is not a URL")
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return out, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.url+path, bytes.NewReader(raw))
	if err != nil {
		return out, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", u.Scheme+"://"+u.Host) // Better Auth refuses a POST without a trusted origin; its own is one
	res, err := s.client.Do(req)
	if err != nil {
		return out, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		var e struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		}
		_ = json.NewDecoder(res.Body).Decode(&e)
		if res.StatusCode == http.StatusUnauthorized {
			return out, ErrDenied
		}
		return out, fmt.Errorf("neon auth %s: %d %s %s", path, res.StatusCode, e.Code, e.Message)
	}
	if err := json.NewDecoder(res.Body).Decode(&out); err != nil || out.Token == "" || out.User.ID == "" {
		return out, fmt.Errorf("neon auth %s: unexpected reply", path)
	}
	return out, nil
}

// SignUp makes a new account.
func (s *Service) SignUp(ctx context.Context, email, password, name string) (Account, error) {
	return s.call(ctx, "/sign-up/email", map[string]string{"email": email, "password": password, "name": name})
}

// CheckPassword signs in with an email, without asking whether the account is linked.
func (s *Service) CheckPassword(ctx context.Context, email, password string) (Account, error) {
	return s.call(ctx, "/sign-in/email", map[string]string{"email": email, "password": password})
}

// SignIn takes a username (ledger.users.name) or an email and returns a session token and the person's name.
func (s *Service) SignIn(ctx context.Context, login, password string) (token, name string, err error) {
	email := login
	if !strings.Contains(login, "@") {
		var authID *string
		err = s.pool.QueryRow(ctx, `SELECT auth_user_id FROM ledger.users WHERE name = lower($1)`, login).Scan(&authID)
		if err == nil && authID != nil {
			err = s.neon.QueryRow(ctx, `SELECT email FROM neon_auth."user" WHERE id::text = $1`, *authID).Scan(&email)
		}
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && authID == nil) {
			return "", "", ErrDenied
		} else if err != nil {
			return "", "", err
		}
	}
	acc, err := s.CheckPassword(ctx, email, password)
	if err != nil {
		return "", "", err
	}
	err = s.pool.QueryRow(ctx, `SELECT name FROM ledger.users WHERE auth_user_id = $1`, acc.User.ID).Scan(&name)
	if errors.Is(err, pgx.ErrNoRows) {
		_ = s.End(ctx, acc.Token)
		return "", "", ErrDenied
	}
	return acc.Token, name, err
}

// UserID says whose session token this is.
func (s *Service) UserID(ctx context.Context, token string) (int64, bool, error) {
	var authID string
	err := s.neon.QueryRow(ctx, `SELECT a.id::text FROM neon_auth.session s
		JOIN neon_auth."user" a ON a.id = s."userId"
		WHERE s.token = $1 AND s."expiresAt" > now() AND a.banned IS NOT TRUE`, token).Scan(&authID)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, false, nil
	} else if err != nil {
		return 0, false, err
	}
	var id int64
	err = s.pool.QueryRow(ctx, `SELECT id FROM ledger.users WHERE auth_user_id = $1`, authID).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, false, nil
	}
	return id, err == nil, err
}

// End removes a session.
func (s *Service) End(ctx context.Context, token string) error {
	_, err := s.neon.Exec(ctx, `DELETE FROM neon_auth.session WHERE token = $1`, token)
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
	if req.Login == "" || len(req.Login) > 200 || req.Password == "" {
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
