package statements

import (
	"context"
	"fmt"
	"os/exec"
	"strings"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"ledger-backend/internal/ist"
	"ledger-backend/internal/module/transactions"
)

// Made-up statements in each layout.
const (
	hdfcAppText = `Account Statement  XXXXXXXXXX5963
03/11/26  UPI-ASHA STORES-asha@okaxis-OKAX-630712345678      0000630712345678 03/11/26 250.00 9,750.00
          0-GROCERIES
04/11/26  NWD-435584XXXXXX1234-ATM                           0000000000004521 04/11/26 1,000.00 8,750.00
05/11/26  UPI-JANE DOE-jane@okhdfc-HDFC-630912345678-SAVE    0000630912345678 05/11/26 700.00 9,450.00

STATEMENT SUMMARY :-
Opening Balance   Debits   Credits
 10,000.00
`
	hdfcNetText = `Opening Balance
 10,000.00
Date Narration Chq./Ref.No. Value Dt Withdrawal Amt. Deposit Amt. Closing Balance
03/11/26 UPI-ASHA STORES-asha@okaxis
-GROCERIES 0000630712345678 03/11/26 250.00 9,750.00
Page No .: 1
address block
Registered Office Address: somewhere
04/11/26 INTEREST PAID TILL 31-OCT 000000000000000 04/11/26 100.00 9,850.00
STATEMENT SUMMARY :-
`
	kotakText = `Account Statement
Opening Balance - 1,000.00
# Date Description Ref Withdrawal Deposit Balance
1 03 Nov 2026 UPI/RAVI/630712345678/Rent UPI-630712345678 400.00 600.00
2 04 Nov 2026 UPI/JANE DOE/630812345678/self
UPI-630812345678 50.00 650.00
Account Summary
`
	federalText = `Date Value Date Particulars
Tran
Type
03-NOV-2026 03-NOV-2026
10:35:36 AM
UPIOUT/630712345678
/ravi@oksbi/UPI/0000
D 400 600
03-NOV-2026 03-NOV-2026
12:19:44 PM
UPI IN/630812345678/jane.
doe@fbl/UPI/0000
C 50.5 650.5
Page 2 of 2
04-NOV-2026 04-NOV-2026
07:28:47 PM
CHRG/MOB ALERT/OCT26 D 1.78 648.72
GRAND TOTAL 401.78 50.5
`
	unionText = `01-11-2026 S1 UPIAB/630712345678/DR/ASHA/UBIN/asha@ybl 100.00(Dr) 900.00(Cr)
02-11-2026 S2 UPIAB/630712345678/REV/999/UBIN/x 100.00(Cr) 1,000.00(Cr)
03-11-2026 S3 NEFT salary 5,000.00(Cr) 6,000.00(Cr)
04-11-2026 T4
UPIAR/630700000001/CR/JANE DO
/HDFC/janedoe
1,000.00(Cr) 7,000.00(Cr)
05-11-2026 T5
UPIAR/630700000002/DR/RAVI KUM
/SBIN/ravi@ok
200.00(Dr) 6,800.00(Cr)
`
)

func describe(rows []Row) string {
	var out []string
	for _, r := range rows {
		out = append(out, fmt.Sprintf("%s %s %s %d %s", r.Date.Format("02-01"), r.Type, direction(r.Credit), r.Paise, r.Name))
	}
	return strings.Join(out, "\n")
}

