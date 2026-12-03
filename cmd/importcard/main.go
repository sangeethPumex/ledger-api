// importcard adds the rows of a credit card statement (a JSON file of rows read from the PDF) that the SMS pipeline has not already recorded.
// It is a dry run unless -apply is given. The file's rows must reconcile with the statement's own totals, or nothing is imported.
// Vendors are matched exactly as SMS parsing does, so unknown merchants land in review.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"ledger-backend/internal/db"
	"log"
	"os"
	"time"

	"github.com/joho/godotenv"
	"go.mongodb.org/mongo-driver/v2/bson"

	"ledger-backend/internal/module/cards"
	"ledger-backend/internal/module/transactions"
	"ledger-backend/internal/module/vendors"
)

var ist = time.FixedZone("IST", 5*3600+1800)

type stmtRow struct {
	Date     string `json:"date"`
	Vendor   string `json:"vendor"`
	Paise    int64  `json:"paise"`
	Kind     string `json:"kind"` // spend | refund | payment | points
	Place    string `json:"place"`
	Category string `json:"category"`
	Note     string `json:"note"`
}

type statement struct {
	CardLast4     string    `json:"card_last4"`
	Bank          string    `json:"bank"`
	StatementDate string    `json:"statement_date"`
	OpeningPaise  int64     `json:"opening_paise"`
	Rows          []stmtRow `json:"rows"`
	RawTotals     struct {
		Spends              int64 `json:"spends"`
		RefundsAndRepayment int64 `json:"refunds_and_repayments"`
		Points              int64 `json:"points"`
		TotalDue            int64 `json:"total_due"`
	} `json:"totals"`
}

