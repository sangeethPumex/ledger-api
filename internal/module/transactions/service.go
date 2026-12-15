package transactions

import (
	"context"
	"fmt"
	"github.com/jackc/pgx/v5"
	"ledger-backend/internal/db"
	"log"
	"strings"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"ledger-backend/internal/module/accounts"
	"ledger-backend/internal/module/cards"
	"ledger-backend/internal/module/categories"
	"ledger-backend/internal/module/raw_transactions"
	"ledger-backend/internal/module/vendors"
)

// Chatter is the LLM call (nim.Client satisfies it); a fake works in tests.
type Chatter interface {
	Chat(ctx context.Context, system, user string) (string, error)
}

type Service struct {
	db         *db.DB
	raw        *raw_transactions.Service
	vendors    *vendors.Service
	categories *categories.Service
	accounts   *accounts.Service
	cards      *cards.Service
	llm        Chatter
	model      string
	Holder     string // name on this user's bank accounts, put into the parse prompt
	ParseHint  string // optional extra parse rules for this user
	OnInsert   func() // runs after a parsed message becomes a transaction; may be nil
}

func NewService(ctx context.Context, d *db.DB, raw *raw_transactions.Service, v *vendors.Service, c *categories.Service, acc *accounts.Service, cd *cards.Service, llm Chatter, model string) (*Service, error) {
	s := &Service{db: d, raw: raw, vendors: v, categories: c, accounts: acc, cards: cd, llm: llm, model: model}
	// Bill payments left with neither a category nor a card (their category was deleted) go back under "Credit card payments",
	// so they show the card picker.
	cp, err := c.CardPaymentsID(ctx)
	if err == nil {
		_, err = d.Exec(ctx, `UPDATE ledger.transactions SET category_id = $2
			WHERE user_id = $1 AND type = 'card_bill_payment' AND direction <> 'credit' AND category_id IS NULL AND paid_card_id IS NULL`, d.UserID, cp)
	}
	return s, err
}

