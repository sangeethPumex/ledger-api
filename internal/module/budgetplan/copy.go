package budgetplan

import (
	"context"

	"github.com/jackc/pgx/v5"
	"go.mongodb.org/mongo-driver/v2/bson"

	"ledger-backend/internal/db"
)

// carry turns a plan's lines into the ones month should start with. Card dues are left out (they belong to one month's
// statement), and so are lines that have ended by then. Pure.
func carry(month string, lines []Line) []LineInput {
	var out []LineInput
	for _, l := range lines {
		if l.Bucket == BucketCardDues || (l.AmountType == Ends && l.EndsMonth != nil && month > *l.EndsMonth) {
			continue
		}
		split := l.SplitABP
		out = append(out, LineInput{Name: l.Name, Bucket: l.Bucket, CategoryID: l.CategoryID, Owner: l.Owner, SplitMode: l.SplitMode, SplitABP: &split,
			AmountType: l.AmountType, AmountPaise: l.AmountPaise, LowPaise: l.LowPaise, HighPaise: l.HighPaise, StartPaise: l.StartPaise,
			SettlesMonth: l.SettlesMonth, EndsMonth: l.EndsMonth, OnCard: l.OnCard, Note: l.Note,
			AccountID: l.AccountID, VendorID: l.VendorID})
	}
	return out
}

// CopyFrom adds the lines of month from to month's plan, starting that plan (with from's incomes and buffer) when there is none.
// Lines already there are never changed. ErrNotFound (no plan to copy), ErrLocked.
func (s *Service) CopyFrom(ctx context.Context, month, from string) (Filled, error) {
	src, err := s.Plan(ctx, from)
	if err != nil {
		return Filled{}, err
	}
	_, err = s.db.Exec(ctx, `INSERT INTO ledger.budget_plans (user_id, id, household_id, month, income_a_paise, income_b_paise, buffer_paise)
		VALUES ($1, $2, $3, to_date($4 || '-01', 'YYYY-MM-DD'), $5, $6, $7)`,
		s.db.UserID, bson.NewObjectID(), src.Plan.HouseholdID, month, src.Plan.IncomeAPaise, src.Plan.IncomeBPaise, src.Plan.BufferPaise)
	if err != nil && !db.IsDuplicate(err) {
		return Filled{}, err
	}
	return s.addMissing(ctx, month, carry(month, src.Lines))
}

// addMissing appends the lines of want that month's draft plan does not have yet.
func (s *Service) addMissing(ctx context.Context, month string, want []LineInput) (Filled, error) {
	added := 0
	err := s.db.Tx(ctx, func(tx pgx.Tx) error {
		added = 0
		// Lock the plan and read its lines again, so two clicks at once cannot add everything twice.
		var plan bson.ObjectID
		var status string
		if err := tx.QueryRow(ctx, `SELECT id, status FROM ledger.budget_plans WHERE user_id = $1 AND month = to_date($2 || '-01', 'YYYY-MM-DD') FOR UPDATE`,
			s.db.UserID, month).Scan(&plan, &status); err != nil {
			return err
		}
		if status != StatusDraft {
			return ErrLocked
		}
		rows, err := tx.Query(ctx, `SELECT `+lineCols+` FROM ledger.budget_lines WHERE user_id = $1 AND plan_id = $2`, s.db.UserID, plan)
		if err != nil {
			return err
		}
		have, err := pgx.CollectRows(rows, pgx.RowToStructByNameLax[Line])
		if err != nil {
			return err
		}
		for _, in := range missing(have, want) {
			if len(have)+added >= maxLines {
				break
			}
			if err := s.insertLine(ctx, tx, bson.NewObjectID(), plan, len(have)+added, in); err != nil {
				return err
			}
			added++
		}
		return nil
	})
	if err != nil {
		return Filled{}, err
	}
	d, err := s.Plan(ctx, month)
	return Filled{added, d}, err
}
