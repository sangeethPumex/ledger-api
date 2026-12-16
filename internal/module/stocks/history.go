package stocks

import (
	"context"
	"log"
	"sort"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"ledger-backend/internal/ist"
)

// HistoryProvider gives daily closes (IST date -> price) since a time. *Yahoo is one; a provider without it just means no history.
type HistoryProvider interface {
	History(ctx context.Context, symbol string, from time.Time) (map[string]float64, error)
}

// since is how far back closes are kept: the statements begin in June 2026, plus slack so the first days can carry a close over a holiday.
var since = time.Date(2026, 5, 15, 0, 0, 0, 0, ist.Loc)

// tried remembers when each symbol was last asked for, so a quiet weekend does not mean a Yahoo call every tick.
var (
	triedMu sync.Mutex
	tried   = map[string]time.Time{}
)

const retryAfter = 6 * time.Hour

// SyncPrices saves the closes the table lacks for the symbols in lots. It reports whether any new close was stored.
// A symbol Yahoo cannot answer is skipped and retried later; the rest still go in.
func (s *Service) SyncPrices(ctx context.Context, lots []Lot, now time.Time) (bool, error) {
	h, ok := s.prices.(HistoryProvider)
	if !ok {
		return false, nil
	}
	seen := map[string]bool{}
	var changed bool
	for _, l := range lots {
		if seen[l.Symbol] {
			continue
		}
		seen[l.Symbol] = true
		triedMu.Lock()
		skip := now.Sub(tried[l.Symbol]) < retryAfter
		if !skip {
			tried[l.Symbol] = now
		}
		triedMu.Unlock()
		if skip {
			continue
		}
		var last *time.Time
		if err := s.db.QueryRow(ctx, `SELECT max(day)::timestamptz FROM ledger.stock_prices WHERE symbol = $1`, l.Symbol).Scan(&last); err != nil {
			return changed, err
		}
		from := since
		if last != nil {
			from = last.AddDate(0, 0, -3) // overlap a few days: the last close may have been a half day
		}
		got, err := h.History(ctx, l.Symbol, from)
		if err != nil {
			log.Printf("stock history %s: %v", l.Symbol, err)
			continue
		}
		b := &pgx.Batch{}
		for day, c := range got {
			b.Queue(`INSERT INTO ledger.stock_prices (symbol, day, close) VALUES ($1, $2::text::date, $3)
				ON CONFLICT (symbol, day) DO NOTHING`, l.Symbol, day, c)
		}
		if err := s.db.SendBatch(ctx, b).Close(); err != nil {
			return changed, err
		}
		changed = changed || (last == nil && len(got) > 0) || (last != nil && newestAfter(got, *last))
	}
	return changed, nil
}

// newestAfter is whether got has a day later than last (a day already saved is not news).
func newestAfter(got map[string]float64, last time.Time) bool {
	cut := last.In(ist.Loc).Format("2006-01-02")
	for d := range got {
		if d > cut {
			return true
		}
	}
	return false
}

// Closes reads the saved closes for the symbols: symbol -> IST date -> price.
func (s *Service) Closes(ctx context.Context, symbols []string) (map[string]map[string]float64, error) {
	out := map[string]map[string]float64{}
	if len(symbols) == 0 {
		return out, nil
	}
	rows, err := s.db.Query(ctx, `SELECT symbol, day::text, close::float8 FROM ledger.stock_prices WHERE symbol = ANY($1)`, symbols)
	if err != nil {
		return nil, err
	}
	var sym, day string
	var c float64
	_, err = pgx.ForEachRow(rows, []any{&sym, &day, &c}, func() error {
		if out[sym] == nil {
			out[sym] = map[string]float64{}
		}
		out[sym][day] = c
		return nil
	})
	return out, err
}

// CloseOn is the last close on or before day, looking back up to 10 days (weekends, holidays). ok is false when there is none.
func CloseOn(closes map[string]float64, day string) (float64, bool) {
	d, err := time.ParseInLocation("2006-01-02", day, ist.Loc)
	if err != nil {
		return 0, false
	}
	for i := 0; i < 10; i++ {
		if c, ok := closes[d.AddDate(0, 0, -i).Format("2006-01-02")]; ok {
			return c, true
		}
	}
	return 0, false
}

// Symbols lists the distinct symbols of lots.
func Symbols(lots []Lot) []string {
	seen, out := map[string]bool{}, []string{}
	for _, l := range lots {
		if !seen[l.Symbol] {
			seen[l.Symbol] = true
			out = append(out, l.Symbol)
		}
	}
	sort.Strings(out)
	return out
}