// Parse turns one raw message into a transaction. Safe to call repeatedly.
// Failures are recorded on the raw message; logs carry ids and reasons only.
func (s *Service) Parse(ctx context.Context, rawID bson.ObjectID) error {
	raw, err := s.raw.Get(ctx, rawID)
	if err != nil {
		return err
	}
	if raw.Status != raw_transactions.StatusPending && raw.Status != raw_transactions.StatusFailed {
		return nil
	}
	fail := func(reason string, cause error) error {
		log.Printf("parse %s failed: %s: %v", rawID.Hex(), reason, cause) // causes carry no message text
		_ = s.raw.SetStatus(ctx, rawID, raw_transactions.StatusFailed, reason)
		return cause
	}

	cats, err := s.categories.List(ctx)
	if err != nil {
		return fail("db_error", err)
	}
	names := make([]string, len(cats))
	for i, c := range cats {
		names[i] = c.Name
	}
	// Known bank formats are read in code; only the rest cost an LLM call and wait for its pacing.
	var (
		e     *extraction
		paise int64
		at    time.Time
	)
	model, version := "rules", rulesVersion
	if m := matchRules(raw.Message, s.Holder, s.ParseHint); m != nil {
		e, paise, at, err = checkExtraction(m, raw.Message, raw.ReceivedAt)
	} else {
		model, version = s.model, PromptVersion
		reply, cerr := s.llm.Chat(ctx, systemPrompt(names, s.Holder, s.ParseHint), raw.Message)
		if cerr != nil {
			return fail("llm_error", cerr)
		}
		e, paise, at, err = parseExtraction(reply, raw.Message, raw.ReceivedAt)
	}
	if err != nil {
		return fail("invalid_extraction", err)
	}
	if !e.IsTransaction {
		return s.raw.SetStatus(ctx, rawID, raw_transactions.StatusIgnored, "")
	}

	// The same SMS can arrive twice (a re-sent webhook); one payment must count once. Direction is part of the key because
	// a move between own accounts sends a debit and a credit SMS with one ref.
	if e.Ref != "" {
		var seen bool
		if err := s.db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM ledger.transactions WHERE user_id = $1 AND ref = $2 AND direction = $3)`,
			s.db.UserID, e.Ref, e.Direction).Scan(&seen); err != nil {
			return fail("db_error", err)
		} else if seen {
			return s.raw.SetStatus(ctx, rawID, raw_transactions.StatusIgnored, "duplicate")
		}
	}

	t := Transaction{
		ID: bson.NewObjectID(), RawID: rawID, Type: e.Type, AmountPaise: paise, OccurredAt: at, ReceivedAt: raw.ReceivedAt,
		Bank: e.Bank, Direction: e.Direction, AccountLast4: e.AccountLast4, Ref: e.Ref,
		RawVendor: e.RawVendor, UPIID: strings.ToLower(e.UPIID),
		Model: model, PromptVersion: version, CreatedAt: time.Now().UTC(),
	}
	t.Lat, t.Lng, t.AccuracyM = place(raw.Lat, raw.Lng, raw.AccuracyM)
	v, err := s.vendors.Match(ctx, e.RawVendor, e.RawVendor, t.UPIID, raw.Message)
	if err != nil {
		return fail("db_error", err)
	}
	if v != nil {
		t.VendorID, t.CategoryID = &v.ID, v.CategoryID
	} else {
		t.NeedsReview, t.ReviewReason = true, "unknown_vendor"
		for _, c := range cats {
			if strings.EqualFold(c.Name, e.SuggestedCategory) {
				id := c.ID
				t.SuggestedCategoryID = &id
			}
		}
	}
	// A vendor filed under Self Transfer settles the type, whatever the model guessed.
	for _, c := range cats {
		if t.CategoryID != nil && c.ID == *t.CategoryID && c.Name == categories.SelfTransfer {
			t.Type = "transfer"
		}
	}
	if t.Type == "card_bill_payment" && t.Direction != "credit" && t.CategoryID == nil {
		// Under "Credit card payments", the transaction row asks which card it paid; picking one links it to that card.
		if id, err := s.categories.CardPaymentsID(ctx); err == nil {
			t.CategoryID = &id
		}
	}
	// Link to a known bank account or card by last4; unknown ones stay unlinked and are linked when created.
	acc, err := s.accounts.Match(ctx, e.Bank, e.AccountLast4)
	if err != nil {
		return fail("db_error", err)
	}
	if acc != nil {
		t.AccountID = &acc.ID
	} else if card, err := s.cards.Match(ctx, e.Bank, e.AccountLast4); err != nil {
		return fail("db_error", err)
	} else if card != nil {
		t.CardID = &card.ID
	}
	b := &pgx.Batch{}
	Queue(b, s.db.UserID, &t)
	if err := s.db.SendBatch(ctx, b).Close(); err != nil {
		return fail("db_error", err)
	}
	if s.OnInsert != nil {
		s.OnInsert()
	}
	return s.raw.SetStatus(ctx, rawID, raw_transactions.StatusParsed, "")
}

// place keeps a location only when both coordinates are there and on the globe; a bad one from a phone is dropped, not stored.
func place(lat, lng *float64, acc *int) (*float64, *float64, *int) {
	if lat == nil || lng == nil || *lat < -90 || *lat > 90 || *lng < -180 || *lng > 180 {
		return nil, nil, nil
	}
	if acc != nil && *acc < 0 {
		acc = nil
	}
	return lat, lng, acc
}

// Resync re-applies vendors to existing transactions after a vendor change:
// review items that now match get resolved, and each vendor's transactions
// take the vendor's current category.
func (s *Service) Resync(ctx context.Context) {
	if err := s.resync(ctx); err != nil {
		log.Printf("resync failed: %v", err)
	}
}

func (s *Service) resync(ctx context.Context) error {
	// Vendors are read once and matched in memory; messages for all review items come in one query; writes go out as one batch.
	vs, err := s.vendors.List(ctx)
	if err != nil || len(vs) == 0 {
		return err
	}
	type waiting struct {
		ID        bson.ObjectID `db:"id"`
		RawID     bson.ObjectID `db:"raw_id"`
		RawVendor string        `db:"raw_vendor"`
		UPIID     string        `db:"upi_id"`
	}
	pending, err := db.All[waiting](ctx, s.db, `SELECT id, raw_id, raw_vendor, upi_id FROM ledger.transactions WHERE user_id = $1 AND needs_review`, s.db.UserID)
	if err != nil {
		return err
	}
	b := &pgx.Batch{}
	if len(pending) > 0 {
		ids := make([]bson.ObjectID, len(pending))
		for i, t := range pending {
			ids[i] = t.RawID
		}
		msgs, err := s.raw.Messages(ctx, ids)
		if err != nil {
			return err
		}
		for _, t := range pending {
			if v := vendors.MatchIn(vs, t.RawVendor, t.RawVendor, t.UPIID, msgs[t.RawID]); v != nil {
				b.Queue(`UPDATE ledger.transactions SET vendor_id = $3, category_id = coalesce($4, category_id), needs_review = false, review_reason = ''
					WHERE user_id = $1 AND id = $2`, s.db.UserID, t.ID, v.ID, v.CategoryID)
			}
		}
	}
	// Each vendor's transactions take its category, except where one was picked by hand. Rows already right are left alone.
	b.Queue(`UPDATE ledger.transactions t SET category_id = v.category_id FROM ledger.vendors v
		WHERE t.user_id = $1 AND v.user_id = $1 AND t.vendor_id = v.id AND v.category_id IS NOT NULL
		  AND NOT t.category_set AND t.category_id IS DISTINCT FROM v.category_id`, s.db.UserID)
	return s.db.SendBatch(ctx, b).Close()
}

func (s *Service) List(ctx context.Context, f Filter) ([]Transaction, error) {
	where, args := f.Where(s.db.UserID)
	q := `SELECT ` + Columns + ` FROM ledger.transactions t WHERE ` + where + ` ORDER BY ` + f.order()
	if f.Limit > 0 {
		q += fmt.Sprintf(` LIMIT %d`, f.Limit)
	}
	if f.Skip > 0 {
		q += fmt.Sprintf(` OFFSET %d`, f.Skip)
	}
	return db.All[Transaction](ctx, s.db, q, args...)
}

// Page is one page of the list plus the number of transactions matching the filter, so the UI can show "page 2 of 9".
func (s *Service) Page(ctx context.Context, f Filter, page int64) ([]Transaction, int64, error) {
	where, args := f.Where(s.db.UserID)
	return db.Page[Transaction](ctx, s.db, Columns, `ledger.transactions t WHERE `+where, f.order(), (page-1)*f.Limit, f.Limit, args...)
}

// ParsePending parses every message ledger-api has stored as pending.
// Failed messages are not retried here, to avoid looping LLM spend; use the reparse route.
func (s *Service) ParsePending(ctx context.Context) {
	var prev bson.ObjectID
	for ctx.Err() == nil { // drain the whole backlog, not just the first batch
		ids, err := s.raw.Pending(ctx, 20)
		if err != nil {
			log.Printf("poll failed: %v", err)
			return
		}
		if len(ids) == 0 || ids[0] == prev { // same head again: it can't be parsed or failed, stop rather than spin
			return
		}
		prev = ids[0]
		for _, id := range ids {
			_ = s.Parse(ctx, id)
		}
	}
}

type CategoryTotal struct {
	CategoryID *bson.ObjectID `json:"category_id,omitempty"`
	Paise      int64          `json:"paise"`
}

type DayTotal struct {
	Date  string `json:"date"` // YYYY-MM-DD, IST
	Paise int64  `json:"paise"`
}

type Summary struct {
	SpentPaise  int64           `json:"spent_paise"`  // this month
	IncomePaise int64           `json:"income_paise"` // this month
	ReviewCount int64           `json:"review_count"`
	ByCategory  []CategoryTotal `json:"by_category"` // this month's spend, largest first
	Daily       []DayTotal      `json:"daily"`       // spend per day, last 30 days, oldest first
}

// Summary computes dashboard totals in IST over all transactions, not just a page of them. One round trip.
func (s *Service) Summary(ctx context.Context) (*Summary, error) {
	now := time.Now().In(ist)
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, ist)
	monthStart := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, ist)

	out := &Summary{ByCategory: []CategoryTotal{}, Daily: make([]DayTotal, 30)}
	idx := map[string]int{}
	for i := range out.Daily {
		d := today.AddDate(0, 0, i-29).Format("2006-01-02")
		out.Daily[i].Date, idx[d] = d, i
	}
	b := &pgx.Batch{}
	b.Queue(`SELECT (SELECT count(*) FROM ledger.transactions WHERE user_id = $1 AND needs_review),
			(SELECT coalesce(sum(amount_paise), 0)::bigint FROM ledger.transactions WHERE user_id = $1 AND type = 'income' AND occurred_at >= $2)`,
		s.db.UserID, monthStart).QueryRow(func(r pgx.Row) error { return r.Scan(&out.ReviewCount, &out.IncomePaise) })
	b.Queue(`SELECT category_id, sum(paise)::bigint FROM ledger.spend_parts WHERE user_id = $1 AND occurred_at >= $2
			GROUP BY category_id ORDER BY 2 DESC`, s.db.UserID, monthStart).Query(func(rows pgx.Rows) error {
		var id *bson.ObjectID
		var paise int64
		_, err := pgx.ForEachRow(rows, []any{&id, &paise}, func() error {
			out.ByCategory = append(out.ByCategory, CategoryTotal{CategoryID: id, Paise: paise})
			out.SpentPaise += paise
			id = nil // a fresh pointer for the next row
			return nil
		})
		return err
	})
	b.Queue(`SELECT to_char(occurred_at AT TIME ZONE 'Asia/Kolkata', 'YYYY-MM-DD'), sum(paise)::bigint FROM ledger.spend
			WHERE user_id = $1 AND occurred_at >= $2 GROUP BY 1`, s.db.UserID, today.AddDate(0, 0, -29)).Query(func(rows pgx.Rows) error {
		var day string
		var paise int64
		_, err := pgx.ForEachRow(rows, []any{&day, &paise}, func() error {
			if i, ok := idx[day]; ok {
				out.Daily[i].Paise = paise
			}
			return nil
		})
		return err
	})
	if err := s.db.SendBatch(ctx, b).Close(); err != nil {
		return nil, err
	}
	return out, nil
}
