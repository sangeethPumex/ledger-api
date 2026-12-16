// Package statements imports uploaded bank statements: it reads the rows, checks them against the running balance,
// and adds the ones the app has not recorded yet. The layouts come from the cmd/import* tools.
package statements

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"ledger-backend/internal/ist"
)

// Row is one statement line.
type Row struct {
	Date      time.Time
	Text, Ref string
	Name, UPI string
	Type      string
	Paise     int64
	Credit    bool
	balance   int64
}

// format is one bank's statement layout. mode is how pdftotext has to extract it.
type format struct {
	name, mode string
	parse      func(body, holder string) ([]Row, error)
}

// formatsFor lists the layouts to try for an account at this bank.
func formatsFor(bank string) []format {
	switch b := strings.ToLower(bank); {
	case strings.Contains(b, "hdfc"):
		return []format{{"HDFC app", "-layout", parseHDFCApp}, {"HDFC net banking", "-raw", parseHDFCNet}}
	case strings.Contains(b, "kotak"):
		return []format{{"Kotak", "-raw", parseKotak}}
	case strings.Contains(b, "union"):
		return []format{{"Union Bank", "-raw", parseUnion}}
	case strings.Contains(b, "federal"):
		return []format{{"Federal Bank", "-raw", parseFederal}, {"Federal Bank net banking", "-raw", parseFederalNet}}
	}
	return nil
}

var (
	refRe = regexp.MustCompile(`\d{12}`)
	upiRe = regexp.MustCompile(`[A-Za-z0-9._\-]+@[A-Za-z0-9]+`)

	hdfcStart = regexp.MustCompile(`^(\d{2}/\d{2}/\d{2})  (.*)$`)
	hdfcCont  = regexp.MustCompile(`^ {10}(\S.*?)\s*$`)
	hdfcOpen  = regexp.MustCompile(`(?s)Opening Balance.*?\n\s*([\d,]+\.\d\d)`)
	// hdfcTail ends a row: reference, value date, amount, closing balance. In the net-banking layout the narration before it is
	// optional, since it can wrap onto earlier lines.
	hdfcTail     = regexp.MustCompile(`^(?:(.*?)\s+)?(\S{6,20})\s+\d{2}/\d{2}/\d{2}\s+(-?[\d,]+\.\d\d)\s+([\d,]+\.\d\d)\s*$`)
	hdfcNetStart = regexp.MustCompile(`^(\d{2}/\d{2}/\d{2}) (.*)$`)

	kotakStart = regexp.MustCompile(`^\d+ (\d{2} \w{3} \d{4}) (.*)$`)
	kotakTail  = regexp.MustCompile(`^(.*?)\s*(UPI-\d{12})?(?:^|\s)([\d,]+\.\d\d)\s+([\d,]+\.\d\d)\s*$`) // the UPI ref is absent on fees and adjustments
	kotakOpen  = regexp.MustCompile(`Opening Balance[ -]+([\d,]+\.\d\d)`)

	// Federal: a "03-NOV-2026 03-NOV-2026" line, a time line, the narration, and "D|C amount balance" ending the last narration line.
	fedStart = regexp.MustCompile(`^(\d{2}-[A-Za-z]{3}-\d{4})\s+\d{2}-[A-Za-z]{3}-\d{4}$`)
	fedTime  = regexp.MustCompile(`^\d{1,2}:\d{2}:\d{2} [AP]M$`)
	fedTail  = regexp.MustCompile(`^(.*?)(?:^|\s)([DC])\s+([\d,]+(?:\.\d+)?)\s+([\d,]+(?:\.\d+)?)$`)

	// Federal net banking: "DD-MON-YYYY DD-MON-YYYY narration", wrapped narration, then "TYPE S<id> amount balance Cr" ending the row.
	fedNetStart = regexp.MustCompile(`^(\d{2}-[A-Za-z]{3}-\d{4}) \d{2}-[A-Za-z]{3}-\d{4}(?: (.*))?$`)
	fedNetTail  = regexp.MustCompile(`^(?:(.*?) )?[A-Z]+ S\d+ ([\d,]+\.\d\d) ([\d,]+\.\d\d) Cr$`)
	fedNetOpen  = regexp.MustCompile(`Opening Balance ([\d,]+\.\d\d) Cr`)

	unionStart   = regexp.MustCompile(`^\d{2}-\d{2}-\d{4} .*\((?:Cr|Dr)\)`)
	unionRow     = regexp.MustCompile(`^(\d{2}-\d{2}-\d{4}) (\S+) (.+) ([\d,]+\.?\d*)\((Cr|Dr)\) ([\d,]+\.?\d*)\((?:Cr|Dr)\)$`)
	unionDay     = regexp.MustCompile(`^\d{2}-\d{2}-\d{4} \S+$`)
	unionEnd     = regexp.MustCompile(`[\d,]+\.?\d*\((?:Cr|Dr)\) [\d,]+\.?\d*\((?:Cr|Dr)\)$`)
	unionRemarks = regexp.MustCompile(`^UPIA[BR]/(\d+)/(CR|DR|REV)/([^/]*)/[^/]*/(.*)$`)
)

