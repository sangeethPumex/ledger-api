package transactions

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"ledger-backend/internal/nim"
)

// Checks the real parsing model on made-up alerts. It costs API calls, so it only runs on request:
// LLM_LIVE=1 KRUTRIM_API_KEY=... go test -run LiveParse -v ./internal/module/transactions/
func TestLiveParse(t *testing.T) {
	if os.Getenv("LLM_LIVE") == "" {
		t.Skip("set LLM_LIVE=1 to call the model")
	}
	llm, _, err := nim.FromEnv()
	if err != nil {
		t.Fatal(err)
	}
	llm.MinGap = time.Second
	system := systemPrompt([]string{"Food", "Travel", "Shopping", "Bills", "Groceries", "Health"}, "ASHA RAO", "")
	type want struct {
		name, msg, dir, typ, last4, ref, date string
		paise                                 int64 // 0: not a transaction
	}
	cases := []want{
		{"email upi debit", "Dear Customer, Rs.349.00 has been debited from account 4821 to VPA zomato@hdfcbank ZOMATO LTD on 31-12-26. Your UPI transaction reference number is 100200300401. If you did not authorize this, call the bank. Warm Regards, HDFC Bank", "debit", "expense", "4821", "100200300401", "2026-12-31", 34900},
		{"email card spend", "Thank you for using your HDFC Bank Credit Card ending 7712 for Rs 12,499.50 at CROMA RETAIL on 28-12-2026 18:22:05. Available limit: Rs 88,000.00.", "debit", "expense", "7712", "", "2026-12-28", 1249950},
		{"tiny debit", "Sent Rs.5.00 from Kotak Bank A/c X3310 to chaiwala@okaxis on 01-01-27. UPI Ref 100200300402.", "debit", "expense", "3310", "100200300402", "2027-01-01", 500},
		{"salary email", "Your A/c XX4821 is credited with INR 85,000.00 on 01-Jan-2027 by NEFT from ACME SOFTWARE PVT LTD. Avl bal INR 91,204.10", "credit", "income", "4821", "", "2027-01-01", 8500000},
		{"refund", "Refund of Rs 799.00 from AMAZON has been credited to your Credit Card ending 7712 on 30/12/2026.", "credit", "refund", "7712", "", "2026-12-30", 79900},
		{"atm", "Rs.2000 withdrawn from A/c XX4821 at ATM MG ROAD on 29-12-26. Bal Rs 4,100.00", "debit", "atm", "4821", "", "2026-12-29", 200000},
		{"self transfer", "INR 10,000.00 debited from A/c XX4821 on 27-12-26 to ASHA RAO via IMPS Ref 100200300403.", "debit", "transfer", "4821", "100200300403", "2026-12-27", 1000000},
		{name: "otp", msg: "123456 is your OTP for a transaction of Rs 4,999.00 at FLIPKART on card ending 7712. Do not share it."},
		{name: "promo", msg: "You are pre-approved for a personal loan of Rs 5,00,000. Apply now and get it credited in 10 minutes!"},
		{name: "declined", msg: "Your transaction of Rs 1,200.00 on Credit Card ending 7712 at SWIGGY was declined due to insufficient limit."},
		{name: "bill reminder", msg: "Your HDFC Bank Credit Card statement: Total due Rs 23,410.00, minimum due Rs 1,180.00, pay by 18-01-2027."},
		{name: "mandate notice", msg: "Rs 649.00 will be debited from A/c XX4821 on 05-01-2027 towards NETFLIX e-mandate."},
	}
	failed, start := 0, time.Now()
	for _, c := range cases {
		reply, err := llm.Chat(context.Background(), system, c.msg)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		e, paise, at, err := parseExtraction(reply, c.msg, time.Now())
		var bad []string
		switch {
		case err != nil:
			bad = append(bad, "unreadable: "+err.Error())
		case c.paise == 0:
			if e.IsTransaction {
				bad = append(bad, "counted as a transaction")
			}
		case !e.IsTransaction:
			bad = append(bad, "missed")
		default:
			check := func(field, got, want string) {
				if got != want {
					bad = append(bad, field+" "+got+" want "+want)
				}
			}
			if paise != c.paise {
				bad = append(bad, "wrong amount "+e.Amount.String())
			}
			check("direction", e.Direction, c.dir)
			check("type", e.Type, c.typ)
			check("last4", e.AccountLast4, c.last4)
			check("ref", e.Ref, c.ref)
			check("date", at.In(ist).Format("2006-01-02"), c.date)
		}
		if bad != nil {
			failed++
			t.Errorf("%s: %s", c.name, strings.Join(bad, "; "))
		}
	}
	t.Logf("%s: %d/%d right in %s", llm.Model, len(cases)-failed, len(cases), time.Since(start).Round(time.Second))
}
