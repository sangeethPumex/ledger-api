package cardimport

import (
	"strings"
	"testing"

	"ledger-backend/internal/module/cards"
)

// What pdftotext -raw gives for a Federal Bank One statement: the amounts of the table come bottom row first, away from their rows,
// and the refund (14 Dec, 34.04) is not marked as one.
const sample = "(Rupees)\r\nFederal Bank One Credit Card Statement (20 Nov 2026 - 19 Dec 2026)\r\nSUMMARY\r\nOne Credit Card Number\r\n4213-89XX-XXXX-3527\r\n" +
	"Statement Date\r\n20 Dec 2026\r\nPayment Due Date\r\n06 Jan 2027\r\nCredit Limit\r\n60,000.00\r\nTotal Amount Due\r\n3,756.33\r\nMinimum Amount Due\r\n187.82\r\n" +
	"STATEMENT ILLUSTRATION\r\nOpening Balance (as on 20 Nov 2026)\r\n6,280.54\r\nSpends (in Dec) + 6,289.37\r\nInterest Charges (including taxes) + 0.00\r\n" +
	"Fees & Charges (including taxes) + 0.00\r\nRepayments & Refunds - 8,813.58\r\nNew EMI - 0.00\r\nPaid via points - 0.00\r\nTotal Amount Due\r\n=\r\n3,756.33\r\n" +
	"Minimum Amount Due 187.82\r\n\f" +
	"345.80\r\n34.04\r\n3,444.57\r\n2,499.00\r\n2,499.00\r\n6,280.54\r\nAmount (Rs.)\r\nTRANSACTION HISTORY\r\n" +
	"22 Nov Paid Via Upi Repayments\r\n25 Nov Policybazaar Insurance Insurance TOKEN_ECOM 49.98\r\n03 Dec Paid Via Upi Repayments\r\n" +
	"13 Dec Kumar Sales And Service Fuel POS Cochin\r\n14 Dec Kumar Sales And Service Fuel POS\r\n18 Dec District by Zomato Entertainment TOKEN_ECOM 6.92\r\n" +
	"IMPORTANT INFORMATION\r\n\f"

func TestParseOneCard(t *testing.T) {
	p, err := Parse(sample)
	if err != nil {
		t.Fatal(err)
	}
	if p.Last4 != "3527" || p.TotalDue != 375633 || p.MinDue != 18782 || p.Limit != 6000000 || p.Opening != 628054 {
		t.Errorf("header read wrong: %+v", p)
	}
	if d := p.Date.Format("2006-01-02"); d != "2026-12-20" || p.Due.Format("2006-01-02") != "2027-01-06" || p.From.Format("2006-01-02") != "2026-11-20" {
		t.Errorf("dates: %s %s %s", d, p.Due, p.From)
	}
	if p.RowsError != "" {
		t.Fatalf("rows rejected: %s", p.RowsError)
	}
	want := []struct {
		date, vendor, kind string
		paise              int64
	}{
		{"2026-11-22", "Paid Via Upi", "payment", 628054},
		{"2026-11-25", "Policybazaar Insurance", "spend", 249900},
		{"2026-12-03", "Paid Via Upi", "payment", 249900},
		{"2026-12-13", "Kumar Sales And Service", "spend", 344457},
		{"2026-12-14", "Kumar Sales And Service", "refund", 3404},
		{"2026-12-18", "District by Zomato", "spend", 34580},
	}
	if len(p.Rows) != len(want) {
		t.Fatalf("%d rows, want %d: %+v", len(p.Rows), len(want), p.Rows)
	}
	for i, w := range want {
		r := p.Rows[i]
		if r.Date.Format("2006-01-02") != w.date || r.Vendor != w.vendor || r.Kind != w.kind || r.Paise != w.paise {
			t.Errorf("row %d: got %+v, want %+v", i, r, w)
		}
	}
	if b := p.Bill(); b.TotalDue != 375633 || b.Credits != 881358 || b.Charges != 0 {
		t.Errorf("bill: %+v", b)
	}
}

func TestParseRefusals(t *testing.T) {
	for name, tc := range map[string]struct{ text, want string }{
		"other bank":     {"HDFC Bank statement", "cannot be read"},
		"figures differ": {strings.Replace(sample, "Total Amount Due\r\n3,756.33\r\nMinimum", "Total Amount Due\r\n3,756.34\r\nMinimum", 1), "do not add up"},
		"due before":     {strings.Replace(sample, "06 Jan 2027", "06 Dec 2026", 1), "due date"},
	} {
		if _, err := Parse(tc.text); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: got %v, want error with %q", name, err, tc.want)
		}
	}
}

// A bad row table must not lose the bill: the figures are kept, only the rows are dropped.
func TestBadRowsKeepTheBill(t *testing.T) {
	p, err := Parse(strings.Replace(sample, "345.80\r\n", "", 1))
	if err != nil || p.TotalDue != 375633 {
		t.Fatalf("bill lost: %v", err)
	}
	if p.RowsError == "" || p.Rows != nil {
		t.Errorf("rows should be rejected: %+v %q", p.Rows, p.RowsError)
	}
}