func paise(s string) (int64, error) {
	f, err := strconv.ParseFloat(strings.ReplaceAll(s, ",", ""), 64)
	if err != nil {
		return 0, fmt.Errorf("bad amount %q", s)
	}
	if f < 0 {
		return -int64(-f*100 + 0.5), nil
	}
	return int64(f*100 + 0.5), nil
}

func date(layout, s string) (time.Time, error) {
	d, err := time.ParseInLocation(layout, s, ist.Loc)
	if err != nil {
		return d, fmt.Errorf("bad date %q", s)
	}
	return d, nil
}

func lines(body string) []string { return strings.Split(strings.ReplaceAll(body, "\r", ""), "\n") }

// isSelf says whether a payee name is the account holder, which makes the row a move between own accounts. Union Bank cuts
// the payee to 8 characters, so the start of the holder's name counts too, when long enough not to match by chance.
func isSelf(name, holder string) bool {
	holder, name = strings.ToLower(strings.TrimSpace(holder)), strings.ToLower(strings.TrimSpace(name))
	return holder != "" && (strings.Contains(name, holder) || len(name) >= 6 && strings.HasPrefix(holder, name))
}

// newRow builds a row from its date, amount and balance as printed.
func newRow(layout, day, amount, balance string) (r Row, err error) {
	if r.Date, err = date(layout, day); err != nil {
		return r, err
	}
	if r.Paise, err = paise(amount); err != nil {
		return r, err
	}
	r.balance, err = paise(balance)
	return r, err
}

// chain sets each row's direction from the running balance (not from a column), which also proves no row was lost or misread.
// A negative amount is a reversed debit, so it is a credit of its size.
func chain(rows []Row, opening int64) error {
	for i := range rows {
		r := &rows[i]
		switch {
		case opening-r.Paise == r.balance:
			r.Credit = false
		case opening+r.Paise == r.balance:
			r.Credit = true
		default:
			return fmt.Errorf("the balance does not add up at %s, amount %.2f: the file was not read correctly", r.Date.Format("02-01-2006"), float64(r.Paise)/100)
		}
		if r.Paise < 0 {
			r.Paise, r.Credit = -r.Paise, !r.Credit
		}
		opening = r.balance
	}
	return nil
}

func opening(re *regexp.Regexp, body string) (int64, error) {
	m := re.FindStringSubmatch(strings.ReplaceAll(body, "\r", ""))
	if m == nil {
		return 0, errors.New("no opening balance found")
	}
	return paise(m[1])
}

