package vendors

import (
	"context"

	"testing"

	"go.mongodb.org/mongo-driver/v2/bson"

	"ledger-backend/internal/db/dbtest"
)

func TestMerge(t *testing.T) {
	d := dbtest.New(t)
	ctx := context.Background()
	s := NewService(d)
	var resynced bool
	s.OnChange = func(context.Context) { resynced = true }

	into, err := s.Create(ctx, "Swiggy Instamart", nil, []string{"instamart@icici"})
	if err != nil {
		t.Fatal(err)
	}
	from, err := s.Create(ctx, "SWIGGY", nil, []string{"swiggy@icici"})
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range []bson.ObjectID{from.ID, from.ID, into.ID} {
		if _, err := d.Exec(ctx, `INSERT INTO ledger.transactions (user_id, id, raw_id, type, amount_paise, occurred_at, received_at, vendor_id)
			VALUES ($1, $2, $3, 'expense', 100, now(), now(), $4)`, d.UserID, bson.NewObjectID(), bson.NewObjectID(), v); err != nil {
			t.Fatal(err)
		}
	}

	if err := s.Merge(ctx, from.ID, from.ID); err != ErrInvalid {
		t.Errorf("merging into itself = %v", err)
	}
	resynced = false
	err = s.Merge(ctx, from.ID, into.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !resynced {
		t.Error("OnChange should run after a merge")
	}
	vs, _ := s.List(ctx)
	if len(vs) != 1 || vs[0].ID != into.ID {
		t.Fatalf("vendors after merge = %+v", vs)
	}
	for _, a := range []string{"instamart@icici", "swiggy@icici", "swiggy"} {
		if !contains(vs[0].Aliases, a) {
			t.Errorf("alias %q missing from %v", a, vs[0].Aliases)
		}
	}
	var n int
	if err := d.QueryRow(ctx, `SELECT count(*) FROM ledger.transactions WHERE user_id = $1 AND vendor_id = $2`, d.UserID, into.ID).Scan(&n); err != nil || n != 3 {
		t.Errorf("%d transactions on the target, want 3", n)
	}
	// A failed merge leaves everything as it was: the target does not exist.
	other, _ := s.Create(ctx, "Other", nil, []string{"other@upi"})
	if err := s.Merge(ctx, other.ID, bson.NewObjectID()); err == nil {
		t.Fatal("merging into a missing vendor should fail")
	}
	if vs, _ = s.List(ctx); len(vs) != 2 {
		t.Errorf("a failed merge must roll back the delete; vendors = %+v", vs)
	}
}

func contains(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

func TestMatchIn(t *testing.T) {
	a, b := bson.NewObjectID(), bson.NewObjectID()
	all := []Vendor{{ID: a, Name: "Swiggy", Aliases: []string{"swiggy@icici"}}, {ID: b, Name: "Zomato", Aliases: []string{"zomato"}}}
	if v := MatchIn(all, "  ZOMATO ", "x"); v == nil || v.ID != b {
		t.Errorf("by name: %v", v)
	}
	if v := MatchIn(all, "", "Paid to SWIGGY@ICICI via UPI"); v == nil || v.ID != a {
		t.Errorf("by alias in text: %v", v)
	}
	if v := MatchIn(all, "Uber", "ride"); v != nil {
		t.Errorf("unknown matched %v", v)
	}
}