func TestParseLayouts(t *testing.T) {
	for _, c := range []struct{ bank, text, format, want string }{
		{"HDFC Bank", hdfcAppText, "HDFC app", "03-11 expense debit 25000 ASHA STORES\n04-11 atm debit 100000 ATM\n05-11 transfer credit 70000 JANE DOE"},
		{"HDFC Bank", hdfcNetText, "HDFC net banking", "03-11 expense debit 25000 ASHA STORES\n04-11 income credit 10000 HDFC Bank interest"},
		{"Kotak Bank", kotakText, "Kotak", "03-11 expense debit 40000 RAVI\n04-11 transfer credit 5000 JANE DOE"},
		{"Federal Bank", federalText, "Federal Bank", "03-11 expense debit 40000 ravi@oksbi\n03-11 income credit 5050 jane.doe@fbl\n04-11 expense debit 178 Federal Bank charges"},
		{"Union Bank of India", unionText, "Union Bank", "01-11 expense debit 10000 ASHA\n02-11 refund credit 10000 ASHA\n03-11 income credit 500000 \n04-11 transfer credit 100000 JANE DO\n05-11 expense debit 20000 RAVI KUM"},
	} {
		p := read(context.Background(), []byte(strings.ReplaceAll(c.text, "\n", "\r\n")), formatsFor(c.bank), "", "Jane Doe")
		if p.err != nil {
			t.Errorf("%s: %v", c.format, p.err)
		} else if p.format != c.format || describe(p.rows) != c.want {
			t.Errorf("%s read as %s:\n%s\nwant:\n%s", c.format, p.format, describe(p.rows), c.want)
		}
	}
}

func TestKotakWithoutHolderName(t *testing.T) {
	if rows, err := parseKotak(kotakText, ""); err != nil || len(rows) != 2 {
		t.Fatalf("%d rows, %v", len(rows), err)
	}
}

func TestReadRejects(t *testing.T) {
	for name, text := range map[string]string{
		"a wrong amount":    strings.Replace(hdfcAppText, "1,000.00 8,750.00", "999.00 8,750.00", 1),
		"a lost row":        strings.Replace(hdfcAppText, "04/11/26  NWD", "xx  NWD", 1),
		"not a statement":   "hello",
		"binary":            "\xff\xfe\x00",
		"an impossible day": strings.Replace(hdfcAppText, "04/11/26  NWD", "44/11/26  NWD", 1),
	} {
		if p := read(context.Background(), []byte(text), formatsFor("hdfc"), "", ""); p.err == nil {
			t.Errorf("%s was accepted: %s", name, describe(p.rows))
		}
	}
	if formatsFor("Some Other Bank") != nil {
		t.Error("an unknown bank got a layout")
	}
}

func TestReadAllKeepsOrderAndPerFileErrors(t *testing.T) {
	files := []File{{"a", []byte(kotakText)}, {"b", []byte("junk")}}
	for range 10 {
		files = append(files, File{"c", []byte(kotakText)})
	}
	got := readAll(context.Background(), files, formatsFor("kotak"), "", "")
	for i, p := range got {
		if (p.err != nil) != (i == 1) || (i != 1 && len(p.rows) != 2) {
			t.Fatalf("file %d: %d rows, %v", i, len(p.rows), p.err)
		}
	}
}

func TestCollectCountsOverlapOnce(t *testing.T) {
	d := time.Date(2026, 11, 3, 0, 0, 0, 0, ist.Loc)
	r := Row{Date: d, Text: "same", Paise: 100, balance: 900}
	acc := bson.NewObjectID()
	// twice in one statement: two payments; the same two in an overlapping statement: still two
	got := collect(acc, []parsed{{rows: []Row{r, r}}, {rows: []Row{r, r}}})
	if len(got) != 2 || got[0].rawID == got[1].rawID {
		t.Fatalf("got %d rows", len(got))
	}
	if again := collect(acc, []parsed{{rows: []Row{r}}}); again[0].rawID != got[0].rawID {
		t.Error("the id changed between imports")
	}
	if other := collect(bson.NewObjectID(), []parsed{{rows: []Row{r}}}); other[0].rawID == got[0].rawID {
		t.Error("two accounts share an id")
	}
}

