package alerts

import (
	"context"
	"strings"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"ledger-backend/internal/db"
	"ledger-backend/internal/db/dbtest"
	"ledger-backend/internal/module/funds"
	"ledger-backend/internal/module/stocks"
)

type fixed float64

func (f fixed) Quotes(_ context.Context, symbols []string) (map[string]stocks.Quote, error) {
	out := map[string]stocks.Quote{}
	for _, s := range symbols {
		out[s] = stocks.Quote{Symbol: s, Name: s, Price: float64(f), DomainTried: true, FetchedAt: time.Now()}
	}
	return out, nil
}

// Needs DATABASE_TEST_URL.
func TestAlertFiresOnce(t *testing.T) {
	d := dbtest.New(t)
	ctx, now := context.Background(), time.Now()
	symbol := "AL" + strings.ToUpper(bson.NewObjectID().Hex()[16:]) + ".NS" // quotes are shared by everyone, so use one of our own
	t.Cleanup(func() {
		if _, err := d.Exec(context.Background(), `DELETE FROM ledger.stock_quotes WHERE symbol = $1`, symbol); err != nil {
			t.Error(err)
		}
	})
	s := NewService(d, stocks.NewService(d, fixed(200.5)), funds.NewService(d))
	a, price, err := s.Create(ctx, Input{Kind: "stock", Ref: symbol, Op: "above", Price: 150.25}, now)
	if err != nil || price != 200.5 {
		t.Fatal(price, err)
	}
	if _, _, err := s.Create(ctx, Input{Kind: "stock", Ref: symbol, Op: "below", Price: 10}, now); err != nil {
		t.Fatal(err)
	}
	for _, at := range []time.Time{now, now.Add(time.Minute)} {
		got, err := s.List(ctx, at)
		if err != nil || len(got) != 2 || got[0].ID != a.ID || got[0].TriggeredAt == nil || got[0].TriggeredAt.Sub(now).Abs() > time.Second ||
			*got[0].TriggeredPrice != 200.5 || got[0].Price != 150.25 || got[1].TriggeredAt != nil || got[1].Current == nil {
			t.Fatalf("list: %v %+v", err, got)
		}
	}
	if err := s.Delete(ctx, a.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.Delete(ctx, a.ID); err != db.ErrNotFound {
		t.Fatal(err)
	}
}
