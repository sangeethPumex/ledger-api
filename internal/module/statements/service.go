package statements

import (
	"context"
	"crypto/sha256"
	"fmt"
	"slices"
	"strings"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"ledger-backend/internal/ist"
	"ledger-backend/internal/module/accounts"
	"ledger-backend/internal/module/categories"
	"ledger-backend/internal/module/raw_transactions"
	"ledger-backend/internal/module/transactions"
	"ledger-backend/internal/module/vendors"
)

const maxRows = 5000 // in one import, which is written in a single database transaction

// ErrInput is a problem the person uploading can fix.
type ErrInput string

func (e ErrInput) Error() string { return string(e) }

type Service struct {
	db         *mongo.Database
	accounts   *accounts.Service
	vendors    *vendors.Service
	categories *categories.Service
	holder     string
}

func NewService(db *mongo.Database, a *accounts.Service, v *vendors.Service, c *categories.Service, holder string) *Service {
	return &Service{db: db, accounts: a, vendors: v, categories: c, holder: holder}
}

// FileResult is what was read from one file.
type FileResult struct {
	Name        string `json:"name"`
	Format      string `json:"format,omitempty"`
	Rows        int    `json:"rows"`
	DebitPaise  int64  `json:"debit_paise"`
	CreditPaise int64  `json:"credit_paise"`
	Error       string `json:"error,omitempty"`
	Warning     string `json:"warning,omitempty"`
}

// NewRow is a statement row the app does not have yet.
type NewRow struct {
	ID        string `json:"id"`
	Date      string `json:"date"`
	Name      string `json:"name"`
	Narration string `json:"narration"`
	Type      string `json:"type"`
	Direction string `json:"direction"`
	Paise     int64  `json:"paise"`
	Known     bool   `json:"known_vendor"`
	VendorID  string `json:"vendor_id,omitempty"`
	Exists    bool   `json:"exists"` // already recorded in the app
}

// Report is what was (or, without apply, would be) imported.
type Report struct {
	Applied bool         `json:"applied"`
	Files   []FileResult `json:"files"`
	Add     []NewRow     `json:"add"`
	// All is every statement row in date order, the recorded ones included, so the whole statement can be checked.
	All          []NewRow `json:"all"`
	AlreadyThere int      `json:"already_there"`
	// BeforeOpening counts new rows dated before the account's opening balance, which do not move the balance.
	BeforeOpening int `json:"before_opening"`
}

// entry is a statement row with the raw-message id it will be stored under.
type entry struct {
	Row
	rawID bson.ObjectID
	found bool // already recorded
}

func direction(credit bool) string {
	if credit {
		return "credit"
	}
	return "debit"
}

// collect joins the files' rows, giving each an id made from its content. The unique index on raw_id then stops a row being
// imported twice. Rows repeated across files (overlapping statements) count once; identical rows within a file all count.
func collect(account bson.ObjectID, files []parsed) []entry {
	var out []entry
	seen := map[bson.ObjectID]bool{}
	for _, f := range files {
		nth := map[string]int{}
		for _, r := range f.rows {
			key := fmt.Sprintf("%s|%s|%s|%d|%d|%s", account.Hex(), r.Date.Format("2006-01-02"), direction(r.Credit), r.Paise, r.balance, r.Text)
			nth[key]++
			sum := sha256.Sum256(fmt.Appendf(nil, "%s|%d", key, nth[key]))
			id := bson.ObjectID(sum[:12])
			if !seen[id] {
				seen[id] = true
				out = append(out, entry{Row: r, rawID: id})
			}
		}
	}
	slices.SortStableFunc(out, func(a, b entry) int { return a.Date.Compare(b.Date) })
	return out
}

