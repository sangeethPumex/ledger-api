package transactions

import (
	"context"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"ledger-backend/internal/db"
	"ledger-backend/internal/module/accounts"
	"ledger-backend/internal/module/cards"
	"ledger-backend/internal/module/emis"
)

type fakeLLM string

func (f fakeLLM) Chat(context.Context, string, string) (string, error) { return string(f), nil }

// One SMS and one hand-typed payment through every core service, checking the figures each reports. Needs DATABASE_TEST_URL.
func TestLedgerEndToEnd(t *testing.T) {
	s, cat, ven, acc := newTestService(t)
	ctx, now := context.Background(), time.Now()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}

	food, err := cat.Create(ctx, "Food", "Utensils")
	must(err)
	if _, err := cat.Create(ctx, "Food", ""); !db.IsDuplicate(err) {
		t.Fatalf("second category of one name: %v", err)
	}
	gifts, err := cat.Create(ctx, "Gifts", "")
	must(err)
	renamed := "Presents"
	must(cat.Update(ctx, gifts.ID, &renamed, nil))
	if page, total, err := cat.Page(ctx, "pres", "lower(name), id", 0, 10); err != nil || total != 1 || len(page) != 1 {
		t.Fatalf("category search: %v %d %+v", err, total, page)
	}
	bank, err := acc.Create(ctx, accounts.Account{Name: "Main", Bank: "HDFC Bank", Last4: "5963", OpeningBalancePaise: 1_000_000, OpeningAt: now.Add(-72 * time.Hour)})
	must(err)
	crd := s.cards
	card, err := crd.Create(ctx, cards.Card{Name: "Visa", Kind: "credit", Bank: "HDFC Bank", Last4: "9999", LimitPaise: 5_000_000, BillingDay: 5, DueDay: 25})
	must(err)

	// A pending SMS becomes a transaction on the account, waiting for its unknown payee.
	rawID := bson.NewObjectID()
	_, err = s.db.Exec(ctx, `INSERT INTO ledger.raw_transactions (id, user_id, message) VALUES ($1, $2, $3)`, rawID, s.db.UserID, "paid 100 to Corner Cafe ref AB12")
	must(err)
	s.llm = fakeLLM(`{"is_transaction":true,"type":"expense","direction":"debit","amount":100,"bank":"HDFC Bank","account_last4":"5963","ref":"AB12","raw_vendor":"Corner Cafe","suggested_category":"Food"}`)
	s.ParsePending(ctx)
	must(s.Parse(ctx, rawID)) // again: nothing to do
	list, err := s.List(ctx, Filter{Limit: 10, Q: "corner", Status: "attention"})
	must(err)
	if len(list) != 1 || list[0].AccountID == nil || *list[0].AccountID != bank.ID || !list[0].NeedsReview ||
		list[0].SuggestedCategoryID == nil || *list[0].SuggestedCategoryID != food.ID || list[0].AmountPaise != 10_000 {
		t.Fatalf("parsed: %+v", list)
	}
	if raw, err := s.raw.Get(ctx, rawID); err != nil || raw.Status != "parsed" {
		t.Fatalf("raw: %v %+v", err, raw)
	}

	// Adding the vendor resolves the review and files it.
	_, err = ven.Create(ctx, "Corner Cafe", &food.ID, nil)
	must(err)
	s.Resync(ctx)
	got, err := s.Get(ctx, list[0].ID)
	must(err)
	if got.NeedsReview || got.VendorID == nil || got.CategoryID == nil || *got.CategoryID != food.ID || got.ReviewReason != "" {
		t.Fatalf("resync: %+v", got)
	}

	// Split it, then add a card purchase and a bill payment from the account.
	must(s.Patch(ctx, got.ID, Patch{Splits: &[]SplitPatch{{CategoryID: food.ID.Hex(), Paise: 7_000}, {CategoryID: gifts.ID.Hex(), Paise: 3_000}}}))
	if got, err = s.Get(ctx, got.ID); err != nil || len(got.Splits) != 2 || got.Splits[1].CategoryID != gifts.ID {
		t.Fatalf("splits: %v %+v", err, got.Splits)
	}
	swipe, err := s.Create(ctx, CreateInput{Type: "expense", AmountPaise: 50_000, OccurredAt: now, CardID: card.ID.Hex(), Vendor: "Shop"})
	must(err)
	bill, err := s.Create(ctx, CreateInput{Type: "card_bill_payment", Direction: "debit", AmountPaise: 20_000, OccurredAt: now, AccountID: bank.ID.Hex(), PaidCardID: card.ID.Hex()})
	must(err)

	items, total, err := s.Page(ctx, Filter{Limit: 2, Sort: "amount_paise DESC, id DESC"}, 1)
	must(err)
	if total != 3 || len(items) != 2 || items[0].ID != swipe.ID {
		t.Fatalf("page: %d %+v", total, items)
	}
	sum, err := s.Summary(ctx)
	must(err)
	// The split SMS payment and the card purchase are spending; the bill payment is not.
	if sum.SpentPaise != 60_000 || sum.Daily[29].Paise != 60_000 || len(sum.ByCategory) != 3 || sum.ByCategory[0].Paise != 50_000 || sum.ByCategory[0].CategoryID != nil {
		t.Fatalf("summary: %+v", sum)
	}

	views, err := acc.List(ctx)
	must(err)
	if len(views) != 1 || views[0].BalancePaise != 1_000_000-10_000-20_000 {
		t.Fatalf("balance: %+v", views)
	}
	detail, err := acc.Detail(ctx, bank.ID, now)
	must(err)
	if detail.TotalTxns != 2 || detail.BalancePaise != views[0].BalancePaise {
		t.Fatalf("detail: %+v", detail)
	}

	// A loan on the card shows on its view, and payments move its balance.
	loans := emis.NewService(s.db)
	balance, rate := 12_000.0, 12.0
	loan, err := loans.Create(ctx, emis.Input{Name: "Phone", Kind: "loan", Amount: 1000.50, DueDay: 5, Total: 12, Rate: &rate, Balance: &balance, CardID: &card.ID, RateType: "variable"})
	must(err)
	if msg, err := loans.AddPayment(ctx, loan.ID, emis.PaymentReq{Kind: "emi", Amount: 1000.50}); err != nil || msg != "" {
		t.Fatal(msg, err)
	}
	if msg, err := loans.AddRate(ctx, loan.ID, emis.RateReq{From: "2026-01-01", Rate: 11}, now); err != nil || msg != "" {
		t.Fatal(msg, err)
	}
	ls, err := loans.List(ctx, now)
	must(err)
	if len(ls) != 1 || ls[0].Paid != 1 || len(ls[0].Payments) != 1 || ls[0].Payments[0].Amount != 1000.50 {
		t.Fatalf("loans: %+v", ls)
	}
	_, err = loans.Summary(ctx, now)
	must(err)
	_, err = loans.Plan(ctx, 100)
	must(err)
	_, err = loans.Schedule(ctx, loan.ID, now)
	must(err)
	_, _, err = loans.OwedOn(ctx, now.Format("2006-01-02"))
	must(err)
	if did, err := loans.UndoLast(ctx, loan.ID); err != nil || !did {
		t.Fatal(did, err)
	}
	if _, err := loans.RemoveRate(ctx, loan.ID, "2026-01-01", now); err != nil {
		t.Fatal(err)
	}

	paid, err := crd.RecordPayment(ctx, card.ID, cards.PaymentInput{AmountPaise: 5_000, PaidAt: now, AccountID: bank.ID.Hex()})
	must(err)
	outstanding := int64(100_000)
	must(crd.Update(ctx, card.ID, cards.Patch{OutstandingPaise: &outstanding}))
	cv, err := crd.Views(ctx, now)
	must(err)
	if len(cv) != 1 || cv[0].CycleSpentPaise != 50_000 || cv[0].Payments != 2 || len(cv[0].LinkedEmis) != 1 || cv[0].UsedPaise < 100_000 {
		t.Fatalf("card view: %+v", cv)
	}
	if ps, err := crd.Payments(ctx, card.ID, 10); err != nil || len(ps) != 2 {
		t.Fatalf("card payments: %v %+v", err, ps)
	}
	if act, err := crd.Activity(ctx, card.ID, 10); err != nil || len(act) != 2 {
		t.Fatalf("activity: %v %+v", err, act)
	}
	must(crd.DeletePayment(ctx, card.ID, paid.ID))
	must(loans.Delete(ctx, loan.ID))

	// Moving the bill payment out of "Credit card payments" unlinks the card and restores nothing it did not change.
	must(s.Patch(ctx, bill.ID, Patch{CategoryID: ptr(food.ID.Hex())}))
	if got, err = s.Get(ctx, bill.ID); err != nil || got.PaidCardID != nil || !got.CategorySet {
		t.Fatalf("unlink: %v %+v", err, got)
	}
	must(s.Delete(ctx, swipe.ID))
	if err := s.Delete(ctx, swipe.ID); err != db.ErrNotFound {
		t.Fatalf("second delete: %v", err)
	}
	if _, err := s.raw.Get(ctx, swipe.RawID); err != db.ErrNotFound {
		t.Fatalf("raw message outlived its transaction: %v", err)
	}
	if _, err := s.raw.RetryFailed(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := s.raw.RetryTransient(ctx); err != nil {
		t.Fatal(err)
	}
	if ids, err := s.raw.Unparsed(ctx, 5); err != nil || len(ids) != 0 {
		t.Fatalf("unparsed: %v %v", err, ids)
	}
}
