package raw_transactions

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log"
	"math"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"ledger-backend/internal/activity"
)

// MaxMessageBytes is the longest message ledger-api accepts, so the same here.
const MaxMessageBytes = 2048

// Incoming is a message ledger-api forwards. The id and time are made there, so a retried request carries the same ones.
type Incoming struct {
	ID         string    `json:"id"`
	Message    string    `json:"message"`
	ReceivedAt time.Time `json:"received_at"`
	Lat        *float64  `json:"lat"`
	Lng        *float64  `json:"lng"`
	AccuracyM  *int32    `json:"accuracy_m"`
}

// Ingest stores a message the way ledger-api did, once: a second try with the same id changes nothing and reports false.
func (s *Service) Ingest(ctx context.Context, m Incoming) (bool, error) {
	tag, err := s.db.Exec(ctx,
		`INSERT INTO ledger.raw_transactions (id, user_id, message, received_at, status, lat, lng, location_accuracy_m)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8) ON CONFLICT (id) DO NOTHING`,
		m.ID, s.db.UserID, m.Message, m.ReceivedAt, StatusPending, m.Lat, m.Lng, m.AccuracyM)
	return tag.RowsAffected() == 1, err
}

// Target is one person's raw-message store and the nudge that starts parsing their pending messages.
type Target struct {
	Svc   *Service
	Parse func()
}

// Ingest is POST /internal/raw-messages: ledger-api sends each SMS here, with the shared token in X-Ingest-Token and the
// phone's own key in X-API-Key (which says whose message it is).
type Ingest struct {
	Token   string // INGEST_TOKEN; empty switches the endpoint off
	Pool    *pgxpool.Pool
	targets map[int64]Target
}

// Register says who answers for userID. Safe on a nil Ingest (the tests build without one).
func (g *Ingest) Register(userID int64, t Target) {
	if g == nil {
		return
	}
	if g.targets == nil {
		g.targets = map[int64]Target{}
	}
	g.targets[userID] = t
}

func (g *Ingest) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if g.Token == "" {
		reply(w, http.StatusServiceUnavailable, "ingest is not set up")
		return
	}
	// Hashing both first makes the comparison the same length whatever was sent.
	have, want := sha256.Sum256([]byte(r.Header.Get("X-Ingest-Token"))), sha256.Sum256([]byte(g.Token))
	if subtle.ConstantTimeCompare(have[:], want[:]) != 1 {
		reply(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	key := r.Header.Get("X-API-Key")
	if key == "" {
		reply(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	var m Incoming
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<10)).Decode(&m); err != nil || !m.valid() {
		reply(w, http.StatusBadRequest, "not a valid message")
		return
	}
	hash := sha256.Sum256([]byte(key))
	var uid int64
	err := g.Pool.QueryRow(r.Context(), `SELECT id FROM ledger.users WHERE ingest_key_hash = $1`, hash[:]).Scan(&uid)
	t, known := g.targets[uid]
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && !known) {
		reply(w, http.StatusUnauthorized, "unauthorized")
		return
	} else if err != nil {
		log.Printf("ingest key lookup: %v", err)
		reply(w, http.StatusInternalServerError, "could not check key")
		return
	}
	added, err := t.Svc.Ingest(r.Context(), m)
	if err != nil {
		log.Printf("ingest insert: %v", err) // never the message
		reply(w, http.StatusInternalServerError, "could not store message")
		return
	}
	status := http.StatusOK // a repeat of one already stored
	if added {
		status = http.StatusCreated
		activity.Touch()
		t.Parse()
	}
	log.Printf("ingest id=%s new=%t", m.ID, added)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"id": m.ID})
}

func (m Incoming) valid() bool {
	if b, err := hex.DecodeString(m.ID); err != nil || len(b) != 12 {
		return false
	}
	if strings.TrimSpace(m.Message) == "" || len(m.Message) > MaxMessageBytes || m.ReceivedAt.IsZero() {
		return false
	}
	if (m.Lat == nil) != (m.Lng == nil) {
		return false
	}
	if m.Lat != nil && !(*m.Lat >= -90 && *m.Lat <= 90 && *m.Lng >= -180 && *m.Lng <= 180) {
		return false
	}
	return m.AccuracyM == nil || (*m.AccuracyM >= 0 && *m.AccuracyM < math.MaxInt32)
}

func reply(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": msg})
}
