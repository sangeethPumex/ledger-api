package budgetplan

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"go.mongodb.org/mongo-driver/v2/bson"

	"ledger-backend/internal/db"
)

var (
	ErrNoHousehold = errors.New("set up the household first")
	ErrExists      = errors.New("a plan for that month already exists")
	ErrTooMany     = errors.New("a plan can hold at most 200 lines")
	ErrBadRef      = errors.New("that category, account, vendor or user does not exist")
)

type Service struct {
	db  *db.DB
	src Sources // only auto-fill reads these
}

func NewService(d *db.DB, src Sources) *Service { return &Service{d, src} }

const planCols = `id, household_id, to_char(month, 'YYYY-MM') AS month, income_a_paise, income_b_paise, buffer_paise, note, status, created_at, updated_at`

const lineCols = `id, position, name, bucket, category_id, owner, split_mode, split_a_bp, amount_type, amount_paise, low_paise, high_paise, start_paise,
	to_char(settles_month, 'YYYY-MM') AS settles_month, to_char(ends_month, 'YYYY-MM') AS ends_month, on_card, note, account_id, vendor_id`

// Household is the owner's household with both partners, or ErrNotFound before it has been set up.
func (s *Service) Household(ctx context.Context) (Household, error) {
	h, err := db.Get[Household](ctx, s.db, `SELECT id, name, default_split, default_split_a_bp FROM ledger.budget_households WHERE user_id = $1`, s.db.UserID)
	if err != nil {
		return Household{}, err
	}
	h.Members, err = db.All[Member](ctx, s.db, `SELECT slot, name, linked_user_id, income_paise, salary_account_id FROM ledger.budget_members
		WHERE user_id = $1 AND household_id = $2 ORDER BY slot`, s.db.UserID, h.ID)
	h.SharedWithMe = isGuest(ctx)
	return h, err
}

// SaveHousehold creates the household or replaces its details and both partners, in one transaction.
func (s *Service) SaveHousehold(ctx context.Context, in HouseholdInput) (Household, error) {
	if isGuest(ctx) { // who the planner is shared with is the owner's to decide
		h, err := s.Household(ctx)
		if err != nil {
			return Household{}, err
		}
		for i := range in.Members {
			for _, m := range h.Members {
				if m.Slot == in.Members[i].Slot {
					in.Members[i].LinkedUserID = m.LinkedUserID
				}
			}
		}
	}
	err := s.db.Tx(ctx, func(tx pgx.Tx) error {
		var id bson.ObjectID
		err := tx.QueryRow(ctx, `INSERT INTO ledger.budget_households (user_id, id, name, default_split, default_split_a_bp)
			VALUES ($1, $2, $3, $4, $5)
			ON CONFLICT (user_id) DO UPDATE SET name = EXCLUDED.name, default_split = EXCLUDED.default_split,
				default_split_a_bp = EXCLUDED.default_split_a_bp, updated_at = now()
			RETURNING id`, s.db.UserID, bson.NewObjectID(), in.Name, in.DefaultSplit, *in.DefaultSplitABP).Scan(&id)
		if err != nil {
			return err
		}
		for _, m := range in.Members {
			if _, err := tx.Exec(ctx, `INSERT INTO ledger.budget_members (user_id, household_id, slot, name, linked_user_id, income_paise)
				VALUES ($1, $2, $3, $4, $5, $6)
				ON CONFLICT (user_id, household_id, slot) DO UPDATE SET name = EXCLUDED.name, linked_user_id = EXCLUDED.linked_user_id,
					income_paise = EXCLUDED.income_paise`, s.db.UserID, id, m.Slot, m.Name, m.LinkedUserID, m.IncomePaise); err != nil {
				return err
			}
		}
		return nil
	})
	if db.IsMissingRef(err) {
		return Household{}, ErrBadRef
	}
	if err != nil {
		return Household{}, err
	}
	return s.Household(ctx)
}

// PlanRow is one line of the month list.
type PlanRow struct {
	ID          bson.ObjectID `json:"id" db:"id"`
	Month       string        `json:"month" db:"month"`
	IncomePaise int64         `json:"income_paise" db:"income_paise"`
	Lines       int           `json:"lines" db:"lines"`
	BufferPaise int64         `json:"buffer_paise" db:"buffer_paise"`
}