func TestNewYearRows(t *testing.T) {
	r, err := readRow("03 Jan Shop Fuel POS", cards.Day(2026, 12, 20))
	if err != nil || r.Date.Format("2006-01-02") != "2027-01-03" || r.Vendor != "Shop" || r.Category != "Fuel" {
		t.Errorf("%+v %v", r, err)
	}
}

// What pdftotext -raw gives for an HDFC statement: "C" for the rupee, Indian digit grouping, wrapped descriptions, "+ C" for a credit and
// "+ 44" for reward points. The total due is rounded to the rupee (51,634.78 - 51,635.00 + 5,084.28 = 5,084.06).
const hdfcSample = "TOTAL AMOUNT DUE\nC5,084.00\nMINIMUM DUE\nC2,810.00\nDUE DATE\n05 Jan, 2027\nReward Points\n3,358\n" +
	"Domestic Transactions\nDATE & TIME TRANSACTION DESCRIPTION REWARDS AMOUNT PI\nA B [CKYC ID : 1 ]\n16/11/2026| 00:00\nIGST-VPS2732155759093-RATE 18.0 -32 (Ref#\n09999999981116007599446)\nC 25.74 l\n" +
	"17/11/2026| 18:17 ANTHROPIC* CLAUDE SUB4152360599 + 44 C 2,399.00 l\n20/11/2026| 00:00 1.75% on all DCC Transaction (Ref# ST263250084000011045836) C 41.98 l\n" +
	"23/11/2026| 10:32\nCREDIT CARD PAYMENTNet Banking (Ref#\n00000000001123019050813)\n+ C 51,635.00 l\n16/12/2026| 00:00 EMI M-AMAZON SELLER SERVIC,P:04,0001452 C 2,502.00 l\n" +
	"16/12/2026| 00:00\nMER EMI ,INT NBR:04,00000145268262 (Ref#\n09999999981216007694385)\nC 108.00 l\nPage 1 of 3\n" +
	"FINANCE CHARGES\nC51,634.78 C51,635.00 C5,084.28 C0.00\nTOTAL CREDIT LIMIT\nAVAILABLE CREDIT LIMIT AVAILABLE CASH LIMIT\nC1,38,000 C1,26,726 C55,200\n" +
	"DUPLICATE Diners Privilege Credit Card Statement\nHSN Code: 997113 HDFC Bank Credit Cards GSTIN: 33AAACH2702H2Z6\n00361010XXXX1234\n0001015260002996297\n16 Dec, 2026\n17 Nov, 2026 - 16 Dec, 2026\n" +
	"International Transactions\n20/11/2026 | 00:00\nIGST-VPS2732566358111-RATE 18.0 -32 (Ref#\nST263250084000011045836)\nC 7.56 l\nPage 2 of 3\n"

func TestParseHDFC(t *testing.T) {
	p, err := Parse(hdfcSample)
	if err != nil {
		t.Fatal(err)
	}
	if p.Bank != "HDFC Bank" || p.Last4 != "1234" || p.TotalDue != 508400 || p.MinDue != 281000 || p.Limit != 13800000 || p.Opening != 5163478 {
		t.Errorf("header read wrong: %+v", p)
	}
	if p.Date.Format("2006-01-02") != "2026-12-16" || p.From.Format("2006-01-02") != "2026-11-17" || p.To.Format("2006-01-02") != "2026-12-16" || p.Due.Format("2006-01-02") != "2027-01-05" {
		t.Errorf("dates: %v %v %v %v", p.Date, p.From, p.To, p.Due)
	}
	if p.RowsError != "" || len(p.Rows) != 7 {
		t.Fatalf("rows: %d %q", len(p.Rows), p.RowsError)
	}
	if r := p.Rows[1]; r.Vendor != "ANTHROPIC* CLAUDE SUB4152360599" || r.Paise != 239900 || r.Kind != "spend" {
		t.Errorf("reward points must not stay in the name: %+v", r)
	}
	if r := p.Rows[3]; r.Kind != "payment" || r.Paise != 5163500 {
		t.Errorf("payment: %+v", r)
	}
	if _, err := Parse(strings.Replace(hdfcSample, "C5,084.00", "C5,184.00", 1)); err == nil || !strings.Contains(err.Error(), "do not add up") {
		t.Errorf("a total off by a rupee amount must be refused: %v", err)
	}
	if p, err := Parse(strings.Replace(hdfcSample, "C 108.00 l", "C 109.00 l", 1)); err != nil || p.RowsError == "" {
		t.Errorf("bad rows must keep the bill: %v", err)
	}
}

func TestParseOneCardWithoutLimit(t *testing.T) {
	p, err := Parse(strings.Replace(sample, "Credit Limit\r\n60,000.00\r\n", "", 1))
	if err != nil || p.Limit != 0 || p.TotalDue != 375633 {
		t.Fatalf("%v %+v", err, p)
	}
}

func TestParseHDFCNothingDue(t *testing.T) {
	s := strings.NewReplacer("C5,084.00", "C0.00", "C2,810.00", "C0.00", "05 Jan, 2027", "Nil").Replace(hdfcSample)
	if _, err := Parse(s); err != nil && !strings.Contains(err.Error(), "add up") {
		t.Fatal(err)
	}
	if _, err := Parse(strings.Replace(hdfcSample, "05 Jan, 2027", "Nil", 1)); err == nil {
		t.Fatal("Nil due date with an amount due must be rejected")
	}
}
