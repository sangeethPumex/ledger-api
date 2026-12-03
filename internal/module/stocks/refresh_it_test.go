package stocks

import (
	"context"
	"github.com/jackc/pgx/v5"
	"ledger-backend/internal/db/dbtest"
	"strings"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
)

// gated answers only once released, like a provider that is slow.
type gated struct{ release chan struct{} }

func (g gated) Quotes(_ context.Context, symbols []string) (map[string]Quote, error) {
	<-g.release
	out := map[string]Quote{}
	for _, s := range symbols {
		out[s] = Quote{Symbol: s, Name: s, Price: 200, DomainTried: true, FetchedAt: time.Now()}
	}
	return out, nil
}

// Needs DATABASE_TEST_URL.
func TestPortfolioDoesNotWaitForOldPrices(t *testing.T) {
	d := dbtest.New(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	symbol := "IT" + strings.ToUpper(bson.NewObjectID().Hex()[16:]) + ".NS" // quotes are shared by everyone, so use one of our own
	t.Cleanup(func() {
		if _, err := d.Exec(context.Background(), `DELETE FROM ledger.stock_quotes WHERE symbol = $1`, symbol); err != nil {
			t.Error(err)
		}
	})

	g := gated{make(chan struct{})}
	s := NewService(d, g)
	refreshed := make(chan struct{}, 1)
	s.OnRefresh = func() { refreshed <- struct{}{} }
	if _, err := s.Create(ctx, Input{Symbol: symbol, Quantity: 1, BuyPrice: 50, BuyDate: "2026-01-01"}); err != nil {
		t.Fatal(err)
	}
	old := Quote{Symbol: symbol, Name: "A", Price: 100, DomainTried: true, FetchedAt: time.Now().Add(-30 * 24 * time.Hour)}
	save := func() {
		t.Helper()
		b := &pgx.Batch{}
		queueQuote(b, symbol, old)
		if err := d.SendBatch(ctx, b).Close(); err != nil {
			t.Fatal(err)
		}
	}
	save()

	// The provider is stuck: the saved price comes back anyway, flagged stale. Asking twice starts one refresh.
	for range 2 {
		p, err := s.Portfolio(ctx, time.Now())
		if err != nil || p.Summary.Value != 100 || !p.Summary.Stale {
			t.Fatalf("saved price: %+v %v", p, err)
		}
	}
	g.release <- struct{}{}
	select {
	case <-refreshed:
	case <-ctx.Done():
		t.Fatal("no background refresh")
	}
	p, err := s.Portfolio(ctx, time.Now())
	if err != nil || p.Summary.Value != 200 || p.Summary.Stale {
		t.Fatalf("refreshed price: %+v %v", p, err)
	}

	// A background job waits for the current price.
	save()
	close(g.release)
	if p, err := s.LivePortfolio(ctx, time.Now()); err != nil || p.Summary.Value != 200 {
		t.Fatalf("live: %+v %v", p, err)
	}
}
