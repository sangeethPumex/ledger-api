package budgetplan

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"go.mongodb.org/mongo-driver/v2/bson"

	"ledger-backend/internal/db"
	"ledger-backend/internal/db/dbtest"
)

type member = struct {
	Slot         string `json:"slot"`
	Name         string `json:"name"`
	LinkedUserID *int64 `json:"linked_user_id"`
	IncomePaise  int64  `json:"income_paise"`
}

func household(a, b string, ia, ib int64, linkB *int64) HouseholdInput {
	in := HouseholdInput{Name: "Home"}
	in.Members = []member{{"a", a, nil, ia}, {"b", b, linkB, ib}}
	return in
}

func clean(t *testing.T, in LineInput) LineInput {
	t.Helper()
	if msg := in.Clean(); msg != "" {
		t.Fatalf("clean: %s", msg)
	}
	return in
}

// Needs DATABASE_TEST_URL.
func TestHouseholdPlanAndLines(t *testing.T) {
	d, ctx := dbtest.New(t), context.Background()
	s := NewService(d, Sources{})
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}

	// Nothing exists yet, and a plan cannot be started without a household.
	if _, err := s.Household(ctx); !errors.Is(err, db.ErrNotFound) {
		t.Fatalf("household before setup: %v", err)
	}
	if _, err := s.CreatePlan(ctx, "2027-01"); !errors.Is(err, ErrNoHousehold) {
		t.Fatalf("plan without household: %v", err)
	}

	// Names are free text and both can be changed later.
	in := household("Sangeeth", "Silpa", 6675200, 0, nil)
	must(func() error { _, err := s.SaveHousehold(ctx, mustClean(t, in)); return err }())
	h, err := s.Household(ctx)
	must(err)
	if len(h.Members) != 2 || h.Members[0].Name != "Sangeeth" || h.Members[1].Name != "Silpa" || h.Members[0].IncomePaise != 6675200 {
		t.Fatalf("household = %+v", h)
	}
	h2, err := s.SaveHousehold(ctx, mustClean(t, household("Sangeeth P", "Silpa S", 6675200, 4500000, nil)))
	must(err)
	if h2.ID != h.ID || h2.Members[0].Name != "Sangeeth P" || h2.Members[1].IncomePaise != 4500000 {
		t.Fatalf("a second save must update the same household: %+v", h2)
	}
	if _, err := s.SaveHousehold(ctx, mustClean(t, household("A", "B", 0, 0, p64(-1)))); !errors.Is(err, ErrBadRef) {
		t.Fatalf("a linked user that does not exist: %v", err)
	}

	// A plan starts from the partners' usual incomes, one per month.
	pd, err := s.CreatePlan(ctx, "2027-01")
	must(err)
	if pd.Plan.Month != "2027-01" || pd.Plan.IncomeAPaise != 6675200 || pd.Plan.IncomeBPaise != 4500000 || len(pd.Lines) != 0 {
		t.Fatalf("new plan = %+v", pd.Plan)
	}
	if _, err := s.CreatePlan(ctx, "2027-01"); !errors.Is(err, ErrExists) {
		t.Fatalf("duplicate month: %v", err)
	}
	if _, err := s.CreatePlan(ctx, "2027-02"); err != nil {
		t.Fatal(err)
	}

	// Lines: a fixed rent, a card bill with a range, and the wedding tapering to nothing after the events.
	cat := bson.NewObjectID()
	_, err = d.Exec(ctx, `INSERT INTO ledger.categories (user_id, id, name) VALUES ($1, $2, 'Rent')`, d.UserID, cat)
	must(err)
	rent, err := s.AddLine(ctx, "2027-01", clean(t, LineInput{Name: "Rent", Bucket: BucketCommitment, CategoryID: &cat, AmountType: Fixed, AmountPaise: 1600000}))
	must(err)
	card, err := s.AddLine(ctx, "2027-01", clean(t, LineInput{Name: "Card bills", Bucket: BucketCardDues, Owner: OwnerA, AmountType: Estimated,
		AmountPaise: 2000000, LowPaise: p64(1000000), HighPaise: p64(3500000), OnCard: true}))
	must(err)
	wed, err := s.AddLine(ctx, "2027-01", clean(t, LineInput{Name: "Wedding shopping", Bucket: BucketWedding, AmountType: Tapering,
		AmountPaise: 0, StartPaise: p64(1500000), SettlesMonth: ps("2027-02")}))
	must(err)
	if rent.CategoryID == nil || *rent.CategoryID != cat || rent.Effective.Expected != 1600000 || rent.ShareA != 800000 || rent.ShareB != 800000 {
		t.Fatalf("rent = %+v", rent)
	}
	if card.Effective != (Range{1000000, 2000000, 3500000}) || card.ShareA != 2000000 || card.ShareB != 0 || !card.OnCard {
		t.Fatalf("card = %+v", card)
	}
	if wed.Effective.Expected != 1500000 || wed.SettlesMonth == nil || *wed.SettlesMonth != "2027-02" {
		t.Fatalf("wedding in January = %+v", wed)
	}

	got, err := s.Plan(ctx, "2027-01")
	must(err)
	if len(got.Lines) != 3 || got.Lines[0].ID != rent.ID || got.Lines[2].ID != wed.ID {
		t.Fatalf("lines should keep the order they were added in: %+v", got.Lines)
	}
	sum := got.Summary
	if sum.IncomePaise != 11175200 || sum.CommittedPaise != 3600000 || sum.SpendingPaise != 1500000 || sum.ExpectedExtra != 11175200-5100000 ||
		sum.SafeExtra != 11175200-(1600000+3500000+1500000) {
		t.Fatalf("summary = %+v", sum)
	}

	// The same wedding line is worth nothing in February, from the same row.
	if r := wed.EffectiveIn("2027-02"); r.Expected != 0 {
		t.Fatalf("wedding in February: %+v", r)
	}

	// Edit a line, then the plan header.
	card.AmountPaise = 1800000
	upd, err := s.UpdateLine(ctx, card.ID, clean(t, LineInput{Name: "Card bills", Bucket: BucketCardDues, Owner: OwnerA, AmountType: Estimated,
		AmountPaise: 1800000, LowPaise: p64(900000), HighPaise: p64(3000000), OnCard: true}))
	must(err)
	if upd.Effective != (Range{900000, 1800000, 3000000}) {
		t.Fatalf("updated card = %+v", upd.Effective)
	}
	// A line can change amount type; fields of the old type go.
	upd, err = s.UpdateLine(ctx, card.ID, clean(t, LineInput{Name: "Card bills", Bucket: BucketCardDues, Owner: OwnerA, AmountType: Fixed, AmountPaise: 500000}))
	must(err)
	if upd.LowPaise != nil || upd.HighPaise != nil || upd.Effective != (Range{500000, 500000, 500000}) {
		t.Fatalf("estimate turned fixed = %+v", upd)
	}
	buf, note := int64(50000), " tight month "
	pd, err = s.UpdatePlan(ctx, "2027-01", PlanPatch{BufferPaise: &buf, Note: &note})
	must(err)
	if pd.Plan.BufferPaise != 50000 || pd.Plan.IncomeAPaise != 6675200 || pd.Summary.BufferPaise != 50000 {
		t.Fatalf("patch should change only what it names: %+v", pd.Plan)
	}
	if _, err := s.UpdatePlan(ctx, "2030-01", PlanPatch{BufferPaise: &buf}); !errors.Is(err, db.ErrNotFound) {
		t.Fatalf("patch of a missing plan: %v", err)
	}

	// A category that does not belong to the owner is refused.
	other := bson.NewObjectID()
	if _, err := s.AddLine(ctx, "2027-01", clean(t, LineInput{Name: "x", Bucket: BucketFlexible, CategoryID: &other, AmountType: Fixed, AmountPaise: 1})); !errors.Is(err, ErrBadRef) {
		t.Fatalf("unknown category: %v", err)
	}
	if _, err := s.AddLine(ctx, "2030-01", clean(t, LineInput{Name: "x", Bucket: BucketFlexible, AmountType: Fixed, AmountPaise: 1})); !errors.Is(err, db.ErrNotFound) {
		t.Fatalf("line on a missing plan: %v", err)
	}

	// The month list, then delete: a deleted line leaves the plan, a deleted plan takes its lines.
	rows, err := s.Plans(ctx)
	must(err)
	if len(rows) != 2 || rows[0].Month != "2027-02" || rows[1].Lines != 3 {
		t.Fatalf("plans = %+v", rows)
	}
	must(s.DeleteLine(ctx, rent.ID))
	if err := s.DeleteLine(ctx, rent.ID); !errors.Is(err, db.ErrNotFound) {
		t.Fatalf("second delete: %v", err)
	}
	must(s.DeletePlan(ctx, "2027-01"))
	var n int
	must(d.QueryRow(ctx, `SELECT count(*) FROM ledger.budget_lines WHERE user_id = $1`, d.UserID).Scan(&n))
	if n != 0 {
		t.Fatalf("%d lines survived their plan", n)
	}
	if _, err := s.Plan(ctx, "2027-01"); !errors.Is(err, db.ErrNotFound) {
		t.Fatalf("deleted plan: %v", err)
	}
}

