package budgetplan

import (
	"context"
	"errors"
	"testing"

	"go.mongodb.org/mongo-driver/v2/bson"

	"ledger-backend/internal/db/dbtest"
)

// Needs DATABASE_TEST_URL.
func TestAccountsVendorsAndSalary(t *testing.T) {
	d, ctx := dbtest.New(t), context.Background()
	s := NewService(d, Sources{})
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	acc, spare, ven := bson.NewObjectID(), bson.NewObjectID(), bson.NewObjectID()
	for _, id := range []bson.ObjectID{acc, spare} {
		_, err := d.Exec(ctx, `INSERT INTO ledger.accounts (user_id, id, name, bank, last4, opening_at) VALUES ($1, $2, $3, $4, '', now())`, d.UserID, id, id.Hex(), id.Hex())
		must(err)
	}
	_, err := d.Exec(ctx, `INSERT INTO ledger.vendors (user_id, id, name) VALUES ($1, $2, 'Landlord')`, d.UserID, ven)
	must(err)
	_, err = s.SaveHousehold(ctx, mustClean(t, household("A", "B", 100, 0, nil)))
	must(err)
	h, err := s.SetSalaryAccount(ctx, "a", &acc)
	must(err)
	if h.Members[0].SalaryAccountID == nil || *h.Members[0].SalaryAccountID != acc {
		t.Fatalf("salary account = %+v", h.Members[0])
	}
	h, err = s.SaveHousehold(ctx, mustClean(t, household("A2", "B", 100, 0, nil)))
	must(err)
	if h.Members[0].SalaryAccountID == nil {
		t.Fatal("saving the household must keep the salary account")
	}
	nope := bson.NewObjectID()
	if _, err := s.SetSalaryAccount(ctx, "a", &nope); !errors.Is(err, ErrBadRef) {
		t.Fatalf("unknown account: %v", err)
	}

	_, err = s.CreatePlan(ctx, "2027-01")
	must(err)
	l, err := s.AddLine(ctx, "2027-01", clean(t, LineInput{Name: "Rent", Bucket: BucketCommitment, AmountType: Fixed, AmountPaise: 5, AccountID: &acc, VendorID: &ven}))
	must(err)
	if l.AccountID == nil || *l.AccountID != acc || l.VendorID == nil || *l.VendorID != ven {
		t.Fatalf("line = %+v", l)
	}
	f, err := s.CopyFrom(ctx, "2027-02", "2027-01")
	must(err)
	if len(f.Lines) != 1 || f.Lines[0].AccountID == nil || f.Lines[0].VendorID == nil {
		t.Fatalf("copy = %+v", f.Lines)
	}

	// The owner sees every account; a partner only those the planner uses.
	all, err := s.Accounts(ctx)
	must(err)
	shared, err := s.Accounts(context.WithValue(ctx, guestKey{}, true))
	must(err)
	if len(all) != 2 || len(shared) != 1 || shared[0].ID != acc {
		t.Fatalf("accounts: owner %+v, partner %+v", all, shared)
	}

	// Deleting a vendor or an account clears it from lines rather than failing.
	_, err = d.Exec(ctx, `DELETE FROM ledger.vendors WHERE user_id = $1 AND id = $2`, d.UserID, ven)
	must(err)
	_, err = d.Exec(ctx, `DELETE FROM ledger.accounts WHERE user_id = $1 AND id = $2`, d.UserID, acc)
	must(err)
	p, err := s.Plan(ctx, "2027-01")
	must(err)
	if p.Lines[0].AccountID != nil || p.Lines[0].VendorID != nil || p.Household.Members[0].SalaryAccountID != nil {
		t.Fatalf("after delete: %+v %+v", p.Lines[0], p.Household.Members[0])
	}
}