// Plans lists the months that have a plan, newest first.
func (s *Service) Plans(ctx context.Context) ([]PlanRow, error) {
	return db.All[PlanRow](ctx, s.db, `SELECT p.id, to_char(p.month, 'YYYY-MM') AS month, (p.income_a_paise + p.income_b_paise) AS income_paise,
			p.buffer_paise, (SELECT count(*) FROM ledger.budget_lines l WHERE l.user_id = p.user_id AND l.plan_id = p.id)::int AS lines
		FROM ledger.budget_plans p WHERE p.user_id = $1 ORDER BY p.month DESC LIMIT 120`, s.db.UserID)
}

// CreatePlan starts an empty plan for month (YYYY-MM) with each partner's usual income. ErrNoHousehold, ErrExists.
func (s *Service) CreatePlan(ctx context.Context, month string) (PlanDetail, error) {
	h, err := s.Household(ctx)
	if errors.Is(err, db.ErrNotFound) {
		return PlanDetail{}, ErrNoHousehold
	}
	if err != nil {
		return PlanDetail{}, err
	}
	var a, b int64
	for _, m := range h.Members {
		if m.Slot == "a" {
			a = m.IncomePaise
		} else {
			b = m.IncomePaise
		}
	}
	_, err = s.db.Exec(ctx, `INSERT INTO ledger.budget_plans (user_id, id, household_id, month, income_a_paise, income_b_paise)
		VALUES ($1, $2, $3, to_date($4 || '-01', 'YYYY-MM-DD'), $5, $6)`, s.db.UserID, bson.NewObjectID(), h.ID, month, a, b)
	if db.IsDuplicate(err) {
		return PlanDetail{}, ErrExists
	}
	if err != nil {
		return PlanDetail{}, err
	}
	return s.Plan(ctx, month)
}

// PlanDetail is a plan with its household, its lines (each worked out for the month) and its summary.
type PlanDetail struct {
	Plan      Plan      `json:"plan"`
	Household Household `json:"household"`
	Lines     []Line    `json:"lines"`
	Summary   Summary   `json:"summary"`
}

// Plan reads one month's plan; ErrNotFound when there is none.
func (s *Service) Plan(ctx context.Context, month string) (PlanDetail, error) {
	p, err := db.Get[Plan](ctx, s.db, `SELECT `+planCols+` FROM ledger.budget_plans WHERE user_id = $1 AND month = to_date($2 || '-01', 'YYYY-MM-DD')`, s.db.UserID, month)
	if err != nil {
		return PlanDetail{}, err
	}
	h, err := s.Household(ctx)
	if err != nil {
		return PlanDetail{}, err
	}
	lines, err := db.All[Line](ctx, s.db, `SELECT `+lineCols+` FROM ledger.budget_lines WHERE user_id = $1 AND plan_id = $2 ORDER BY position, id`, s.db.UserID, p.ID)
	if err != nil {
		return PlanDetail{}, err
	}
	return PlanDetail{Plan: p, Household: h, Lines: lines, Summary: Fill(p, lines)}, nil
}

// UpdatePlan changes the fields the patch names, then returns the plan.
func (s *Service) UpdatePlan(ctx context.Context, month string, in PlanPatch) (PlanDetail, error) {
	tag, err := s.db.Exec(ctx, `UPDATE ledger.budget_plans SET
			income_a_paise = coalesce($3, income_a_paise), income_b_paise = coalesce($4, income_b_paise),
			buffer_paise = coalesce($5, buffer_paise), note = coalesce($6, note), updated_at = now()
		WHERE user_id = $1 AND month = to_date($2 || '-01', 'YYYY-MM-DD') AND status = 'draft'`, s.db.UserID, month, in.IncomeAPaise, in.IncomeBPaise, in.BufferPaise, in.Note)
	if err != nil {
		return PlanDetail{}, err
	}
	d, err := s.Plan(ctx, month) // ErrNotFound when there is no such plan
	if err == nil && tag.RowsAffected() == 0 {
		return PlanDetail{}, ErrLocked
	}
	return d, err
}

// DeletePlan removes a month's plan and its lines.
func (s *Service) DeletePlan(ctx context.Context, month string) error {
	return s.db.One(ctx, `DELETE FROM ledger.budget_plans WHERE user_id = $1 AND month = to_date($2 || '-01', 'YYYY-MM-DD')`, s.db.UserID, month)
}

