package dashboard

import (
	"context"
	"time"

	"ledger-backend/internal/db"
	"ledger-backend/internal/ist"
)

// Month is one calendar month of the cash-flow bars: income and spending, counted as the dashboard counts them.
type Month struct {
	Month  string `json:"month" db:"month"` // YYYY-MM, IST
	Income int64  `json:"incomePaise" db:"income"`
	Spent  int64  `json:"spentPaise" db:"spent"`
}

const chartMonths = 12

// fillMonths lists the last chartMonths months up to now, oldest first, zero where nothing is recorded.
func fillMonths(got []Month, now time.Time) []Month {
	by := map[string]Month{}
	for _, m := range got {
		by[m.Month] = m
	}
	t := now.In(ist.Loc)
	first := time.Date(t.Year(), t.Month()-chartMonths+1, 1, 0, 0, 0, 0, ist.Loc)
	out := make([]Month, chartMonths)
	for i := range out {
		k := first.AddDate(0, i, 0).Format("2006-01")
		out[i] = by[k]
		out[i].Month = k
	}
	return out
}

// Monthly is income and spending for each of the last twelve months.
func (s *Service) Monthly(ctx context.Context, now time.Time) ([]Month, error) {
	t := now.In(ist.Loc)
	from := time.Date(t.Year(), t.Month()-chartMonths+1, 1, 0, 0, 0, 0, ist.Loc)
	to := ist.Midnight(now).AddDate(0, 0, 1)
	got, err := db.All[Month](ctx, s.db, counted+`
		SELECT to_char(occurred_at AT TIME ZONE 'Asia/Kolkata', 'YYYY-MM') AS month,
			coalesce(sum(paise) FILTER (WHERE dir = 'in'), 0)::bigint AS income,
			coalesce(sum(paise) FILTER (WHERE dir = 'out' AND name !~* $4), 0)::bigint AS spent
		FROM named GROUP BY 1`, s.db.UserID, from.UTC(), to.UTC(), investPattern)
	if err != nil {
		return nil, err
	}
	prof, err := s.profile.Get(ctx)
	if err != nil {
		return nil, err
	}
	out := fillMonths(got, now)
	// What happened before Catalyst in the current month, typed in by the user, counts here as it does on the dashboard.
	if last := &out[len(out)-1]; prof.Prior.YM == last.Month {
		last.Income += paise(prof.Prior.Income)
		last.Spent += paise(prof.Prior.Spent)
	}
	return out, nil
}
