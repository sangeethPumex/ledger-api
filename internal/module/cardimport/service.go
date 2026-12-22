package cardimport

import (
	"bytes"
	"cmp"
	"context"
	"fmt"
	"slices"
	"time"
	"unicode/utf8"

	"go.mongodb.org/mongo-driver/v2/bson"

	"ledger-backend/internal/db"
	"ledger-backend/internal/module/cards"
	"ledger-backend/internal/module/statements"
	"ledger-backend/internal/module/transactions"
	"ledger-backend/internal/module/vendors"
)

type Service struct {
	db      *db.DB
	cards   *cards.Service
	vendors *vendors.Service
}

func NewService(d *db.DB, c *cards.Service, v *vendors.Service) *Service { return &Service{d, c, v} }

// ErrInput is a problem with the upload, with a message safe to show.
type ErrInput string

func (e ErrInput) Error() string { return string(e) }

// Summary is the bill as printed. Money is paise.
type Summary struct {
	Last4         string `json:"last4"`
	StatementDate string `json:"statement_date"`
	DueDate       string `json:"due_date"`
	TotalDue      int64  `json:"total_due_paise"`
	MinDue        int64  `json:"min_due_paise"`
	Limit         int64  `json:"limit_paise"`
	Opening       int64  `json:"opening_paise"`
	Spends        int64  `json:"spends_paise"`
	Charges       int64  `json:"charges_paise"`
	Credits       int64  `json:"credits_paise"`
}

// Line is one statement row the app has not recorded yet.
type Line struct {
	Date    string `json:"date"`
	Vendor  string `json:"vendor"`
	Kind    string `json:"kind"` // spend | refund | payment
	Paise   int64  `json:"paise"`
	Unknown bool   `json:"unknown_vendor,omitempty"` // no saved vendor matches: it will wait in review
}

// Report is what an upload read, and what it added (Applied) or would add.
type Report struct {
	Applied      bool    `json:"applied"`
	Statement    Summary `json:"statement"`
	Add          []Line  `json:"add"`
	AlreadyThere int     `json:"already_there"`
	NoBill       bool    `json:"no_bill,omitempty"`    // the upload was a list of transactions with no bill (Amazon Pay)
	RowsError    string  `json:"rows_error,omitempty"` // the bill is kept, but its rows could not be trusted and were not added
}

// Import reads the statement for a card. Without apply it only reports. With apply it stores the bill and adds the rows not recorded yet.
func (s *Service) Import(ctx context.Context, cardID bson.ObjectID, data []byte, password string, apply bool) (*Report, error) {
	all, err := s.cards.List(ctx)
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(all, func(c cards.Card) bool { return c.ID == cardID })
	if i < 0 {
		return nil, db.ErrNotFound
	}
	card := all[i]

	text := string(data)
	if bytes.HasPrefix(data, []byte("%PDF-")) {
		if text, err = statements.PDFText(ctx, data, "-raw", password); err != nil {
			return nil, ErrInput(err.Error())
		}
	} else if !utf8.Valid(data) {
		return nil, ErrInput("upload the statement PDF")
	}
	p, err := Parse(text)
	if err != nil {
		return nil, ErrInput(err.Error())
	}
	if p.NoBill && card.Kind != cards.KindPayLater {
		return nil, ErrInput("the Amazon Pay page goes on a pay-later card")
	}
	if card.Last4 != "" && p.Last4 != "" && card.Last4 != p.Last4 {
		return nil, ErrInput(fmt.Sprintf("this statement is for the card ending %s, not %s", p.Last4, card.Last4))
	}
	last4 := cmp.Or(p.Last4, card.Last4)

	rep := &Report{Add: []Line{}, NoBill: p.NoBill, RowsError: p.RowsError}
	if !p.NoBill {
		rep.Statement = Summary{Last4: p.Last4, StatementDate: p.Date.Format("2006-01-02"), DueDate: p.Due.Format("2006-01-02"), TotalDue: p.TotalDue, MinDue: p.MinDue,
			Limit: p.Limit, Opening: p.Opening, Spends: p.Spends, Charges: p.Interest + p.Fees, Credits: p.Repayments + p.EMI + p.Points}
	}
	var todo []pending
	if len(p.Rows) > 0 {
		if todo, err = s.newRows(ctx, card, last4, p, rep); err != nil {
			return nil, err
		}
	}
	if !apply {
		return rep, nil
	}
	if !p.NoBill {
		b := p.Bill()
		b.CardID = card.ID
		if err := s.cards.SaveBill(ctx, b, p.Limit, last4); err != nil {
			return nil, err
		}
	}
	for _, t := range todo {
		if err := transactions.Import(ctx, s.db, t.msg, &t.t); err != nil {
			return nil, err
		}
	}
	rep.Applied = true
	return rep, nil
}