// reconcile checks the rows against the statement's printed totals: opening + spends - refunds and repayments - points = total due.
func (s *statement) reconcile() error {
	var spend, rr, pts int64
	for _, r := range s.Rows {
		switch r.Kind {
		case "spend":
			spend += r.Paise
		case "refund", "payment":
			rr += r.Paise
		case "points":
			pts += r.Paise
		default:
			return fmt.Errorf("row %s %s: unknown kind %q", r.Date, r.Vendor, r.Kind)
		}
	}
	t := s.RawTotals
	switch {
	case spend != t.Spends:
		return fmt.Errorf("spends add up to %d but the statement says %d", spend, t.Spends)
	case rr != t.RefundsAndRepayment:
		return fmt.Errorf("refunds and repayments add up to %d but the statement says %d", rr, t.RefundsAndRepayment)
	case pts != t.Points:
		return fmt.Errorf("points add up to %d but the statement says %d", pts, t.Points)
	case s.OpeningPaise+spend-rr-pts != t.TotalDue:
		return fmt.Errorf("opening + spends - repayments - points = %d but the statement says %d is due", s.OpeningPaise+spend-rr-pts, t.TotalDue)
	}
	return nil
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func main() {
	apply := flag.Bool("apply", false, "write to the database (default: dry run)")
	flag.Parse()
	if flag.NArg() != 1 {
		log.Fatal("usage: importcard [-apply] statement.json")
	}
	b, err := os.ReadFile(flag.Arg(0))
	check(err)
	var st statement
	check(json.Unmarshal(b, &st))
	if err := st.reconcile(); err != nil {
		log.Fatalf("statement does not reconcile, nothing imported: %v", err)
	}
	fmt.Printf("statement reconciles: %d rows, total due %.2f\n", len(st.Rows), float64(st.RawTotals.TotalDue)/100)

	_ = godotenv.Load(".env")
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	pool, err := db.Open(ctx, os.Getenv("DATABASE_URL"))
	check(err)
	pg, err := db.ForName(ctx, pool, envOr("IMPORT_USER", "ME"))
	check(err)
	cSvc := cards.NewService(pg)
	vSvc := vendors.NewService(pg)
	card, err := cSvc.Match(ctx, st.Bank, st.CardLast4)
	check(err)
	if card == nil {
		log.Fatalf("no card with last 4 digits %s in the app: add it on the Cards page first", st.CardLast4)
	}
	vs, err := vSvc.List(ctx)
	check(err)
	fmt.Printf("card: %s (%s)\n", card.Name, card.ID.Hex())

	first, _ := time.ParseInLocation("2006-01-02", st.Rows[0].Date, ist)
	last, _ := time.ParseInLocation("2006-01-02", st.Rows[len(st.Rows)-1].Date, ist)
	existing, err := db.All[transactions.Transaction](ctx, pg, `SELECT `+transactions.Columns+` FROM ledger.transactions t
		WHERE user_id = $1 AND occurred_at >= $2 AND occurred_at < $3 AND (card_id = $4 OR paid_card_id = $4 OR account_last4 = $5) ORDER BY occurred_at, id`,
		pg.UserID, first.AddDate(0, 0, -3), last.AddDate(0, 0, 4), card.ID, st.CardLast4)
	check(err)
	used := make([]bool, len(existing))
	fmt.Printf("%d transactions already recorded for this card in the window\n", len(existing))

	day := func(t time.Time) string { return t.In(ist).Format("2006-01-02") }
	// The same payment when the amount and the day match (the SMS can be a day off), each existing row used at most once.
	seen := func(r stmtRow, d time.Time) *transactions.Transaction {
		for i := range existing {
			t := &existing[i]
			if used[i] || t.AmountPaise != r.Paise {
				continue
			}
			if day(t.OccurredAt) == day(d) || day(t.OccurredAt) == day(d.AddDate(0, 0, 1)) || day(t.OccurredAt) == day(d.AddDate(0, 0, -1)) {
				used[i] = true
				return t
			}
		}
		return nil
	}

	added := 0
	for _, r := range st.Rows {
		d, err := time.ParseInLocation("2006-01-02", r.Date, ist)
		check(err)
		label := fmt.Sprintf("%s %-7s %10.2f %-16s %s", r.Date, r.Kind, float64(r.Paise)/100, r.Vendor, r.Note)
		if t := seen(r, d); t != nil {
			extra := ""
			if r.Kind == "payment" && t.PaidCardID == nil {
				extra = "  <- a bank debit of this amount exists but is not linked to the card: pick this card on it in Transactions"
			}
			fmt.Println("skip (already recorded)   ", label, extra)
			continue
		}
		msg := fmt.Sprintf("CARD STATEMENT %s %s %s %s %d %s", st.CardLast4, st.StatementDate, r.Date, r.Vendor, r.Paise, r.Kind)
		done, err := transactions.Imported(ctx, pg, msg)
		check(err)
		if done {
			fmt.Println("skip (already imported)   ", label)
			continue
		}
		t := transactions.Transaction{
			ID: bson.NewObjectID(), RawID: bson.NewObjectID(), Type: "expense", AmountPaise: r.Paise, Direction: "debit",
			OccurredAt: d.UTC(), ReceivedAt: d.UTC(), Bank: st.Bank, AccountLast4: st.CardLast4, CardID: &card.ID,
			RawVendor: r.Vendor, Model: "statement-import", PromptVersion: "stmt-v1", CreatedAt: time.Now().UTC(),
		}
		switch r.Kind {
		case "refund", "points": // points redeemed reduce the bill like a refund; both come off the net spend
			t.Type, t.Direction = "refund", "credit"
		case "payment":
			t.Type, t.Direction, t.PaidCardID, t.TypeBefore = "card_bill_payment", "credit", &card.ID, "transfer"
		}
		if r.Kind == "spend" || r.Kind == "refund" {
			if v := vendors.MatchIn(vs, r.Vendor, r.Vendor, "", r.Vendor); v != nil {
				t.VendorID, t.CategoryID = &v.ID, v.CategoryID
			} else {
				t.NeedsReview, t.ReviewReason = true, "unknown_vendor"
			}
		}
		note := "vendor matched"
		if t.VendorID == nil && (r.Kind == "spend" || r.Kind == "refund") {
			note = "vendor unknown (goes to review)"
		}
		fmt.Println("ADD ", label, note)
		added++
		if !*apply {
			continue
		}
		check(transactions.Import(ctx, pg, msg, &t))
	}
	fmt.Printf("%d to add (apply=%v)\n", added, *apply)
}

func check(err error) {
	if err != nil {
		log.Fatal(err)
	}
}
