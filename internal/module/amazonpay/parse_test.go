package amazonpay

import (
	"strings"
	"testing"
)

// Shaped like pdftotext -raw output: each page's amounts first, then its rows. The last row of page 1 is cut by the page break
// (date on page 2); the last row of page 2 is repeated on page 3, where it shows as Failed with its struck amount after the date.
const sample = `Your transactions
Dec 2026
₹878
+ ₹2,094
₹522.07
Amazon Pay Later
Paid on Amazon
11 Dec 2026, 06:59 AM
Amazon Pay Balance
Added Money
15 Nov 2026, 05:24 PM
Amazon Pay Later
Paid on MORE RETAIL PRIVATE…
Hello, Sangeeth 0
https://www.amazon.in/gp/payment/statement 1/4
` + "\f" + `₹1,187
Failed
₹839.42
04 Oct 2026, 05:39 PM
UPI
Paid on Amazon
03 Oct 2026, 09:55 AM
Credit card
Paid on Amazon
05 Sep 2026, 10:35 PM
₹14,294.89
UPI
Paid on Amazon
03 Jun 2026, 11:54 AM
https://www.amazon.in/gp/payment/statement 2/4
` + "\f" + `Failed
+ ₹100
UPI
Paid on Amazon
03 Jun 2026, 11:54 AM
₹839.42
UPI
Added Money
02 Apr 2026, 08:00 PM
https://www.amazon.in/gp/payment/statement 3/4
`

func TestParse(t *testing.T) {
	rows, err := Parse(sample)
	if err != nil {
		t.Fatal(err)
	}
	// Dropped: the Amazon Pay Balance row, the credit card row, and the 03 Jun row that page 3 shows as Failed.
	want := []struct {
		date, method string
		paise        int64
		credit       bool
	}{
		{"2026-12-11 06:59", "Amazon Pay Later", 87800, false},
		{"2026-10-04 17:39", "Amazon Pay Later", 52207, false}, // its date is on page 2
		{"2026-10-03 09:55", "UPI", 118700, false},
		{"2026-04-02 20:00", "UPI", 10000, true},
	}
	if len(rows) != len(want) {
		t.Fatalf("got %d rows: %+v", len(rows), rows)
	}
	for i, w := range want {
		r := rows[i]
		if got := r.Date.Format("2006-01-02 15:04"); got != w.date || r.Method != w.method || r.Paise != w.paise || r.Credit != w.credit {
			t.Errorf("row %d = %s %s %d %v, want %+v", i, got, r.Method, r.Paise, r.Credit, w)
		}
	}
}

func TestParseCountMismatch(t *testing.T) {
	if _, err := Parse(strings.Replace(sample, "₹878\n", "", 1)); err == nil {
		t.Fatal("expected an error when rows and amounts differ")
	}
	if _, err := Parse("nothing here"); err == nil {
		t.Fatal("expected an error with no transactions")
	}
}
