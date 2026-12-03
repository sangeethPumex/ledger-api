package statements

import (
	"context"
	"ledger-backend/internal/db/dbtest"
	"testing"

	"ledger-backend/internal/module/accounts"
	"ledger-backend/internal/module/categories"
	"ledger-backend/internal/module/vendors"
)

// Needs DATABASE_TEST_URL.
func TestImportTwice(t *testing.T) {
	d, ctx := dbtest.New(t), context.Background()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	acc, err := accounts.NewService(ctx, d)
	must(err)
	ven := vendors.NewService(d)
	cat, err := categories.NewService(ctx, d)
	must(err)
	a, err := acc.Create(ctx, accounts.Account{Name: "k", Bank: "Kotak Bank", Last4: "9959"})
	must(err)
	s := NewService(d, acc, ven, cat, "Jane Doe")
	files := []File{{"k.txt", []byte(kotakText)}}
	count := func() (n int64) {
		t.Helper()
		must(d.QueryRow(ctx, `SELECT count(*) FROM ledger.transactions WHERE user_id = $1`, d.UserID).Scan(&n))
		return n
	}

	rep, err := s.Import(ctx, a.ID, files, "", false, nil)
	must(err)
	if len(rep.Add) != 2 || rep.Applied || count() != 0 {
		t.Fatalf("preview: add %d, applied %v, stored %d", len(rep.Add), rep.Applied, count())
	}
	rep, err = s.Import(ctx, a.ID, files, "", true, nil)
	must(err)
	if !rep.Applied || count() != 2 {
		t.Fatalf("import: applied %v, stored %d", rep.Applied, count())
	}
	rep, err = s.Import(ctx, a.ID, files, "", true, nil)
	must(err)
	if rep.AlreadyThere != 2 || len(rep.Add) != 0 || count() != 2 {
		t.Fatalf("again: there %d, add %d, stored %d", rep.AlreadyThere, len(rep.Add), count())
	}
	// A deleted transaction comes back, over the raw message it left behind.
	must(d.One(ctx, `DELETE FROM ledger.transactions WHERE user_id = $1 AND id = (SELECT min(id) FROM ledger.transactions WHERE user_id = $1)`, d.UserID))
	rep, err = s.Import(ctx, a.ID, files, "", true, nil)
	must(err)
	if len(rep.Add) != 1 || count() != 2 {
		t.Fatalf("after delete: add %d, stored %d", len(rep.Add), count())
	}
}
