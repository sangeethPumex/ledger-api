package insights

import (
	"context"
	"ledger-backend/internal/db"
	"sort"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"ledger-backend/internal/ist"
)

// Pace is this month's spending against last month's: so far, over the same days last month, in total, and where it is heading.
type Pace struct {
	MonthPaise     int64 `json:"month_paise"`
	PrevSpanPaise  int64 `json:"prev_span_paise"` // last month, same days
	PrevMonthPaise int64 `json:"prev_month_paise"`
	ProjectedPaise int64 `json:"projected_paise"` // at this month's daily average
	DailyAvgPaise  int64 `json:"daily_avg_paise"`
	Day            int   `json:"day"`
	DaysInMonth    int   `json:"days_in_month"`
}

// Mover is one category's spending this month so far against the same days last month.
type Mover struct {
	CategoryID *bson.ObjectID `json:"category_id,omitempty" db:"category_id"`
	Name       string         `json:"name" db:"name"`
	Paise      int64          `json:"paise" db:"paise"`
	PrevPaise  int64          `json:"prev_paise" db:"prev_paise"`
}

// TopVendor is where this month's money went, by payee.
type TopVendor struct {
	Name  string `json:"name"`
	Paise int64  `json:"paise"`
	Count int    `json:"count"`
}

// monthSpend compares this month with last in one pass over two months of spending, grouped by category.
func (s *Service) monthSpend(ctx context.Context, now time.Time) (*Pace, []Mover, error) {
	n := now.In(ist.Loc)
	cur := time.Date(n.Year(), n.Month(), 1, 0, 0, 0, 0, ist.Loc)
	prev := cur.AddDate(0, -1, 0)
	spanEnd := prev.Add(now.Sub(cur)) // the same stretch of last month
	type row struct {
		Mover
		PrevMonth int64 `db:"prev_month"`
	}
	rows, err := db.All[row](ctx, s.db, `SELECT p.category_id, coalesce(c.name, 'Uncategorised') AS name,
			coalesce(sum(p.paise) FILTER (WHERE p.occurred_at >= $3), 0)::bigint AS paise,
			coalesce(sum(p.paise) FILTER (WHERE p.occurred_at < $3 AND p.occurred_at < $4), 0)::bigint AS prev_paise,
			coalesce(sum(p.paise) FILTER (WHERE p.occurred_at < $3), 0)::bigint AS prev_month
		FROM ledger.spend_parts p LEFT JOIN ledger.categories c ON c.user_id = p.user_id AND c.id = p.category_id
		WHERE p.user_id = $1 AND p.occurred_at >= $2 AND p.occurred_at < $5
		GROUP BY p.category_id, c.name`, s.db.UserID, prev.UTC(), cur.UTC(), spanEnd.UTC(), now.Add(time.Hour).UTC())
	if err != nil {
		return nil, nil, err
	}
	p := &Pace{Day: n.Day(), DaysInMonth: cur.AddDate(0, 1, -1).Day()}
	movers := make([]Mover, 0, len(rows))
	for _, r := range rows {
		p.MonthPaise += r.Paise
		p.PrevSpanPaise += r.PrevPaise
		p.PrevMonthPaise += r.PrevMonth
		if r.CategoryID != nil || r.Paise > 0 || r.PrevPaise > 0 {
			movers = append(movers, r.Mover)
		}
	}
	if p.Day > 0 {
		p.DailyAvgPaise = p.MonthPaise / int64(p.Day)
		p.ProjectedPaise = p.DailyAvgPaise * int64(p.DaysInMonth)
	}
	sort.Slice(movers, func(i, j int) bool { return movers[i].Paise+movers[i].PrevPaise > movers[j].Paise+movers[j].PrevPaise })
	if len(movers) > 8 {
		movers = movers[:8]
	}
	return p, movers, nil
}

// topVendors ranks this month's payees from the vendor series already read for the recurring scan.
func topVendors(all []vendorSeries, now time.Time, n int) []TopVendor {
	nn := now.In(ist.Loc)
	from := time.Date(nn.Year(), nn.Month(), 1, 0, 0, 0, 0, ist.Loc)
	out := []TopVendor{}
	for _, v := range all {
		t := TopVendor{Name: v.Name}
		for _, p := range v.Txns {
			if !p.At.Before(from) {
				t.Paise += p.Paise
				t.Count++
			}
		}
		if t.Paise > 0 {
			out = append(out, t)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Paise > out[j].Paise })
	if len(out) > n {
		out = out[:n]
	}
	return out
}
