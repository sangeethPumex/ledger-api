package raw_transactions

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"go.mongodb.org/mongo-driver/v2/bson"

	"ledger-backend/internal/activity"
)

// repeatWindow is how soon the same text from the same phone counts as a second send of one SMS.
const repeatWindow = 2 * time.Minute

// coordinate is a latitude or longitude as a Shortcut sends it: a number or a text. Anything else leaves it unset, so a
// phone without a fix never loses the message.
type coordinate struct{ v *float64 }

func (c *coordinate) UnmarshalJSON(b []byte) error {
	if f, err := strconv.ParseFloat(strings.TrimSpace(strings.Trim(string(b), `"`)), 64); err == nil {
		c.v = &f
	}
	return nil
}

// ServeDirect is POST /finance/api/raw-transactions: the phone's Shortcut sends each SMS here itself, with only its own key
// in X-API-Key. The id and time are made here.
func (g *Ingest) ServeDirect(w http.ResponseWriter, r *http.Request) {
	key := r.Header.Get("X-API-Key")
	if key == "" {
		reply(w, http.StatusUnauthorized, "unauthorized")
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

	var body struct {
		Message string     `json:"message"`
		Lat     coordinate `json:"lat"`
		Lng     coordinate `json:"lng"`
	}
	m := Incoming{ID: bson.NewObjectID().Hex(), ReceivedAt: time.Now()}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<10)).Decode(&body); err != nil {
		reply(w, http.StatusBadRequest, "not a valid message")
		return
	}
	m.Message, m.Lat, m.Lng = body.Message, body.Lat.v, body.Lng.v
	if !m.valid() { // a half or impossible location: keep the message, drop the place
		m.Lat, m.Lng = nil, nil
	}
	if !m.valid() {
		reply(w, http.StatusBadRequest, "not a valid message")
		return
	}

	added, err := t.Svc.ingestUnlessRepeat(r.Context(), m)
	if err != nil {
		log.Printf("ingest insert: %v", err) // never the message
		reply(w, http.StatusInternalServerError, "could not store message")
		return
	}
	status := http.StatusOK
	if added {
		status = http.StatusCreated
		activity.Touch()
		t.Parse()
	}
	log.Printf("ingest direct new=%t", added)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]bool{"stored": added})
}

// ingestUnlessRepeat stores m unless the same text arrived within repeatWindow, and reports whether it did.
func (s *Service) ingestUnlessRepeat(ctx context.Context, m Incoming) (bool, error) {
	tag, err := s.db.Exec(ctx,
		`INSERT INTO ledger.raw_transactions (id, user_id, message, received_at, status, lat, lng)
		 SELECT $1::text, $2::bigint, $3::text, $4::timestamptz, $5::text, $6::float8, $7::float8
		 WHERE NOT EXISTS (SELECT 1 FROM ledger.raw_transactions WHERE user_id = $2 AND message = $3 AND received_at > $8)`,
		m.ID, s.db.UserID, m.Message, m.ReceivedAt, StatusPending, m.Lat, m.Lng, m.ReceivedAt.Add(-repeatWindow))
	return tag.RowsAffected() == 1, err
}
