package views

import (
	"context"
	"fmt"
	"testing"

	"ledger-backend/internal/db"
	"ledger-backend/internal/db/dbtest"
)

// Needs DATABASE_TEST_URL.
func TestSaveReplacesAndCaps(t *testing.T) {
	s := NewService(dbtest.New(t))
	ctx := context.Background()
	for i := range maxViews {
		if err := s.Save(ctx, fmt.Sprintf("v%02d", i), map[string]string{"q": "a"}); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Save(ctx, "one too many", map[string]string{"q": "a"}); err != ErrInvalid {
		t.Fatalf("cap: %v", err)
	}
	if err := s.Save(ctx, "v00", map[string]string{"q": "b"}); err != nil {
		t.Fatalf("replace at the cap: %v", err)
	}
	vs, err := s.List(ctx)
	if err != nil || len(vs) != maxViews || vs[0].Name != "v00" || vs[0].Filter["q"] != "b" {
		t.Fatalf("list: %v %+v", err, vs)
	}
	if err := s.Delete(ctx, vs[0].ID); err != nil {
		t.Fatal(err)
	}
	if err := s.Delete(ctx, vs[0].ID); err != db.ErrNotFound {
		t.Fatal(err)
	}
}