// AddLine appends a line to month's plan. ErrNotFound (no such plan), ErrTooMany, ErrBadRef.
func (s *Service) AddLine(ctx context.Context, month string, in LineInput) (Line, error) {
	id := bson.NewObjectID()
	err := s.db.Tx(ctx, func(tx pgx.Tx) error {
		var plan bson.ObjectID
		var n int
		var status string
		if err := tx.QueryRow(ctx, `SELECT p.id, (SELECT count(*) FROM ledger.budget_lines l WHERE l.user_id = p.user_id AND l.plan_id = p.id)::int, p.status
			FROM ledger.budget_plans p WHERE p.user_id = $1 AND p.month = to_date($2 || '-01', 'YYYY-MM-DD') FOR UPDATE`, s.db.UserID, month).Scan(&plan, &n, &status); err != nil {
			return err
		}
		if status != StatusDraft {
			return ErrLocked
		}
		if n >= maxLines {
			return ErrTooMany
		}
		pos := n
		if in.Position != nil {
			pos = *in.Position
		}
		return s.insertLine(ctx, tx, id, plan, pos, in)
	})
	if db.IsMissingRef(err) {
		return Line{}, ErrBadRef
	}
	if err != nil {
		return Line{}, err
	}
	return s.line(ctx, id)
}

// insertLine writes a cleaned line into a plan.
func (s *Service) insertLine(ctx context.Context, tx pgx.Tx, id, plan bson.ObjectID, pos int, in LineInput) error {
	_, err := tx.Exec(ctx, `INSERT INTO ledger.budget_lines (user_id, id, plan_id, position, name, bucket, category_id, owner, split_mode, split_a_bp,
			amount_type, amount_paise, low_paise, high_paise, start_paise, settles_month, ends_month, on_card, note, account_id, vendor_id)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15,
			to_date($16 || '-01', 'YYYY-MM-DD'), to_date($17 || '-01', 'YYYY-MM-DD'), $18, $19, $20, $21)`,
		s.db.UserID, id, plan, pos, in.Name, in.Bucket, in.CategoryID, in.Owner, in.SplitMode, *in.SplitABP,
		in.AmountType, in.AmountPaise, in.LowPaise, in.HighPaise, in.StartPaise, in.SettlesMonth, in.EndsMonth, in.OnCard, in.Note, in.AccountID, in.VendorID)
	return err
}

// UpdateLine replaces a line's editable fields. ErrNotFound, ErrBadRef.
func (s *Service) UpdateLine(ctx context.Context, id bson.ObjectID, in LineInput) (Line, error) {
	err := s.db.Tx(ctx, func(tx pgx.Tx) error {
		if err := s.lockLineDraft(ctx, tx, id); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE ledger.budget_lines SET position = coalesce($3, position), name = $4, bucket = $5, category_id = $6, owner = $7,
			split_mode = $8, split_a_bp = $9, amount_type = $10, amount_paise = $11, low_paise = $12, high_paise = $13, start_paise = $14,
			settles_month = to_date($15 || '-01', 'YYYY-MM-DD'), ends_month = to_date($16 || '-01', 'YYYY-MM-DD'), on_card = $17, note = $18, account_id = $19, vendor_id = $20
		WHERE user_id = $1 AND id = $2`, s.db.UserID, id, in.Position, in.Name, in.Bucket, in.CategoryID, in.Owner, in.SplitMode, *in.SplitABP,
			in.AmountType, in.AmountPaise, in.LowPaise, in.HighPaise, in.StartPaise, in.SettlesMonth, in.EndsMonth, in.OnCard, in.Note, in.AccountID, in.VendorID)
		return err
	})
	if db.IsMissingRef(err) {
		return Line{}, ErrBadRef
	}
	if err != nil {
		return Line{}, err
	}
	return s.line(ctx, id)
}

// DeleteLine removes one line. ErrNotFound, ErrLocked.
func (s *Service) DeleteLine(ctx context.Context, id bson.ObjectID) error {
	return s.db.Tx(ctx, func(tx pgx.Tx) error {
		if err := s.lockLineDraft(ctx, tx, id); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `DELETE FROM ledger.budget_lines WHERE user_id = $1 AND id = $2`, s.db.UserID, id)
		return err
	})
}

// line reads one line back with its month's figures worked out.
func (s *Service) line(ctx context.Context, id bson.ObjectID) (Line, error) {
	var month string
	if err := s.db.QueryRow(ctx, `SELECT to_char(p.month, 'YYYY-MM') FROM ledger.budget_lines l JOIN ledger.budget_plans p ON p.user_id = l.user_id AND p.id = l.plan_id
		WHERE l.user_id = $1 AND l.id = $2`, s.db.UserID, id).Scan(&month); err != nil {
		return Line{}, err
	}
	d, err := s.Plan(ctx, month)
	if err != nil {
		return Line{}, err
	}
	for _, l := range d.Lines {
		if l.ID == id {
			return l, nil
		}
	}
	return Line{}, db.ErrNotFound
}