func parseHDFCApp(body, holder string) ([]Row, error) {
	open, err := opening(hdfcOpen, body)
	if err != nil {
		return nil, err
	}
	var rows []Row
	for _, l := range lines(body) {
		if strings.Contains(l, "STATEMENT SUMMARY") {
			break
		}
		if m := hdfcStart.FindStringSubmatch(l); m != nil {
			t := hdfcTail.FindStringSubmatch(m[2])
			if t == nil {
				return nil, fmt.Errorf("could not read the row dated %s", m[1])
			}
			r, err := newRow("02/01/06", m[1], t[3], t[4])
			if err != nil {
				return nil, err
			}
			r.Ref, r.Text = t[2], strings.TrimSpace(t[1])
			rows = append(rows, r)
		} else if c := hdfcCont.FindStringSubmatch(l); c != nil && len(rows) > 0 {
			rows[len(rows)-1].Text += c[1]
		}
	}
	return hdfcFinish(rows, open, holder)
}

// parseHDFCNet reads the net-banking PDF: a narration can wrap above or below the line with the amounts, and every page carries an
// address block (from "Page No" to the registered office line) that is skipped. Narration before the amounts wraps at a space,
// after them mid-word.
func parseHDFCNet(body, holder string) ([]Row, error) {
	open, err := opening(hdfcOpen, body)
	if err != nil {
		return nil, err
	}
	var rows []Row
	junk, have := false, false
	for _, l := range lines(body) {
		l = strings.TrimSpace(l)
		if strings.Contains(l, "STATEMENT SUMMARY") {
			break
		}
		switch {
		case strings.HasPrefix(l, "Page No"):
			junk = true
			continue
		case junk:
			junk = !strings.HasPrefix(l, "Registered Office Address")
			continue
		case l == "" || strings.HasPrefix(l, "Date ") && strings.Contains(l, "Narration"):
			continue
		}
		if m := hdfcNetStart.FindStringSubmatch(l); m != nil {
			if len(rows) > 0 && !have {
				return nil, fmt.Errorf("the row dated %s has no amount", rows[len(rows)-1].Date.Format("02-01-2006"))
			}
			d, err := date("02/01/06", m[1])
			if err != nil {
				return nil, err
			}
			rows, have, l = append(rows, Row{Date: d}), false, m[2]
		} else if len(rows) == 0 {
			continue
		}
		r := &rows[len(rows)-1]
		if t := hdfcTail.FindStringSubmatch(l); t != nil && !have {
			if r.Paise, err = paise(t[3]); err != nil {
				return nil, err
			}
			if r.balance, err = paise(t[4]); err != nil {
				return nil, err
			}
			r.Ref, have, l = t[2], true, t[1]
		} else if !have {
			l += " "
		}
		r.Text += l
	}
	if len(rows) > 0 && !have {
		return nil, fmt.Errorf("the row dated %s has no amount", rows[len(rows)-1].Date.Format("02-01-2006"))
	}
	return hdfcFinish(rows, open, holder)
}

func hdfcFinish(rows []Row, open int64, holder string) ([]Row, error) {
	if err := chain(rows, open); err != nil {
		return nil, err
	}
	for i := range rows {
		classifyHDFC(&rows[i], holder)
	}
	return rows, nil
}