// pending is a transaction ready to save with its stand-in message.
type pending struct {
	msg string
	t   transactions.Transaction
}

// newRows keeps the statement rows the SMS pipeline has not recorded: the same amount within a day of the same date, each recorded
// transaction matching one row at most. Vendors are matched as SMS parsing does, so unknown merchants land in review.
func (s *Service) newRows(ctx context.Context, card cards.Card, last4 string, p *Parsed, rep *Report) ([]pending, error) {
	existing, err := db.All[transactions.Transaction](ctx, s.db, `SELECT `+transactions.Columns+` FROM ledger.transactions t
		WHERE user_id = $1 AND occurred_at >= $2 AND occurred_at < $3 AND (card_id = $4 OR paid_card_id = $4 OR account_last4 = $5) ORDER BY occurred_at, id`,
		s.db.UserID, p.From.AddDate(0, 0, -3), p.Date.AddDate(0, 0, 4), card.ID, last4)
	if err != nil {
		return nil, err
	}
	vs, err := s.vendors.List(ctx)
	if err != nil {
		return nil, err
	}
	used := make([]bool, len(existing))
	near := func(r Row) bool {
		for i := range existing {
			if used[i] || existing[i].AmountPaise != r.Paise {
				continue
			}
			if d := existing[i].OccurredAt.Sub(r.Date); d > -36*time.Hour && d < 36*time.Hour {
				used[i] = true
				return true
			}
		}
		return false
	}
	var out []pending
	for _, r := range p.Rows {
		msg := fmt.Sprintf("CARD STATEMENT %s %s %s %s %d %s", last4, p.Date.Format("2006-01-02"), r.Date.Format("2006-01-02"), r.Vendor, r.Paise, r.Kind)
		done, err := transactions.Imported(ctx, s.db, msg)
		if err != nil {
			return nil, err
		}
		if done || near(r) {
			rep.AlreadyThere++
			continue
		}
		t := transactions.Transaction{
			ID: bson.NewObjectID(), RawID: bson.NewObjectID(), Type: "expense", AmountPaise: r.Paise, Direction: "debit",
			OccurredAt: r.Date.UTC(), ReceivedAt: r.Date.UTC(), Bank: p.Bank, AccountLast4: last4, CardID: &card.ID,
			RawVendor: r.Vendor, Model: "statement-import", PromptVersion: "stmt-v1", CreatedAt: time.Now().UTC(),
		}
		switch r.Kind {
		case "refund":
			t.Type, t.Direction = "refund", "credit"
		case "payment":
			t.Type, t.Direction, t.PaidCardID, t.TypeBefore = "card_bill_payment", "credit", &card.ID, "transfer"
		}
		unknown := false
		if r.Kind != "payment" {
			if v := vendors.MatchIn(vs, r.Vendor, r.Vendor, "", r.Vendor); v != nil {
				t.VendorID, t.CategoryID = &v.ID, v.CategoryID
			} else {
				t.NeedsReview, t.ReviewReason, unknown = true, "unknown_vendor", true
			}
		}
		rep.Add = append(rep.Add, Line{Date: r.Date.Format("2006-01-02"), Vendor: r.Vendor, Kind: r.Kind, Paise: r.Paise, Unknown: unknown})
		out = append(out, pending{msg, t})
	}
	return out, nil
}
