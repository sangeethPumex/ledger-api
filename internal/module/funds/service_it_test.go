package funds

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"go.mongodb.org/mongo-driver/v2/bson"

	"ledger-backend/internal/db"
	"ledger-backend/internal/db/dbtest"
)

// Rupees, SIP history and instalments survive the round trip through paise and child rows. Needs DATABASE_TEST_URL.
func TestFundStore(t *testing.T) {
	d, ctx := dbtest.New(t), context.Background()
	s, now := NewService(d), time.Now()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	nav := 125.4321
	own := &Fund{ID: bson.NewObjectID(), Code: 1, Name: "Alpha", Platform: "Coin", Type: "Equity", Membership: "Standalone",
		Units: 10.5, AvgNav: 100, Invested: 1050.25, Nav: &nav, NavDate: "2026-10-01", JoinedAt: "2026-01-05",
		Sip: &Sip{Amount: 500.50, Day: 5, Changes: []SipChange{{"2026-02-01", 400, 500.50}}}}
	genius := &Fund{ID: bson.NewObjectID(), Code: 2, Name: "Beta", Platform: "ET", Type: "Debt", Membership: "Genius", Units: 1, AvgNav: 100, Invested: 100, Nav: &nav}
	must(d.Tx(ctx, func(tx pgx.Tx) error {
		if err := s.save(ctx, tx, own); err != nil {
			return err
		}
		return s.save(ctx, tx, genius)
	}))
	if ok, err := s.RecordSip(ctx, own.ID); err != nil || !ok {
		t.Fatal(ok, err)
	}
	got, err := s.get(ctx, own.ID)
	must(err)
	if got.Invested != 1550.75 || len(got.Instalments) != 1 || got.Instalments[0].Amount != 500.50 || got.Sip == nil ||
		len(got.Sip.Changes) != 1 || got.Sip.Changes[0].From != 400 || got.Nav == nil || *got.Nav != nav || got.NavDate != "2026-10-01" || got.AccountID != "" {
		t.Fatalf("fund: %+v %+v", got, got.Sip)
	}
	must(s.SetGeniusSip(ctx, &GeniusSip{Sip: Sip{Amount: 1000, Day: 7}}))
	must(s.SetGeniusSip(ctx, &GeniusSip{Sip: Sip{Amount: 1200.75, Day: 7}}))
	g, err := s.GeniusSip(ctx)
	must(err)
	if g == nil || g.Amount != 1200.75 || len(g.Changes) != 1 || g.Changes[0].From != 1000 {
		t.Fatalf("genius sip: %+v", g)
	}
	if ok, err := s.RecordGeniusSip(ctx); err != nil || !ok {
		t.Fatal(ok, err)
	}
	sum, err := s.Summary(ctx, now)
	must(err)
	if sum.Count != 2 || sum.Invested != 1550.75+1300.75 || sum.SipMonthly != 500.50+1200.75 || len(sum.Sips) != 2 || len(sum.ByType) != 2 || sum.AsOf != "2026-10-01" {
		t.Fatalf("summary: %+v", sum)
	}
	if ok, err := s.Exit(ctx, own.ID, ExitReq{}, now); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if ok, err := s.Exit(ctx, own.ID, ExitReq{}, now); err != nil || ok {
		t.Fatal("second exit", ok, err)
	}
	if ok, err := s.Reenter(ctx, own.ID, now); err != nil || !ok {
		t.Fatal(ok, err)
	}
	must(s.SetGeniusSip(ctx, nil))
	if g, err := s.GeniusSip(ctx); err != nil || g != nil {
		t.Fatal(g, err)
	}
	must(s.Delete(ctx, own.ID))
	if _, err := s.get(ctx, own.ID); err != db.ErrNotFound {
		t.Fatal(err)
	}
}
