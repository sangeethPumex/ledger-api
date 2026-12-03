package insights

import (
	"context"
	"fmt"
	"github.com/jackc/pgx/v5"
	"strings"
	"time"

	"ledger-backend/internal/ist"
)

const patternWeeks = 26

type Bucket struct {
	Paise int64 `json:"paise"`
	Count int   `json:"count"`
}

// Patterns is when the user spends: per weekday (Sunday first), per hour of the day (IST), and plain-language notes about both.
type Patterns struct {
	Weekdays [7]Bucket  `json:"weekdays"`
	Hours    [24]Bucket `json:"hours"`
	Notes    []string   `json:"notes"`
}

// patterns buckets the last 26 weeks of spending by IST weekday and hour in one scan (grouping sets).
func (s *Service) patterns(ctx context.Context, now time.Time) (*Patterns, error) {
	end := ist.Midnight(now).AddDate(0, 0, 1)
	start := end.AddDate(0, 0, -patternWeeks*7)
	// Hours use when the message arrived: SMS dates carry no time, so occurred_at is midnight.
	rows, err := s.db.Query(ctx, `SELECT dow, hour, sum(paise)::bigint, count(*) FROM (
			SELECT extract(dow FROM occurred_at AT TIME ZONE 'Asia/Kolkata')::int AS dow, -- 0 is Sunday
				extract(hour FROM received_at AT TIME ZONE 'Asia/Kolkata')::int AS hour, paise
			FROM ledger.spend WHERE user_id = $1 AND occurred_at >= $2 AND occurred_at < $3
		) x GROUP BY GROUPING SETS ((dow), (hour))`, s.db.UserID, start.UTC(), end.UTC())
	if err != nil {
		return nil, err
	}
	p := &Patterns{Notes: []string{}}
	var dow, hour *int
	var b Bucket
	if _, err := pgx.ForEachRow(rows, []any{&dow, &hour, &b.Paise, &b.Count}, func() error {
		if dow != nil {
			p.Weekdays[*dow] = b
		} else if hour != nil {
			p.Hours[*hour] = b
		}
		dow, hour = nil, nil
		return nil
	}); err != nil {
		return nil, err
	}
	var occ [7]int // how many of each weekday fall in the window, so averages are per day, not per transaction
	for d := start; d.Before(end); d = d.AddDate(0, 0, 1) {
		occ[d.Weekday()]++
	}
	p.Notes = commentary(p, occ, patternWeeks*7)
	return p, nil
}

// inr writes paise as ₹ with Indian digit grouping and no decimals (₹1,23,456).
func inr(paise int64) string {
	s := fmt.Sprint((paise + 50) / 100)
	if len(s) <= 3 {
		return "₹" + s
	}
	head, tail := s[:len(s)-3], s[len(s)-3:]
	parts := []string{tail}
	for len(head) > 2 {
		parts = append([]string{head[len(head)-2:]}, parts...)
		head = head[:len(head)-2]
	}
	return "₹" + strings.Join(append([]string{head}, parts...), ",")
}

var dayNames = [7]string{"Sundays", "Mondays", "Tuesdays", "Wednesdays", "Thursdays", "Fridays", "Saturdays"}

// commentary turns the buckets into a few observations worth reading. Pure.
func commentary(p *Patterns, occ [7]int, days int) []string {
	var total int64
	for _, b := range p.Weekdays {
		total += b.Paise
	}
	notes := []string{}
	if total == 0 || days == 0 {
		return notes
	}
	typical := float64(total) / float64(days) // an average day
	best, bestAvg := 0, 0.0
	for i, b := range p.Weekdays {
		if occ[i] == 0 {
			continue
		}
		if avg := float64(b.Paise) / float64(occ[i]); avg > bestAvg {
			best, bestAvg = i, avg
		}
	}
	if f := bestAvg / typical; f >= 1.3 {
		notes = append(notes, fmt.Sprintf("%s are your heaviest day: %s on average, %.1fx a typical day.", dayNames[best], inr(int64(bestAvg)), f))
	}
	weekend := p.Weekdays[0].Paise + p.Weekdays[6].Paise
	if share := float64(weekend) / float64(total); share >= 2.0/7*1.25 || share <= 2.0/7*0.75 {
		notes = append(notes, fmt.Sprintf("Weekends take %d%% of your spending, from 2 of every 7 days.", int(share*100+0.5)))
	}
	var late int64
	for _, h := range []int{22, 23, 0, 1, 2, 3} {
		late += p.Hours[h].Paise
	}
	if share := float64(late) / float64(total); share >= 0.15 {
		notes = append(notes, fmt.Sprintf("%d%% of your spending happens between 10pm and 4am.", int(share*100+0.5)))
	}
	parts := []struct {
		name  string
		hours []int
	}{
		{"morning (5am-12pm)", []int{5, 6, 7, 8, 9, 10, 11}},
		{"afternoon (12-5pm)", []int{12, 13, 14, 15, 16}},
		{"evening (5-10pm)", []int{17, 18, 19, 20, 21}},
		{"late night (10pm-5am)", []int{22, 23, 0, 1, 2, 3, 4}},
	}
	topName, top := "", int64(0)
	for _, part := range parts {
		var sum int64
		for _, h := range part.hours {
			sum += p.Hours[h].Paise
		}
		if sum > top {
			topName, top = part.name, sum
		}
	}
	if top > 0 {
		notes = append(notes, fmt.Sprintf("Most of it lands in the %s: %d%% of the total.", topName, int(float64(top)/float64(total)*100+0.5)))
	}
	return notes
}
