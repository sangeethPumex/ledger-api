package stocks

import (
	"context"
	"github.com/jackc/pgx/v5"
	"ledger-backend/internal/db"
	"log"
	"sync/atomic"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
)

type Service struct {
	db     *db.DB
	prices PriceProvider
	// OnRefresh, when set, runs after new quotes are saved.
	OnRefresh  func()
	refreshing atomic.Bool // one background refresh at a time
}

func NewService(d *db.DB, prices PriceProvider) *Service { return &Service{db: d, prices: prices} }

// Lots lists every purchase, oldest first.
func (s *Service) Lots(ctx context.Context) ([]Lot, error) {
	return db.All[Lot](ctx, s.db, `SELECT id, symbol, quantity::float8 AS quantity, buy_price::float8 AS buy_price, coalesce(buy_date::text, '') AS buy_date, platform
		FROM ledger.stocks WHERE user_id = $1 ORDER BY buy_date NULLS FIRST, id`, s.db.UserID)
}

// Quotes prices the symbols. Only missing or stale ones hit the provider, in one batch, and the call waits for it; if it
// fails, the last cached quote is used (its FetchedAt then predates freshAt(now)) instead of returning an error.
func (s *Service) Quotes(ctx context.Context, symbols []string, now time.Time) (map[string]Quote, error) {
	quotes, err := s.cached(ctx, symbols)
	if err != nil {
		return nil, err
	}
	missing, stale := outdated(symbols, quotes, freshAt(now))
	s.fetch(ctx, append(missing, stale...), quotes)
	return quotes, nil
}

// quotesNow is Quotes for a page load: saved quotes are returned at once and the stale ones are refreshed in the
// background. Only a symbol that has never been priced is waited for, as there is nothing to show for it.
func (s *Service) quotesNow(ctx context.Context, symbols []string, now time.Time) (map[string]Quote, error) {
	quotes, err := s.cached(ctx, symbols)
	if err != nil {
		return nil, err
	}
	missing, stale := outdated(symbols, quotes, freshAt(now))
	s.fetch(ctx, missing, quotes)
	if len(stale) > 0 && s.refreshing.CompareAndSwap(false, true) {
		go func() {
			defer s.refreshing.Store(false)
			bg, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()
			s.fetch(bg, stale, map[string]Quote{})
		}()
	}
	return quotes, nil
}

// cached reads the saved quotes. Quotes are market data, so the table has no user.
func (s *Service) cached(ctx context.Context, symbols []string) (map[string]Quote, error) {
	quotes := map[string]Quote{}
	if len(symbols) == 0 {
		return quotes, nil
	}
	saved, err := db.All[Quote](ctx, s.db, `SELECT symbol, name, domain, domain_tried, price::float8 AS price, prev_close::float8 AS prev_close, fetched_at
		FROM ledger.stock_quotes WHERE symbol = ANY($1)`, symbols)
	if err != nil {
		return nil, err
	}
	for _, q := range saved {
		quotes[q.Symbol] = q
	}
	return quotes, nil
}

// outdated splits the symbols that need the provider: missing have no saved quote, stale have one that is old or incomplete.
func outdated(symbols []string, quotes map[string]Quote, fresh time.Time) (missing, stale []string) {
	for _, sym := range symbols {
		if q, ok := quotes[sym]; !ok {
			missing = append(missing, sym)
		} else if q.Name == "" || !q.DomainTried || q.FetchedAt.Before(fresh) {
			stale = append(stale, sym)
		}
	}
	return missing, stale
}

// fetch prices need from the provider, saves what comes back and puts it into quotes.
func (s *Service) fetch(ctx context.Context, need []string, quotes map[string]Quote) {
	if len(need) == 0 {
		return
	}
	got, err := s.prices.Quotes(ctx, need)
	if err != nil {
		log.Printf("quotes: %v (serving cache)", err)
	}
	b := &pgx.Batch{}
	for sym, q := range got {
		quotes[sym] = q
		queueQuote(b, sym, q)
	}
	if err := s.db.SendBatch(ctx, b).Close(); err != nil {
		log.Printf("quote save: %v", err)
	}
	if len(got) > 0 && s.OnRefresh != nil {
		s.OnRefresh()
	}
}

// Portfolio values every lot at the saved prices, refreshing old ones in the background; Summary.Stale says some are old.
func (s *Service) Portfolio(ctx context.Context, now time.Time) (*Portfolio, error) {
	return s.value(ctx, now, s.quotesNow)
}

// LivePortfolio is Portfolio after waiting for current prices, for background jobs that record them.
func (s *Service) LivePortfolio(ctx context.Context, now time.Time) (*Portfolio, error) {
	return s.value(ctx, now, s.Quotes)
}

func (s *Service) value(ctx context.Context, now time.Time, price func(context.Context, []string, time.Time) (map[string]Quote, error)) (*Portfolio, error) {
	lots, err := s.Lots(ctx)
	if err != nil {
		return nil, err
	}
	seen, symbols := map[string]bool{}, []string{}
	for _, l := range lots {
		if !seen[l.Symbol] {
			seen[l.Symbol] = true
			symbols = append(symbols, l.Symbol)
		}
	}
	quotes, err := price(ctx, symbols, now)
	if err != nil {
		return nil, err
	}
	p := Compute(lots, quotes, freshAt(now))
	return &p, nil
}

func queueQuote(b *pgx.Batch, symbol string, q Quote) {
	b.Queue(`INSERT INTO ledger.stock_quotes (symbol, name, domain, domain_tried, price, prev_close, fetched_at) VALUES ($1, $2, $3, $4, $5, $6, $7)
		ON CONFLICT (symbol) DO UPDATE SET name = EXCLUDED.name, domain = EXCLUDED.domain, domain_tried = EXCLUDED.domain_tried,
			price = EXCLUDED.price, prev_close = EXCLUDED.prev_close, fetched_at = EXCLUDED.fetched_at`,
		symbol, q.Name, q.Domain, q.DomainTried, q.Price, q.PrevClose, q.FetchedAt)
}

func (s *Service) Create(ctx context.Context, in Input) (*Lot, error) {
	l := &Lot{ID: bson.NewObjectID(), Symbol: in.Symbol, Quantity: in.Quantity, BuyPrice: in.BuyPrice, BuyDate: in.BuyDate, Platform: in.Platform}
	_, err := s.db.Exec(ctx, `INSERT INTO ledger.stocks (user_id, id, symbol, quantity, buy_price, buy_date, platform) VALUES ($1, $2, $3, $4, $5, nullif($6, '')::date, $7)`,
		s.db.UserID, l.ID, l.Symbol, l.Quantity, l.BuyPrice, l.BuyDate, l.Platform)
	return l, err
}

func (s *Service) Update(ctx context.Context, id bson.ObjectID, in Input) error {
	return s.db.One(ctx, `UPDATE ledger.stocks SET symbol = $3, quantity = $4, buy_price = $5, buy_date = nullif($6, '')::date, platform = $7
		WHERE user_id = $1 AND id = $2`, s.db.UserID, id, in.Symbol, in.Quantity, in.BuyPrice, in.BuyDate, in.Platform)
}

func (s *Service) Delete(ctx context.Context, id bson.ObjectID) error {
	return s.db.One(ctx, `DELETE FROM ledger.stocks WHERE user_id = $1 AND id = $2`, s.db.UserID, id)
}