func classifyHDFC(r *Row, holder string) {
	t := r.Text
	parts := strings.Split(t, "-")
	switch {
	case strings.HasPrefix(t, "UPI-"):
		r.Name = strings.TrimSpace(parts[1])
		r.UPI = strings.ToLower(upiRe.FindString(t))
		if m := refRe.FindString(t[len(t)/3:]); m != "" { // the 12-digit UPI ref, not a digit run inside a handle
			r.Ref = m
		}
	case strings.HasPrefix(t, "NWD-"), strings.HasPrefix(t, "ATW-"):
		r.Name = "ATM"
	case strings.HasPrefix(t, "POS "), strings.HasPrefix(t, "ME DC SI"), strings.HasPrefix(t, "CRV POS"):
		r.Name = strings.TrimLeft(t[strings.LastIndexAny(t, "X*")+1:], "0123456789* ")
	case strings.HasPrefix(t, "ACH D-"), strings.HasPrefix(t, "ACH C-"):
		r.Name = strings.TrimSpace(parts[1])
	case strings.HasPrefix(t, "INTEREST PAID"):
		r.Name = "HDFC Bank interest"
	}
	switch {
	case strings.HasPrefix(t, "NWD-"), strings.HasPrefix(t, "ATW-"):
		r.Type = "atm"
	case strings.HasPrefix(t, "UPI-") && isSelf(r.Name, holder):
		r.Type = "transfer"
	case r.Credit && (strings.Contains(t, "REFUND") || strings.HasPrefix(t, "CRV POS")):
		r.Type = "refund"
	case r.Credit:
		r.Type = "income"
	default:
		r.Type = "expense"
	}
}

func parseKotak(body, holder string) ([]Row, error) {
	open, err := opening(kotakOpen, body)
	if err != nil {
		return nil, err
	}
	skip := []string{"Savings Account", "# Date", "Statement Generated", "Account No", "Account Statement"}
	if h := strings.ToUpper(strings.TrimSpace(holder)); h != "" {
		skip = append(skip, h) // the page header repeats the holder's name
	}
	var rows []Row
	var narration []string // lines of the row being read; nil between rows
	var day string
scan:
	for _, l := range lines(body) {
		l = strings.TrimSpace(l)
		if strings.Contains(l, "Account Summary") {
			break
		}
		for _, s := range skip {
			if strings.HasPrefix(l, s) {
				continue scan
			}
		}
		if m := kotakStart.FindStringSubmatch(l); m != nil {
			day, narration, l = m[1], []string{}, m[2]
		} else if narration == nil {
			if l != "" && len(rows) > 0 { // a row's narration can spill onto the next page
				rows[len(rows)-1].Text += " " + l
			}
			continue
		}
		if t := kotakTail.FindStringSubmatch(l); t != nil {
			r, err := newRow("02 Jan 2006", day, t[3], t[4])
			if err != nil {
				return nil, err
			}
			r.Text = strings.Join(strings.Fields(strings.Join(append(narration, t[1], t[2]), " ")), " ")
			rows, narration = append(rows, r), nil
		} else if l != "" {
			narration = append(narration, l)
		}
	}
	if err := chain(rows, open); err != nil {
		return nil, err
	}
	for i := range rows {
		r := &rows[i]
		parts := strings.Split(r.Text, "/")
		if parts[0] == "UPI" && len(parts) > 1 {
			r.Name = strings.TrimSpace(parts[1])
			if strings.Contains(parts[1], "@") { // a bare VPA is the payee
				r.UPI = strings.ToLower(r.Name)
			}
		}
		r.Ref = refRe.FindString(r.Text)
		switch {
		case isSelf(r.Name, holder):
			r.Type = "transfer"
		case r.Credit:
			r.Type = "income"
		default:
			r.Type = "expense"
		}
	}
	return rows, nil
}

