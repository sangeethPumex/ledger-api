package raw_transactions

import (
	"ledger-backend/internal/activity"
	"context"
	"log"
	"time"

	"github.com/jackc/pgx/v5"
	"go.mongodb.org/mongo-driver/v2/bson"

	"ledger-backend/internal/cwlog"
	"ledger-backend/internal/db"
)

type Service struct{ db *db.DB }

func NewService(d *db.DB) *Service { return &Service{d} }

const cols = `id, message, received_at, status, coalesce(fail_reason, '') AS fail_reason, lat, lng, round(location_accuracy_m)::int AS location_accuracy_m`

func (s *Service) Get(ctx context.Context, id bson.ObjectID) (*RawTransaction, error) {
	rt, err := db.Get[RawTransaction](ctx, s.db, `SELECT `+cols+` FROM ledger.raw_transactions WHERE user_id = $1 AND id = $2`, s.db.UserID, id)
	if err != nil {
		return nil, err
	}
	return &rt, nil
}

// Messages returns the message text of each id in one query, keyed by id. Ids with no message are left out.
func (s *Service) Messages(ctx context.Context, ids []bson.ObjectID) (map[bson.ObjectID]string, error) {
	rows, err := s.db.Query(ctx, `SELECT id, message FROM ledger.raw_transactions WHERE user_id = $1 AND id = ANY($2)`, s.db.UserID, ids)
	if err != nil {
		return nil, err
	}
	out := make(map[bson.ObjectID]string, len(ids))
	var id bson.ObjectID
	var msg string
	_, err = pgx.ForEachRow(rows, []any{&id, &msg}, func() error { out[id] = msg; return nil })
	return out, err
}

// Pending returns the oldest unparsed message ids, oldest first.
func (s *Service) Pending(ctx context.Context, limit int64) ([]bson.ObjectID, error) {
	return s.ids(ctx, []string{StatusPending}, limit)
}

// Unparsed is Pending plus the failed ones: everything a manual parse can still act on.
func (s *Service) Unparsed(ctx context.Context, limit int64) ([]bson.ObjectID, error) {
	return s.ids(ctx, []string{StatusPending, StatusFailed}, limit)
}

func (s *Service) ids(ctx context.Context, statuses []string, limit int64) ([]bson.ObjectID, error) {
	rows, err := s.db.Query(ctx, `SELECT id FROM ledger.raw_transactions WHERE user_id = $1 AND status = ANY($2) ORDER BY received_at LIMIT $3`,
		s.db.UserID, statuses, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[bson.ObjectID])
}

// WatchInserts calls onInsert once at the start and then whenever a message newer than the last one seen is waiting.
//
// It is only the fallback now: POST /internal/raw-messages triggers parsing the moment ledger-api forwards a message, so this
// catches rows that arrived any other way (a backfill, a push that was lost).
func (s *Service) WatchInserts(ctx context.Context, onInsert func()) {
	var seen time.Time
	onInsert()
	for t := time.NewTicker(10 * time.Minute); ; {
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		}
		if !activity.Allow(false) { // closed app: messages wait in the table until the next visit
			continue
		}
		var newest *time.Time
		if err := s.db.QueryRow(ctx, `SELECT max(received_at) FROM ledger.raw_transactions WHERE user_id = $1 AND status = $2`,
			s.db.UserID, StatusPending).Scan(&newest); err != nil {
			log.Printf("raw watch: %v", err)
		} else if newest != nil && newest.After(seen) {
			seen = *newest
			onInsert()
		}
	}
}

// KeepFor is how long a raw message is kept; the parsed transaction outlives it.
const KeepFor = 5 * 24 * time.Hour

// Sweep deletes messages older than KeepFor every interval, until ctx ends. Pending and failed ones are kept: they are not parsed yet.
func (s *Service) Sweep(ctx context.Context, interval time.Duration) {
	for {
		if activity.Allow(false) {
			done := cwlog.Job(ctx, "raw-sweep")
			r, err := s.db.Exec(ctx, `DELETE FROM ledger.raw_transactions WHERE user_id = $1 AND received_at < $2 AND status NOT IN ($3, $4)`,
				s.db.UserID, time.Now().Add(-KeepFor), StatusPending, StatusFailed)
			done(err)
			if err != nil {
				log.Printf("raw sweep: %v", err)
			} else if r.RowsAffected() > 0 {
				log.Printf("raw sweep: removed %d messages", r.RowsAffected())
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(interval):
		}
	}
}

// QueueParsed adds to b the insert of a stand-in message for a transaction that did not come from an SMS (typed or imported).
// It is stored as already parsed, so nothing sends it to the model; an id already there is left alone.
func QueueParsed(b *pgx.Batch, userID int64, id bson.ObjectID, message string, receivedAt time.Time) *pgx.QueuedQuery {
	return b.Queue(`INSERT INTO ledger.raw_transactions (id, user_id, message, received_at, status) VALUES ($1, $2, $3, $4, $5) ON CONFLICT (id) DO NOTHING`,
		id, userID, message, receivedAt, StatusParsed)
}

// Delete removes one message; a missing one is fine.
func (s *Service) Delete(ctx context.Context, id bson.ObjectID) error {
	_, err := s.db.Exec(ctx, `DELETE FROM ledger.raw_transactions WHERE user_id = $1 AND id = $2`, s.db.UserID, id)
	return err
}

// RetryFailed puts every failed message back in the queue; called once at startup.
func (s *Service) RetryFailed(ctx context.Context) (int64, error) {
	r, err := s.db.Exec(ctx, `UPDATE ledger.raw_transactions SET status = $3, fail_reason = NULL WHERE user_id = $1 AND status = $2`,
		s.db.UserID, StatusFailed, StatusPending)
	return r.RowsAffected(), err
}

// RetryTransient requeues messages that failed for a reason a retry can fix (LLM or DB hiccup), not bad extractions.
func (s *Service) RetryTransient(ctx context.Context) (int64, error) {
	r, err := s.db.Exec(ctx, `UPDATE ledger.raw_transactions SET status = $3, fail_reason = NULL
		WHERE user_id = $1 AND status = $2 AND fail_reason IN ('llm_error', 'db_error')`, s.db.UserID, StatusFailed, StatusPending)
	return r.RowsAffected(), err
}

func (s *Service) SetStatus(ctx context.Context, id bson.ObjectID, status, reason string) error {
	_, err := s.db.Exec(ctx, `UPDATE ledger.raw_transactions SET status = $3, fail_reason = nullif($4, '') WHERE user_id = $1 AND id = $2`,
		s.db.UserID, id, status, reason)
	return err
}
