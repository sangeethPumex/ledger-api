// The life of a month's plan: a draft while you work on it, finalised once agreed, closed after the month is over. Only a draft
// can be changed. Each change of status keeps a snapshot, so the plan as first agreed can be compared with what happened.
package budgetplan

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"go.mongodb.org/mongo-driver/v2/bson"

	"ledger-backend/internal/db"
	"ledger-backend/internal/ist"
)

// Plan statuses, and the events the history records.
const (
	StatusDraft     = "draft"
	StatusFinalised = "finalised"
	StatusClosed    = "closed"
	eventReopened   = "reopened"
)

var (
	ErrLocked     = errors.New("this plan is not a draft; choose Edit plan first")
	ErrTooEarly   = errors.New("a month can be closed only after it has ended")
	ErrTransition = errors.New("the plan cannot move to that status from where it is")
)

// transition is the history event of moving a month's plan from one status to another, or why it cannot. current is this month. Pure.
func transition(from, to, month, current string) (string, error) {
	switch {
	case to == StatusFinalised && from == StatusDraft:
		return StatusFinalised, nil
	case to == StatusDraft && from != StatusDraft:
		return eventReopened, nil
	case to == StatusClosed && from != StatusClosed:
		if month >= current {
			return "", ErrTooEarly
		}
		return StatusClosed, nil
	}
	return "", ErrTransition
}

// Snapshot is a plan as it stood when its status changed.
type Snapshot struct {
	IncomeAPaise int64   `json:"income_a_paise"`
	IncomeBPaise int64   `json:"income_b_paise"`
	BufferPaise  int64   `json:"buffer_paise"`
	Lines        []Line  `json:"lines"`
	Summary      Summary `json:"summary"`
}

type Revision struct {
	ID        bson.ObjectID   `json:"id" db:"id"`
	Event     string          `json:"event" db:"event"`
	Snapshot  json.RawMessage `json:"snapshot" db:"snapshot"`
	CreatedAt time.Time       `json:"created_at" db:"created_at"`
}

const maxRevisions = 100

// Revisions is a month's history, oldest first: the first 'finalised' entry is the baseline. The newest maxRevisions are kept.
func (s *Service) Revisions(ctx context.Context, month string) ([]Revision, error) {
	d, err := s.Plan(ctx, month)
	if err != nil {
		return nil, err
	}
	return db.All[Revision](ctx, s.db, `SELECT id, event, snapshot, created_at FROM ledger.budget_revisions
		WHERE user_id = $1 AND plan_id = $2 ORDER BY created_at, id`, s.db.UserID, d.Plan.ID)
}

// SetStatus moves a month's plan to draft, finalised or closed and records it. ErrNotFound, ErrTooEarly, ErrTransition.
func (s *Service) SetStatus(ctx context.Context, month, to string, now time.Time) (PlanDetail, error) {
	err := s.db.Tx(ctx, func(tx pgx.Tx) error {
		var id bson.ObjectID
		var from string
		// The row lock makes line writes wait, so the snapshot cannot miss one.
		if err := tx.QueryRow(ctx, `SELECT id, status FROM ledger.budget_plans WHERE user_id = $1 AND month = to_date($2 || '-01', 'YYYY-MM-DD') FOR UPDATE`,
			s.db.UserID, month).Scan(&id, &from); err != nil {
			return err
		}
		event, err := transition(from, to, month, now.In(ist.Loc).Format("2006-01"))
		if err != nil {
			return err
		}
		d, err := s.Plan(ctx, month)
		if err != nil {
			return err
		}
		snap, err := json.Marshal(Snapshot{d.Plan.IncomeAPaise, d.Plan.IncomeBPaise, d.Plan.BufferPaise, d.Lines, d.Summary})
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO ledger.budget_revisions (user_id, id, plan_id, event, snapshot, created_at) VALUES ($1, $2, $3, $4, $5, clock_timestamp())`,
			s.db.UserID, bson.NewObjectID(), id, event, string(snap)); err != nil {
			return err
		}
		// Keep the baseline and the newest entries.
		if _, err := tx.Exec(ctx, `DELETE FROM ledger.budget_revisions WHERE user_id = $1 AND plan_id = $2 AND id IN (
				SELECT id FROM ledger.budget_revisions WHERE user_id = $1 AND plan_id = $2 ORDER BY created_at DESC, id DESC OFFSET $3)
			AND id NOT IN (SELECT id FROM ledger.budget_revisions WHERE user_id = $1 AND plan_id = $2 AND event = 'finalised' ORDER BY created_at, id LIMIT 1)`,
			s.db.UserID, id, maxRevisions-1); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE ledger.budget_plans SET status = $3, updated_at = now() WHERE user_id = $1 AND id = $2`, s.db.UserID, id, to)
		return err
	})
	if err != nil {
		return PlanDetail{}, err
	}
	return s.Plan(ctx, month)
}

// lockLineDraft holds the plan of a line until tx ends and refuses unless it is a draft. ErrNotFound, ErrLocked.
func (s *Service) lockLineDraft(ctx context.Context, tx pgx.Tx, line bson.ObjectID) error {
	var status string
	if err := tx.QueryRow(ctx, `SELECT p.status FROM ledger.budget_lines l JOIN ledger.budget_plans p ON p.user_id = l.user_id AND p.id = l.plan_id
		WHERE l.user_id = $1 AND l.id = $2 FOR UPDATE OF p`, s.db.UserID, line).Scan(&status); err != nil {
		return err
	}
	if status != StatusDraft {
		return ErrLocked
	}
	return nil
}
