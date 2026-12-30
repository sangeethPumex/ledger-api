package budgetplan

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"ledger-backend/internal/db/dbtest"
	"ledger-backend/internal/ist"
)

func TestTransition(t *testing.T) {
	for _, c := range []struct {
		from, to, month, event string
		err                    error
	}{
		{"draft", "finalised", "2027-01", "finalised", nil},
		{"finalised", "draft", "2027-01", "reopened", nil},
		{"closed", "draft", "2026-11", "reopened", nil},
		{"finalised", "closed", "2026-11", "closed", nil},
		{"draft", "closed", "2026-11", "closed", nil},
		{"finalised", "closed", "2026-12", "", ErrTooEarly},
		{"draft", "draft", "2027-01", "", ErrTransition},
		{"closed", "finalised", "2026-11", "", ErrTransition},
		{"finalised", "finalised", "2027-01", "", ErrTransition},
	} {
		event, err := transition(c.from, c.to, c.month, "2026-12")
		if event != c.event || !errors.Is(err, c.err) {
			t.Errorf("%s to %s in %s: %q %v", c.from, c.to, c.month, event, err)
		}
	}
}

// Needs DATABASE_TEST_URL.
func TestLifecycleCopyAndActuals(t *testing.T) {
	d, ctx := dbtest.New(t), context.Background()
	s := NewService(d, Sources{})
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, ist.Loc)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	_, err := s.SaveHousehold(ctx, mustClean(t, household("A", "B", 7000000, 3000000, nil)))
	must(err)
	_, err = s.CreatePlan(ctx, "2027-01")
	must(err)
	rent := clean(t, LineInput{Name: "Rent", Bucket: BucketCommitment, AmountType: Fixed, AmountPaise: 1600000})
	line, err := s.AddLine(ctx, "2027-01", rent)
	must(err)
	_, err = s.AddLine(ctx, "2027-01", clean(t, LineInput{Name: "Statement", Bucket: BucketCardDues, AmountType: Fixed, AmountPaise: 500000}))
	must(err)

	// Finalised: nothing about it can change until it is reopened.
	pd, err := s.SetStatus(ctx, "2027-01", StatusFinalised, now)
	must(err)
	if pd.Plan.Status != StatusFinalised {
		t.Fatalf("status = %q", pd.Plan.Status)
	}
	if _, err := s.AddLine(ctx, "2027-01", rent); !errors.Is(err, ErrLocked) {
		t.Fatalf("add to a finalised plan: %v", err)
	}
	if _, err := s.UpdateLine(ctx, line.ID, rent); !errors.Is(err, ErrLocked) {
		t.Fatalf("edit a finalised line: %v", err)
	}
	if err := s.DeleteLine(ctx, line.ID); !errors.Is(err, ErrLocked) {
		t.Fatalf("delete a finalised line: %v", err)
	}
	v := int64(1)
	if _, err := s.UpdatePlan(ctx, "2027-01", PlanPatch{BufferPaise: &v}); !errors.Is(err, ErrLocked) {
		t.Fatalf("patch a finalised plan: %v", err)
	}
	if _, err := s.SetStatus(ctx, "2027-01", StatusClosed, now); !errors.Is(err, ErrTooEarly) {
		t.Fatalf("close a month that has not ended: %v", err)
	}

	// Reopen and change: the first finalised snapshot keeps the old figure.
	_, err = s.SetStatus(ctx, "2027-01", StatusDraft, now)
	must(err)
	more := clean(t, LineInput{Name: "Rent", Bucket: BucketCommitment, AmountType: Fixed, AmountPaise: 1700000})
	_, err = s.UpdateLine(ctx, line.ID, more)
	must(err)
	_, err = s.SetStatus(ctx, "2027-01", StatusFinalised, now)
	must(err)
	revs, err := s.Revisions(ctx, "2027-01")
	must(err)
	if len(revs) != 3 || revs[0].Event != "finalised" || revs[1].Event != "reopened" || revs[2].Event != "finalised" {
		t.Fatalf("history = %+v", revs)
	}
	var base Snapshot
	must(json.Unmarshal(revs[0].Snapshot, &base))
	if len(base.Lines) != 2 || base.Lines[0].AmountPaise != 1600000 || base.Summary.CommittedPaise != 2100000 {
		t.Fatalf("baseline = %+v", base)
	}

	// Copy: a new month gets incomes and lines, without card dues; running it again adds nothing.
	got, err := s.CopyFrom(ctx, "2027-02", "2027-01")
	must(err)
	if got.Added != 1 || len(got.Lines) != 1 || got.Lines[0].AmountPaise != 1700000 || got.Plan.Status != StatusDraft || got.Plan.IncomeAPaise != 7000000 {
		t.Fatalf("copy = %+v", got)
	}
	if again, err := s.CopyFrom(ctx, "2027-02", "2027-01"); err != nil || again.Added != 0 {
		t.Fatalf("copy twice: %+v %v", again.Added, err)
	}
	if _, err := s.CopyFrom(ctx, "2027-01", "2027-02"); !errors.Is(err, ErrLocked) {
		t.Fatalf("copy into a finalised plan: %v", err)
	}

	// Actuals: spending by category in India's month, investments apart, bill payments on their own.
	food, sip := bson.NewObjectID(), bson.NewObjectID()
	_, err = d.Exec(ctx, `INSERT INTO ledger.categories (user_id, id, name) VALUES ($1, $2, 'Groceries'), ($1, $3, 'Mutual funds')`, d.UserID, food, sip)
	must(err)
	txn := func(typ string, cat *bson.ObjectID, paise, owed int64, at string) {
		t.Helper()
		_, err := d.Exec(ctx, `INSERT INTO ledger.transactions (user_id, id, raw_id, type, direction, amount_paise, owed_paise, category_id, occurred_at, received_at)
			VALUES ($1, $2, $8, $3, 'debit', $4, $5, $6, $7::timestamptz, $7::timestamptz)`, d.UserID, bson.NewObjectID(), typ, paise, owed, cat, at, bson.NewObjectID())
		must(err)
	}
	txn("expense", &food, 420000, 20000, "2027-01-05T10:00:00+05:30")
	txn("expense", &sip, 1500000, 0, "2027-01-05T10:00:00+05:30")
	txn("expense", nil, 5000, 0, "2027-01-01T00:30:00+05:30")
	txn("expense", &food, 999, 0, "2027-02-01T00:30:00+05:30") // February in India
	txn("card_bill_payment", nil, 800000, 0, "2027-01-10T10:00:00+05:30")
	txn("transfer", nil, 100, 0, "2027-01-10T10:00:00+05:30")

	a, err := s.Actuals(ctx, "2027-01")
	must(err)
	want := map[string]int64{"investment/Mutual funds": 1500000, "spend/Groceries": 400000, "spend/": 5000}
	if len(a.Categories) != len(want) || a.CardBillsPaise != 800000 {
		t.Fatalf("actuals = %+v", a)
	}
	for _, c := range a.Categories {
		if want[c.Kind+"/"+c.Name] != c.Paise {
			t.Fatalf("actual %s/%s = %d", c.Kind, c.Name, c.Paise)
		}
	}
}
