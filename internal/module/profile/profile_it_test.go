package profile

import (
	"context"
	"fmt"
	"testing"

	"ledger-backend/internal/db/dbtest"
)

// A save keeps memory, and memory keeps the newest facts once each. Needs DATABASE_TEST_URL.
func TestProfileStore(t *testing.T) {
	d, ctx := dbtest.New(t), context.Background()
	s := NewService(d)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	if p, err := s.Get(ctx); err != nil || p.SalaryDay != 1 || !p.UpdatedAt.IsZero() {
		t.Fatalf("blank: %+v %v", p, err)
	}
	for i := range maxMemory + 2 {
		must(s.Remember(ctx, fmt.Sprint("fact ", i)))
	}
	must(s.Remember(ctx, "fact 5")) // already there
	if p, err := s.Get(ctx); err != nil || len(p.Memory) != maxMemory || p.Memory[0] != "fact 2" || !p.UpdatedAt.IsZero() {
		t.Fatalf("memory: %+v %v", p, err)
	}
	must(s.Put(ctx, Profile{Salary: 85000.55, SalaryDay: 28, MF: Holding{10.25, 12.5}, Goals: "house", Prior: Prior{Spent: 40000}}))
	must(s.Forget(ctx, "fact 2"))
	p, err := s.Get(ctx)
	must(err)
	if p.Salary != 85000.55 || p.SalaryDay != 28 || p.MF.Current != 12.5 || p.Goals != "house" || p.Prior.Spent != 40000 || p.Prior.YM == "" ||
		len(p.Memory) != maxMemory-1 || p.UpdatedAt.IsZero() {
		t.Fatalf("saved: %+v", p)
	}
}