// parseUnion reads a Union Bank statement, oldest row first. It prints no opening balance, so the first row's amount is
// only checked through the row after it.
func parseUnion(body, holder string) ([]Row, error) {
	var rows []Row
	// Newer statements wrap a row: date and id, the remarks over a line or two, then amount and balance. Join them back into
	// one line; the remarks were cut mid-word, so their pieces join with no space.
	var joined []string
	part := ""
	for _, l := range lines(body) {
		l = strings.TrimSpace(l)
		switch {
		case unionRow.MatchString(l):
			joined, part = append(joined, l), ""
		case unionDay.MatchString(l):
			part = l + " "
		case part == "":
		case unionEnd.MatchString(l):
			joined, part = append(joined, strings.TrimSpace(part)+" "+l), ""
		default:
			part += l
		}
	}
	for _, l := range joined {
		m := unionRow.FindStringSubmatch(l)
		if m == nil {
			if unionStart.MatchString(l) {
				return nil, fmt.Errorf("could not read the row starting %.10s", l)
			}
			continue
		}
		r, err := newRow("02-01-2006", m[1], m[4], m[6])
		if err != nil {
			return nil, err
		}
		r.Text, r.Credit = m[3], m[5] == "Cr"
		if x := unionRemarks.FindStringSubmatch(r.Text); x != nil {
			r.Ref, r.Name, r.UPI = x[1], strings.TrimSpace(x[3]), strings.ToLower(strings.TrimSpace(x[4]))
			if !strings.Contains(r.UPI, "@") {
				r.UPI = ""
			}
			if x[2] == "REV" { // the payee slot holds the reversal id; the payee is whoever the same ref was paid to
				r.Type, r.Name = "refund", ""
				for _, o := range rows {
					if o.Ref == r.Ref && o.Name != "" {
						r.Name = o.Name
					}
				}
			}
		} else if strings.HasPrefix(r.Text, "eTXN/") {
			r.Name, r.Type = "emi", "emi"
		}
		rows = append(rows, r)
	}
	for i := 1; i < len(rows); i++ {
		d := rows[i].Paise
		if !rows[i].Credit {
			d = -d
		}
		if rows[i-1].balance+d != rows[i].balance {
			return nil, fmt.Errorf("the balance does not add up at %s: the file was not read correctly", rows[i].Date.Format("02-01-2006"))
		}
	}
	// A credit from a payee we also paid in the statement is a refund; other credits are income; own-name rows are transfers.
	paid := map[string]bool{}
	for _, r := range rows {
		if !r.Credit {
			paid[strings.ToLower(r.Name)] = true
		}
	}
	for i := range rows {
		r := &rows[i]
		switch {
		case r.Type != "":
		case isSelf(r.Name, holder):
			r.Type = "transfer"
		case r.Credit && paid[strings.ToLower(r.Name)]:
			r.Type = "refund"
		case r.Credit:
			r.Type = "income"
		default:
			r.Type = "expense"
		}
	}
	return rows, nil
}

// parseFederal reads a Federal Bank statement (pdftotext -raw). A row is a line of two dates, a time line, the narration over
// one to three lines, and "D|C amount balance" at the end of the last one. No opening balance is printed, so it is worked
// back from the first row's D/C mark; every later row is checked against the running balance and the mark.
func parseFederal(body, holder string) ([]Row, error) {
	var rows []Row
	var marks []bool // the statement's own D/C mark for each row, true for credit
	var cur *Row
	var text strings.Builder
	for _, l := range lines(body) {
		l = strings.TrimSpace(l)
		if m := fedStart.FindStringSubmatch(l); m != nil {
			if cur != nil {
				return nil, fmt.Errorf("the row dated %s has no amount", cur.Date.Format("02-01-2006"))
			}
			d, err := date("02-Jan-2006", m[1])
			if err != nil {
				return nil, err
			}
			cur = &Row{Date: d}
			text.Reset()
			continue
		}
		if cur == nil || l == "" || fedTime.MatchString(l) || strings.HasPrefix(l, "Page ") {
			continue
		}
		if t := fedTail.FindStringSubmatch(l); t != nil {
			var err error
			if cur.Paise, err = paise(t[3]); err != nil {
				return nil, err
			}
			if cur.balance, err = paise(t[4]); err != nil {
				return nil, err
			}
			text.WriteString(t[1])
			cur.Text = strings.TrimSpace(text.String())
			rows, marks, cur = append(rows, *cur), append(marks, t[2] == "C"), nil
			continue
		}
		text.WriteString(l) // narration wraps mid-token, so no space is added
	}
	if cur != nil {
		return nil, fmt.Errorf("the row dated %s has no amount", cur.Date.Format("02-01-2006"))
	}
	if len(rows) == 0 {
		return nil, errors.New("no transactions found")
	}
	open := rows[0].balance + rows[0].Paise
	if marks[0] {
		open = rows[0].balance - rows[0].Paise
	}
	if err := chain(rows, open); err != nil {
		return nil, err
	}
	for i, r := range rows {
		if r.Credit != marks[i] {
			return nil, fmt.Errorf("the debit/credit mark disagrees with the balance at %s: the file was not read correctly", r.Date.Format("02-01-2006"))
		}
	}
	for i := range rows {
		classifyFederal(&rows[i], holder)
	}
	return rows, nil
}

