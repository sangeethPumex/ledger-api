package cardimport

import (
	"strings"
	"testing"

	"ledger-backend/internal/module/cards"
)

// The text pdftotext -raw gives for an Axis Neo statement, with the person, address, card number and UPI handles replaced.
const axisSample = "A PERSON\nSOME ADDRESS\nCITY 600001 Credit Card Number: 6530XXXXXXXX1234\nPayment Summary\nTotal Payment Due\n ₹ -0.00\nMinimum Payment Due\n ₹ -0.00\n" +
	"Payment Due Date\n12 Dec '26\nSelected Statement Month\nNov 2026\nCredit Limit\n ₹ 1,20,000.00\nOpening Balance\n ₹ 12,480.00\nTransaction Summary\n" +
	"Date Transaction Details Amount (INR) Debit/Credit\n" +
	"21 Nov '26 MB/IB PAYMENT #AAAA1111  ₹ 6,478.50 Credit\n" +
	"18 Nov '26 UPI/SOME SHOP/shop@bank/me@axis  ₹ 1,600.00 Debit\n" +
	"08 Nov '26\nUPI/K140 KFC Town\nKios/paytm.d1@pty/me@axis\n ₹ 706.65 Debit\n" +
	"08 Nov '26\nUPI/K140 KFC Town\nKios/paytm.d1@pty/me@axis\n ₹ 187.95 Debit\n" +
	"07 Nov '26 UPI/PENI TOWN/Q1@ybl/me@axis  ₹ 80.00 Debit\n" +
	"06 Nov '26\nUPI/K140 KFC Town\nKios/paytm.d1@pty/me@axis\n ₹ 186.90 Debit\n" +
	"05 Nov '26\nUPI/myG TOWN\nFUTUR/paytm.s1@pty/me@axis\n ₹ 3,717.00 Debit\n" +
	"03 Nov '26 MB/IB PAYMENT #BBBB2222  ₹ 10,956.73 Credit\n" +
	"30 Oct '26\nUPI/Zomato Media Private\nLim/zomato1@bank/me@axis\n ₹ 780.73 Debit\n" +
	"28 Oct '26 MB/IB PAYMENT #CCCC3333  ₹ 100.00 Credit\n" +
	"24 Oct '26\nUPI/A SWEETS\nKAKKA/Vyapar.1@bank/me@axis\n ₹ 290.00 Debit\n" +
	"08 Oct '26 FLIPKART INTERNET PRI  ₹ 2,494.00 Credit\n**End of Transaction Summary**\nNeo Rupay Credit card Monthly Statement\nPage 1 of 1\n"

func TestParseAxis(t *testing.T) {
	for _, text := range []string{axisSample, strings.ReplaceAll(axisSample, "₹ ", "")} { // with the rupee sign, as pdftotext -enc UTF-8 gives it, and without
		if _, err := Parse(text); err != nil {
			t.Fatal(err)
		}
	}
	p, err := Parse(axisSample)
	if err != nil {
		t.Fatal(err)
	}
	if p.Bank != "Axis Bank" || p.Last4 != "1234" || p.Limit != 12000000 || p.TotalDue != 0 || p.MinDue != 0 || p.Opening != 1248000 {
		t.Errorf("header: %+v", p)
	}
	if p.Spends != 754923 || p.Repayments != 2002923 {
		t.Errorf("totals: spends %d, repayments %d", p.Spends, p.Repayments)
	}
	if p.Due != cards.Day(2026, 12, 12) || p.Date != cards.Day(2026, 11, 21) || p.To != p.Date || p.From != cards.Day(2026, 10, 8) {
		t.Errorf("dates: from %v to %v date %v due %v", p.From, p.To, p.Date, p.Due)
	}
	if len(p.Rows) != 12 {
		t.Fatalf("%d rows", len(p.Rows))
	}
	for i, want := range []struct{ vendor, kind string }{{"MB/IB PAYMENT", "payment"}, {"SOME SHOP", "spend"}, {"K140 KFC Town Kios", "spend"}, {}, {"PENI TOWN", "spend"}, {}, {"myG TOWN FUTUR", "spend"}, {}, {"Zomato Media Private Lim", "spend"}, {}, {"A SWEETS KAKKA", "spend"}, {"FLIPKART INTERNET PRI", "refund"}} {
		if want.vendor != "" && (p.Rows[i].Vendor != want.vendor || p.Rows[i].Kind != want.kind) {
			t.Errorf("row %d: %+v, want %+v", i, p.Rows[i], want)
		}
	}
	if _, err := Parse(strings.Replace(axisSample, "1,600.00 Debit", "1,601.00 Debit", 1)); err == nil || !strings.Contains(err.Error(), "do not add up") {
		t.Errorf("a wrong row must fail the check: %v", err)
	}
	if _, err := Parse(strings.Replace(axisSample, " ₹ 706.65 Debit\n", "", 1)); err == nil {
		t.Error("a row with no amount must fail")
	}
}