// match marks the rows already recorded, using each recorded transaction at most once. In order of certainty: imported before;
// the same reference and amount; the same day, amount and direction.
func match(rows []entry, recorded []transactions.Transaction) {
	used := make([]bool, len(recorded))
	day := func(t time.Time) string { return t.In(ist.Loc).Format("2006-01-02") }
	same := []func(entry, transactions.Transaction) bool{
		func(r entry, t transactions.Transaction) bool { return t.RawID == r.rawID },
		func(r entry, t transactions.Transaction) bool {
			return t.AmountPaise == r.Paise && len(t.Ref) >= 6 && strings.Contains(r.Text+" "+r.Ref, t.Ref) &&
				(t.Direction == "" || t.Direction == direction(r.Credit))
		},
		func(r entry, t transactions.Transaction) bool {
			d := r.Date.Format("2006-01-02")
			return t.AmountPaise == r.Paise && t.Direction == direction(r.Credit) && (day(t.OccurredAt) == d || day(t.ReceivedAt) == d)
		},
	}
	for _, is := range same {
		for ri := range rows {
			for i, t := range recorded {
				if !rows[ri].found && !used[i] && is(rows[ri], t) {
					used[i], rows[ri].found = true, true
				}
			}
		}
	}
}

// Import reads the statements of one account and, with apply, adds the rows that are not recorded yet. Nothing is changed
// or removed. If any file cannot be read, nothing is added.
func (s *Service) Import(ctx context.Context, accountID bson.ObjectID, files []File, password string, apply bool, edits map[string]Edit) (*Report, error) {
	accs, err := s.accounts.Raw(ctx)
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(accs, func(a accounts.Account) bool { return a.ID == accountID })
	if i < 0 {
		return nil, ErrInput("account not found")
	}
	acc := accs[i]
	formats := formatsFor(acc.Bank)
	if formats == nil {
		return nil, ErrInput("statements can be imported for HDFC, Kotak, Federal and Union Bank accounts only")
	}

	rep := &Report{Files: []FileResult{}, Add: []NewRow{}, All: []NewRow{}}
	read := readAll(ctx, files, formats, password, s.holder)
	failed := false
	for i, p := range read {
		f := FileResult{Name: files[i].Name, Format: p.format, Rows: len(p.rows)}
		if p.err != nil {
			f.Error, failed = p.err.Error(), true
		}
		for _, r := range p.rows {
			if r.Credit {
				f.CreditPaise += r.Paise
			} else {
				f.DebitPaise += r.Paise
			}
		}
		// A file for another account of the same bank reads just as well; the account number is the only tell.
		if p.err == nil && acc.Last4 != "" && !strings.Contains(p.text, acc.Last4) {
			f.Warning = "the account number ending " + acc.Last4 + " is not in this file: check it belongs to this account"
		}
		rep.Files = append(rep.Files, f)
	}
	if failed && apply {
		return nil, ErrInput("a file could not be read, so nothing was imported: remove it or fix it")
	}

	rows := collect(acc.ID, read)
	if len(rows) == 0 {
		return rep, nil
	}
	if len(rows) > maxRows {
		return nil, ErrInput(fmt.Sprintf("too many rows (%d): import at most %d at a time", len(rows), maxRows))
	}
	ids := make([]bson.ObjectID, len(rows))
	for i, r := range rows {
		ids[i] = r.rawID
	}
	// Recorded for this account around the statement's dates, plus anything imported before whose date was edited since.
	window := bson.M{"$gte": rows[0].Date.AddDate(0, 0, -3).UTC(), "$lt": rows[len(rows)-1].Date.AddDate(0, 0, 4).UTC()}
	owner := bson.A{bson.M{"account_id": acc.ID}}
	if acc.Last4 != "" { // parsed before the account existed, and never linked
		owner = append(owner, bson.M{"account_last4": acc.Last4, "account_id": nil, "card_id": nil})
	}
	txs := s.db.Collection(transactions.Collection)
	cur, err := txs.Find(ctx, bson.M{"$or": bson.A{bson.M{"$or": owner, "occurred_at": window}, bson.M{"raw_id": bson.M{"$in": ids}}}})
	if err != nil {
		return nil, err
	}
	var recorded []transactions.Transaction
	if err := cur.All(ctx, &recorded); err != nil {
		return nil, err
	}
	match(rows, recorded)

	vs, err := s.vendors.List(ctx)
	if err != nil {
		return nil, err
	}
	cats, err := s.categories.List(ctx)
	if err != nil {
		return nil, err
	}
	var messages []mongo.WriteModel
	var docs []transactions.Transaction
	now := time.Now().UTC()
	for _, r := range rows {
		id := r.rawID.Hex()
		if r.found {
			rep.AlreadyThere++
			rep.All = append(rep.All, NewRow{ID: id, Date: r.Date.Format("2006-01-02"), Name: r.Name, Narration: r.Text, Type: r.Type, Direction: direction(r.Credit), Paise: r.Paise, Exists: true})
			continue
		}
		e := edits[id]
		if e.Skip {
			continue
		}
		var err error
		if r.Row, err = e.apply(r.Row); err != nil {
			return nil, err
		}
		dir := direction(r.Credit)
		t := transactions.Transaction{
			ID: bson.NewObjectID(), RawID: r.rawID, Type: r.Type, AmountPaise: r.Paise, Direction: dir,
			OccurredAt: r.Date.UTC(), ReceivedAt: r.Date.UTC(), Bank: acc.Bank, AccountLast4: acc.Last4, AccountID: &acc.ID,
			Ref: r.Ref, RawVendor: r.Name, UPIID: r.UPI, Model: "statement-import", PromptVersion: "stmt-v1", CreatedAt: now,
		}
		if v := vendors.MatchIn(vs, r.Name, r.Name, r.UPI, r.Text); v != nil {
			t.VendorID, t.CategoryID = &v.ID, v.CategoryID
		}
		if e.VendorID != "" { // the person's pick beats the automatic match
			i := slices.IndexFunc(vs, func(v vendors.Vendor) bool { return v.ID.Hex() == e.VendorID })
			if i < 0 {
				return nil, ErrInput("a chosen vendor no longer exists")
			}
			t.VendorID, t.CategoryID = &vs[i].ID, vs[i].CategoryID
		}
		// As with SMS: a vendor filed under Self Transfer settles the type.
		for _, c := range cats {
			if t.CategoryID != nil && c.ID == *t.CategoryID && c.Name == categories.SelfTransfer {
				t.Type = "transfer"
			}
		}
		if t.VendorID == nil && t.Type != "transfer" {
			t.NeedsReview, t.ReviewReason = true, "unknown_vendor"
		}
		if r.Date.Before(acc.OpeningAt) {
			rep.BeforeOpening++
		}
		n := NewRow{ID: id, Date: r.Date.Format("2006-01-02"), Name: r.Name, Narration: r.Text, Type: t.Type, Direction: dir, Paise: r.Paise, Known: t.VendorID != nil}
		if t.VendorID != nil {
			n.VendorID = t.VendorID.Hex()
		}
		rep.Add, rep.All = append(rep.Add, n), append(rep.All, n)
		docs = append(docs, t)
		// Every transaction has a raw message. Upsert: one may be left over from a transaction deleted since.
		messages = append(messages, mongo.NewReplaceOneModel().SetFilter(bson.M{"_id": r.rawID}).SetUpsert(true).SetReplacement(bson.M{
			"_id": r.rawID, "message": fmt.Sprintf("STATEMENT %s %s %d %s", r.Date.Format("2006-01-02"), r.Text, r.Paise, dir),
			"received_at": t.ReceivedAt, "status": raw_transactions.StatusParsed,
		}))
	}
	if !apply || len(docs) == 0 {
		return rep, nil
	}
	if err := s.write(ctx, messages, docs); err != nil {
		return nil, err
	}
	rep.Applied = true
	return rep, nil
}

// write stores everything or nothing.
func (s *Service) write(ctx context.Context, messages []mongo.WriteModel, docs []transactions.Transaction) error {
	sess, err := s.db.Client().StartSession()
	if err != nil {
		return err
	}
	defer sess.EndSession(ctx)
	_, err = sess.WithTransaction(ctx, func(ctx context.Context) (any, error) {
		if _, err := s.db.Collection(raw_transactions.Collection).BulkWrite(ctx, messages, options.BulkWrite()); err != nil {
			return nil, err
		}
		_, err := s.db.Collection(transactions.Collection).InsertMany(ctx, docs)
		return nil, err
	})
	if mongo.IsDuplicateKeyError(err) { // the same rows went in between the check and the write
		return ErrInput("some of these rows were just imported: preview again")
	}
	return err
}