// parseFederalNet reads the net-banking statement, which has no D/C column: direction comes from the running balance.
func parseFederalNet(body, holder string) ([]Row, error) {
	open, err := opening(fedNetOpen, body)
	if err != nil {
		return nil, err
	}
	var rows []Row
	var cur *Row
	var text string
	for _, l := range lines(body) {
		l = strings.TrimSpace(l)
		if strings.HasPrefix(l, "GRAND TOTAL") {
			break
		}
		if m := fedNetStart.FindStringSubmatch(l); m != nil {
			if cur != nil {
				return nil, fmt.Errorf("the row dated %s has no amount", cur.Date.Format("02-01-2006"))
			}
			d, err := date("02-Jan-2006", strings.Title(strings.ToLower(m[1])))
			if err != nil {
				return nil, err
			}
			cur, text, l = &Row{Date: d}, "", m[2]
		} else if cur == nil || strings.HasPrefix(l, "Page ") || strings.HasPrefix(l, "The Federal Bank") || strings.HasPrefix(l, "Ph:") {
			continue
		}
		if t := fedNetTail.FindStringSubmatch(l); t != nil {
			if cur.Paise, err = paise(t[2]); err != nil {
				return nil, err
			}
			if cur.balance, err = paise(t[3]); err != nil {
				return nil, err
			}
			cur.Text = text + t[1]
			rows, cur = append(rows, *cur), nil
			continue
		}
		text += l // narration wraps mid-token, so no space is added
	}
	if cur != nil {
		return nil, fmt.Errorf("the row dated %s has no amount", cur.Date.Format("02-01-2006"))
	}
	if err := chain(rows, open); err != nil {
		return nil, err
	}
	for i := range rows {
		classifyFederal(&rows[i], holder)
	}
	return rows, nil
}

func classifyFederal(r *Row, holder string) {
	t := strings.ToUpper(r.Text)
	parts := strings.Split(r.Text, "/")
	if strings.HasPrefix(t, "UPI") && len(parts) > 2 {
		r.Ref, r.Name = parts[1], strings.TrimSpace(parts[2])
		if strings.Contains(r.Name, "@") { // a bare VPA is the payee
			r.UPI = strings.ToLower(r.Name)
		}
	}
	switch {
	case strings.HasPrefix(t, "IFN/") && len(parts) > 3: // FEDONE transfer: ref, then the note
		r.Name = strings.TrimSpace(parts[3])
	case strings.HasPrefix(t, "ACHDR/") && len(parts) > 1, strings.HasPrefix(t, "ACHCR/") && len(parts) > 1:
		r.Name = strings.TrimSpace(parts[1])
	case strings.HasPrefix(t, "CHRG/"):
		r.Name = "Federal Bank charges"
	}
	switch {
	case strings.HasPrefix(t, "ATM") || strings.HasPrefix(t, "CASH"):
		r.Name, r.Type = "ATM", "atm"
	case isSelf(r.Name, holder):
		r.Type = "transfer"
	case r.Credit && (strings.Contains(t, "REFUND") || strings.Contains(t, "REVERSAL")):
		r.Type = "refund"
	case r.Credit:
		r.Type = "income"
	default:
		r.Type = "expense"
	}
}
