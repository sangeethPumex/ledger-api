package brainjogger

import (
	"context"
	"testing"
	"time"

	"ledger-backend/internal/db"
	"ledger-backend/internal/db/dbtest"
)

// Needs DATABASE_TEST_URL.
func TestListsEndToEnd(t *testing.T) {
	s := NewService(dbtest.New(t))
	ctx, now := context.Background(), time.Now().UTC()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	l, msg := Input{Title: "Mall", Kind: "shopping", RemindAt: now.Add(20 * time.Minute).Format(time.RFC3339), Items: []ItemInput{{ID: "a", Name: "Milk", EstPaise: 6000}, {ID: "a", Name: "Bread"}}}.Parse()
	if msg != "" {
		t.Fatal(msg)
	}
	must(s.Create(ctx, l))
	s.Tick(ctx, now)
	s.Tick(ctx, now)
	ls, err := s.List(ctx)
	must(err)
	if len(ls) != 1 || len(ls[0].Items) != 2 || ls[0].Items[0].Name != "Milk" || len(ls[0].Notified) != 1 || ls[0].Notified[0] != 30 {
		t.Fatalf("lists: %+v", ls)
	}
	id := ls[0].ID
	must(s.Update(ctx, id, l))
	if ls, err = s.List(ctx); err != nil || len(ls[0].Notified) != 0 {
		t.Fatalf("update should re-arm: %v %+v", err, ls)
	}
	if _, err := s.SetBought(ctx, id, "nope", true); err != db.ErrNotFound {
		t.Fatalf("unknown item: %v", err)
	}
	if gone, err := s.SetBought(ctx, id, ls[0].Items[0].ID, true); err != nil || gone {
		t.Fatal(gone, err)
	}
	if gone, err := s.SetBought(ctx, id, ls[0].Items[1].ID, true); err != nil || !gone {
		t.Fatal("last item should delete the list", gone, err)
	}
	if err := s.Delete(ctx, id); err != db.ErrNotFound {
		t.Fatalf("delete: %v", err)
	}
	var sub Subscription
	sub.Endpoint, sub.Keys.Auth = "https://push.example/1", "x"
	must(s.Subscribe(ctx, sub))
	must(s.Subscribe(ctx, sub))
	must(s.Unsubscribe(ctx, sub.Endpoint))
}