func TestMatch(t *testing.T) {
	d := time.Date(2026, 11, 3, 0, 0, 0, 0, ist.Loc)
	row := func(id byte, p int64, text string) entry {
		return entry{Row: Row{Date: d, Paise: p, Text: text}, rawID: bson.ObjectID{id}}
	}
	rows := []entry{
		row(1, 100, "imported before"),
		row(2, 200, "no ref here"),
		row(3, 200, "UPI 630712345678"),
		row(4, 300, "only one of two is recorded"),
		row(5, 300, "only one of two is recorded"),
		row(6, 400, "new"),
	}
	next := d.AddDate(0, 0, 1)
	sms := func(p int64, ref string, at time.Time) transactions.Transaction {
		return transactions.Transaction{AmountPaise: p, Ref: ref, Direction: "debit", OccurredAt: at.UTC(), ReceivedAt: at.UTC()}
	}
	match(rows, []transactions.Transaction{
		{RawID: bson.ObjectID{1}, AmountPaise: 999}, // edited since the import
		sms(200, "630712345678", next),              // found by ref although the day differs
		sms(300, "", d.Add(20*time.Hour)),           // same IST day
		sms(400, "", next),                          // another day, no ref
	})
	var got []bool
	for _, r := range rows {
		got = append(got, r.found)
	}
	if want := "[true false true true false false]"; fmt.Sprint(got) != want {
		t.Errorf("found %v, want %s", got, want)
	}
}

// tinyPDF is a one-page PDF showing the lines.
func tinyPDF(text string) []byte {
	var s strings.Builder
	s.WriteString("BT /F1 8 Tf 20 780 Td 12 TL\n")
	for _, l := range strings.Split(strings.TrimSpace(text), "\n") {
		fmt.Fprintf(&s, "(%s) Tj T*\n", strings.NewReplacer(`\`, `\\`, "(", `\(`, ")", `\)`).Replace(l))
	}
	s.WriteString("ET")
	objs := []string{
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 600 800] /Contents 4 0 R /Resources << /Font << /F1 5 0 R >> >> >>",
		fmt.Sprintf("<< /Length %d >>\nstream\n%s\nendstream", s.Len(), s.String()),
		"<< /Type /Font /Subtype /Type1 /BaseFont /Courier >>",
	}
	pdf, offsets := "%PDF-1.4\n", ""
	for i, o := range objs {
		offsets += fmt.Sprintf("%010d 00000 n \n", len(pdf))
		pdf += fmt.Sprintf("%d 0 obj\n%s\nendobj\n", i+1, o)
	}
	xref := len(pdf)
	return []byte(pdf + fmt.Sprintf("xref\n0 %d\n0000000000 65535 f \n%strailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(objs)+1, offsets, len(objs)+1, xref))
}

func TestReadPDF(t *testing.T) {
	if _, err := exec.LookPath("pdftotext"); err != nil {
		t.Skip("pdftotext not installed")
	}
	p := read(context.Background(), tinyPDF(unionText), formatsFor("union"), "", "")
	if p.err != nil || len(p.rows) != 5 {
		t.Fatalf("%d rows, %v", len(p.rows), p.err)
	}
	if p = read(context.Background(), []byte("%PDF-1.4 broken"), formatsFor("union"), "", ""); p.err == nil {
		t.Error("a broken PDF was accepted")
	}
}

func TestEditOverlay(t *testing.T) {
	r := Row{Date: time.Date(2026, 11, 3, 0, 0, 0, 0, ist.Loc), Name: "RAVI", Type: "expense", Paise: 100}
	got, err := Edit{Name: " Ravi K ", Type: "emi", Paise: 250, Direction: "credit", Date: "2026-11-01"}.apply(r)
	if err != nil || got.Name != "Ravi K" || got.Type != "emi" || got.Paise != 250 || !got.Credit || got.Date.Day() != 1 {
		t.Fatalf("%+v %v", got, err)
	}
	for _, e := range []Edit{{Type: "bogus"}, {Direction: "up"}, {Date: "x"}, {Paise: -1}, {Date: "2999-01-01"}} {
		if _, err := e.apply(r); err == nil {
			t.Errorf("%+v was accepted", e)
		}
	}
}
