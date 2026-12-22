package cardimport

import "testing"

func TestParseAmazon(t *testing.T) {
	p, err := Parse("₹878\n₹1,187\nAmazon Pay Later\nPaid on Amazon\n11 Dec 2026, 06:59 AM\nUPI\nPaid on Amazon\n03 Dec 2026, 01:27 PM\nhttps://www.amazon.in/gp/payment/statement 1/1\n")
	if err != nil {
		t.Fatal(err)
	}
	if !p.NoBill || len(p.Rows) != 1 || p.Rows[0].Paise != 87800 || p.Rows[0].Vendor != "Amazon" || p.Rows[0].Kind != "spend" {
		t.Fatalf("got %+v", p)
	}
}