func TestLineLimit(t *testing.T) {
	d, ctx := dbtest.New(t), context.Background()
	s := NewService(d, Sources{})
	if _, err := s.SaveHousehold(ctx, mustClean(t, household("A", "B", 0, 0, nil))); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreatePlan(ctx, "2027-01"); err != nil {
		t.Fatal(err)
	}
	in := clean(t, LineInput{Name: "x", Bucket: BucketOther, AmountType: Fixed, AmountPaise: 1})
	for i := 0; i < maxLines; i++ {
		if _, err := d.Exec(ctx, `INSERT INTO ledger.budget_lines (user_id, id, plan_id, name, bucket, amount_type)
			SELECT $1, $2, id, 'x', 'other', 'fixed' FROM ledger.budget_plans WHERE user_id = $1`, d.UserID, bson.NewObjectID()); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.AddLine(ctx, "2027-01", in); !errors.Is(err, ErrTooMany) {
		t.Fatalf("201st line: %v", err)
	}
}

// One person's household, plans and lines are invisible and untouchable to another, even by guessing ids.
func TestIsolation(t *testing.T) {
	ctx := context.Background()
	d1, d2 := dbtest.New(t), dbtest.New(t)
	s1, s2 := NewService(d1, Sources{}), NewService(d2, Sources{})
	if _, err := s1.SaveHousehold(ctx, mustClean(t, household("A", "B", 100, 0, nil))); err != nil {
		t.Fatal(err)
	}
	if _, err := s1.CreatePlan(ctx, "2027-01"); err != nil {
		t.Fatal(err)
	}
	line, err := s1.AddLine(ctx, "2027-01", clean(t, LineInput{Name: "Rent", Bucket: BucketCommitment, AmountType: Fixed, AmountPaise: 5}))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s2.Household(ctx); !errors.Is(err, db.ErrNotFound) {
		t.Errorf("other user sees the household: %v", err)
	}
	if _, err := s2.Plan(ctx, "2027-01"); !errors.Is(err, db.ErrNotFound) {
		t.Errorf("other user sees the plan: %v", err)
	}
	if rows, _ := s2.Plans(ctx); len(rows) != 0 {
		t.Errorf("other user lists %d plans", len(rows))
	}
	if _, err := s2.UpdateLine(ctx, line.ID, clean(t, LineInput{Name: "Hijack", Bucket: BucketOther, AmountType: Fixed, AmountPaise: 1})); !errors.Is(err, db.ErrNotFound) {
		t.Errorf("other user edits the line: %v", err)
	}
	if err := s2.DeleteLine(ctx, line.ID); !errors.Is(err, db.ErrNotFound) {
		t.Errorf("other user deletes the line: %v", err)
	}
	if err := s2.DeletePlan(ctx, "2027-01"); !errors.Is(err, db.ErrNotFound) {
		t.Errorf("other user deletes the plan: %v", err)
	}
	// The owner's data is intact, and the other user can have their own plan for the same month.
	if d, err := s1.Plan(ctx, "2027-01"); err != nil || len(d.Lines) != 1 || d.Lines[0].Name != "Rent" {
		t.Errorf("owner's plan changed: %v %+v", err, d.Lines)
	}
	if _, err := s2.SaveHousehold(ctx, mustClean(t, household("C", "D", 1, 1, nil))); err != nil {
		t.Fatal(err)
	}
	if _, err := s2.CreatePlan(ctx, "2027-01"); err != nil {
		t.Errorf("same month for another user: %v", err)
	}
}

// Linking a partner's user is allowed, and removing that user leaves the household in place with the link cleared.
func TestLinkedUser(t *testing.T) {
	ctx := context.Background()
	d, partner := dbtest.New(t), dbtest.New(t)
	s := NewService(d, Sources{})
	h, err := s.SaveHousehold(ctx, mustClean(t, household("A", "B", 0, 0, &partner.UserID)))
	if err != nil {
		t.Fatal(err)
	}
	if h.Members[1].LinkedUserID == nil || *h.Members[1].LinkedUserID != partner.UserID {
		t.Fatalf("link = %+v", h.Members[1])
	}
	if _, err := partner.Exec(ctx, `DELETE FROM ledger.users WHERE id = $1`, partner.UserID); err != nil {
		t.Fatal(err)
	}
	if h, err = s.Household(ctx); err != nil || h.Members[1].LinkedUserID != nil {
		t.Fatalf("after the partner's user is gone: %v %+v", err, h.Members)
	}
}

func mustClean(t *testing.T, in HouseholdInput) HouseholdInput {
	t.Helper()
	if msg := in.Clean(); msg != "" {
		t.Fatalf("clean household: %s", msg)
	}
	return in
}

// The routes, end to end through the mux: status codes, JSON shapes and that every pattern registers.
func TestRoutes(t *testing.T) {
	d := dbtest.New(t)
	mux := http.NewServeMux()
	RegisterRoutes(mux, NewController(NewService(d, Sources{})), func(h http.Handler) http.Handler { return h })
	call := func(method, path, body string, want int) map[string]any {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Fatalf("%s %s = %d, want %d: %s", method, path, rec.Code, want, rec.Body)
		}
		var out map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return out
	}
	call("GET", "/budget/household", "", 404)
	call("POST", "/budget/plans", `{"month":"2027-01"}`, 409) // no household yet
	call("PUT", "/budget/household", `{"members":[{"slot":"a","name":"S"}]}`, 400)
	call("PUT", "/budget/household", `{"name":"Home","members":[{"slot":"a","name":"Sangeeth","income_paise":6675200},{"slot":"b","name":"Silpa"}]}`, 200)
	call("POST", "/budget/plans", `{"month":"Jan"}`, 400)
	call("POST", "/budget/plans", `{"month":"2027-01"}`, 201)
	call("POST", "/budget/plans", `{"month":"2027-01"}`, 409)
	call("GET", "/budget/plans/2027-1", "", 400)
	call("GET", "/budget/plans/2027-05", "", 404)
	call("POST", "/budget/plans/2027-01/lines", `{"name":"Rent","bucket":"nope","amount_type":"fixed"}`, 400)
	line := call("POST", "/budget/plans/2027-01/lines", `{"name":"Rent","bucket":"commitment","amount_type":"fixed","amount_paise":1600000}`, 201)
	id, _ := line["id"].(string)
	if id == "" || line["share_a_paise"] != float64(800000) {
		t.Fatalf("created line = %+v", line)
	}
	call("PUT", "/budget/lines/"+id, `{"name":"Rent","bucket":"commitment","owner":"a","amount_type":"fixed","amount_paise":1700000}`, 200)
	call("PUT", "/budget/lines/nothex", `{}`, 400)
	call("PUT", "/budget/lines/"+bson.NewObjectID().Hex(), `{"name":"x","bucket":"other","amount_type":"fixed"}`, 404)
	plan := call("PATCH", "/budget/plans/2027-01", `{"buffer_paise":10000}`, 200)
	if sum, _ := plan["summary"].(map[string]any); sum["committed_paise"] != float64(1700000) {
		t.Fatalf("summary after edit = %+v", plan["summary"])
	}
	call("PATCH", "/budget/plans/2027-01", `{"buffer_paise":-1}`, 400)
	if rows := call("GET", "/budget/plans", "", 200); rows != nil {
		t.Logf("list is an array, not an object: %v", rows)
	}
	call("DELETE", "/budget/lines/"+id, "", 204)
	call("DELETE", "/budget/plans/2027-01", "", 204)
	call("DELETE", "/budget/plans/2027-01", "", 404)
}
