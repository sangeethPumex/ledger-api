package planner

import (
	"bytes"
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/xuri/excelize/v2"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"

	"ledger-backend/internal/ist"
)

type sheet struct {
	name string
	rows [][]any // the first row is the header, except on Settings
}

func rupees(p int64) float64 { return float64(p) / 100 }

func day(t *time.Time) string {
	if t == nil || t.IsZero() {
		return ""
	}
	return t.In(ist.Loc).Format(time.DateOnly)
}

func yesNo(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}

// collect is every planner list as a table, with ids turned into names.
func (s store) collect(ctx context.Context) ([]sheet, error) {
	var settings Settings
	if err := s.db.Collection("settings").FindOne(ctx, bson.M{}).Decode(&settings); err != nil && !errors.Is(err, mongo.ErrNoDocuments) {
		return nil, err
	}
	var (
		cats     []Category
		expenses []Expense
		vendors  []Vendor
		todo     []Task
		shopping []ShoppingItem
		guests   []Guest
		hotels   []Hotel
		gifts    []Gift
		ideas    []Inspo
	)
	by := func(key string, dir int) bson.D { return bson.D{{Key: key, Value: dir}, {Key: "_id", Value: 1}} }
	for _, load := range []struct {
		coll string
		sort bson.D
		out  any
	}{
		{"categories", by("order", 1), &cats},
		{"expenses", by("date", -1), &expenses},
		{"vendors", by("name", 1), &vendors},
		{"tasks", by("order", 1), &todo},
		{"shopping", by("name", 1), &shopping},
		{"guests", by("name", 1), &guests},
		{"hotels", by("name", 1), &hotels},
		{"gifts", by("createdAt", -1), &gifts},
		{"inspo", by("createdAt", -1), &ideas},
	} {
		if err := s.all(ctx, load.coll, bson.M{}, load.sort, load.out); err != nil {
			return nil, err
		}
	}
	names := map[bson.ObjectID]string{}
	for _, c := range cats {
		names[c.ID] = c.Name
	}
	for _, v := range vendors {
		names[v.ID] = v.Name
	}
	for _, p := range s.people {
		names[p.ID] = p.Name
	}
	of := func(id *bson.ObjectID) string {
		if id == nil {
			return ""
		}
		return names[*id]
	}
	list := func(v []string) string { return strings.Join(v, ";") }
	table := func(name string, header ...any) *sheet { return &sheet{name, [][]any{header}} }

	w, rec := settings.Events.Wedding, settings.Events.Reception
	set := sheet{"Settings", [][]any{{"Couple", settings.CoupleNames}, {"Total budget (₹)", rupees(settings.TotalBudgetPaise)},
		{"Wedding date", day(w.Date)}, {"Wedding venue", w.Venue}, {"Reception date", day(rec.Date)}, {"Reception venue", rec.Venue}}}
	ca := table("Categories", "Name", "Budget (₹)")
	for _, c := range cats {
		ca.rows = append(ca.rows, []any{c.Name, rupees(c.BudgetPaise)})
	}
	ex := table("Expenses", "Item", "Category", "Event", "Vendor", "Estimated (₹)", "Actual (₹)", "Advance (₹)", "Paid (₹)", "Balance (₹)", "Received (₹)", "Status", "Paid by", "Mode", "Date", "Due date", "Notes")
	for _, e := range expenses {
		ex.rows = append(ex.rows, []any{e.Item, of(e.CategoryID), e.Event, of(e.VendorID), rupees(e.EstimatedPaise), rupees(e.ActualPaise),
			rupees(e.AdvancePaise), rupees(e.PaidPaise), rupees(e.balance()), rupees(e.ReceivedPaise), e.Status, of(e.PaidBy), e.PaymentMode, day(e.Date), day(e.DueDate), e.Notes})
	}
	ve := table("Vendors", "Name", "Category", "Events", "Contact", "Phone", "Email", "Status", "Rating", "Notes")
	for _, v := range vendors {
		ve.rows = append(ve.rows, []any{v.Name, of(v.CategoryID), list(v.Events), v.ContactName, v.Phone, v.Email, v.Status, v.Rating, v.Notes})
	}
	ta := table("Checklist", "Task", "Timeframe", "Events", "Due date", "Assignee", "Priority", "Done", "Notes")
	for _, t := range todo {
		ta.rows = append(ta.rows, []any{t.Title, t.Timeframe, list(t.Events), day(t.DueDate), of(t.AssigneeID), t.Priority, yesNo(t.Done), t.Notes})
	}
	sh := table("Shopping", "Item", "Category", "For", "Event", "Estimated (₹)", "Actual (₹)", "Store", "Link", "Status", "Notes")
	for _, i := range shopping {
		sh.rows = append(sh.rows, []any{i.Name, i.Category, i.ForWhom, i.Event, rupees(i.EstimatedPaise), rupees(i.ActualPaise), i.Store, i.Link, i.Status, i.Notes})
	}
	gu := table("Guests", "Name", "Side", "Group", "Phone", "Email", "Events", "RSVP wedding", "RSVP reception", "Adults", "Kids", "Food", "Needs stay", "Invitation sent", "Notes")
	for _, g := range guests {
		gu.rows = append(gu.rows, []any{g.Name, g.Side, g.Group, g.Phone, g.Email, list(g.Events), g.RSVP["wedding"], g.RSVP["reception"],
			g.Adults, g.Kids, g.Food, yesNo(g.NeedsAccommodation), yesNo(g.InvitationSent), g.Notes})
	}
	ho := table("Hotels", "Name", "Address", "Check-in", "Check-out", "Rooms", "Per night (₹)", "Total (₹)", "Advance (₹)", "Confirmation", "Contact")
	for _, h := range hotels {
		ho.rows = append(ho.rows, []any{h.Name, h.Address, day(h.CheckIn), day(h.CheckOut), max(h.RoomsBooked, int64(len(h.Rooms))),
			rupees(h.CostPerNightPaise), rupees(h.TotalPaise), rupees(h.AdvancePaise), h.ConfirmationNo, h.Contact})
	}
	gi := table("Gifts", "Giver", "Event", "Type", "Amount (₹)", "Description", "Received by", "Thank-you sent", "Notes")
	for _, g := range gifts {
		gi.rows = append(gi.rows, []any{g.GiverName, g.Event, g.Type, rupees(g.AmountPaise), g.Description, of(g.ReceivedBy), yesNo(g.ThankYouSent), g.Notes})
	}
	in := table("Inspiration", "Title", "URL", "Tags", "Event", "Favourite", "Notes")
	for _, i := range ideas {
		event := ""
		if i.Event != nil {
			event = *i.Event
		}
		in.rows = append(in.rows, []any{i.Title, i.URL, list(i.Tags), event, yesNo(i.Favourite), i.Notes})
	}
	return []sheet{set, *ca, *ex, *ve, *ta, *sh, *gu, *ho, *gi, *in}, nil
}

// csvCell stops a spreadsheet from running text someone typed as a formula. Phone numbers like +91 98… are left alone.
func csvCell(v any) string {
	s := fmt.Sprint(v)
	if _, ok := v.(string); !ok || s == "" || !strings.ContainsRune("=+-@\t\r", rune(s[0])) || strings.Trim(s, "+-() 0123456789") == "" {
		return s
	}
	return "'" + s
}

// writeCSV puts every sheet in one file, each under a "# name" line.
func writeCSV(w io.Writer, sheets []sheet) error {
	out := csv.NewWriter(w)
	out.UseCRLF = true
	for i, sh := range sheets {
		if i > 0 {
			_ = out.Write([]string{""})
		}
		_ = out.Write([]string{"# " + sh.name})
		for _, row := range sh.rows {
			cells := make([]string, len(row))
			for j, v := range row {
				cells[j] = csvCell(v)
			}
			_ = out.Write(cells)
		}
	}
	out.Flush()
	return out.Error()
}

func writeXLSX(w io.Writer, sheets []sheet) error {
	f := excelize.NewFile()
	defer f.Close()
	bold, err := f.NewStyle(&excelize.Style{Font: &excelize.Font{Bold: true}})
	if err != nil {
		return err
	}
	for i, sh := range sheets {
		if i == 0 {
			err = f.SetSheetName("Sheet1", sh.name)
		} else {
			_, err = f.NewSheet(sh.name)
		}
		if err != nil {
			return err
		}
		widths := []int{}
		for r, row := range sh.rows {
			if err := f.SetSheetRow(sh.name, fmt.Sprintf("A%d", r+1), &row); err != nil {
				return err
			}
			for c, v := range row {
				if c == len(widths) {
					widths = append(widths, 10)
				}
				widths[c] = min(48, max(widths[c], utf8.RuneCountInString(fmt.Sprint(v))+2))
			}
		}
		for c, width := range widths {
			col, err := excelize.ColumnNumberToName(c + 1)
			if err != nil {
				return err
			}
			if err := f.SetColWidth(sh.name, col, col, float64(width)); err != nil {
				return err
			}
		}
		if sh.name == "Settings" {
			continue
		}
		if err := errors.Join(f.SetRowStyle(sh.name, 1, 1, bold),
			f.SetPanes(sh.name, &excelize.Panes{Freeze: true, YSplit: 1, TopLeftCell: "A2", ActivePane: "bottomLeft"})); err != nil {
			return err
		}
	}
	return f.Write(w)
}

func (s store) export(w http.ResponseWriter, r *http.Request, _ Person) error {
	format := r.URL.Query().Get("format")
	if format == "" {
		format = "xlsx"
	}
	write, kind := writeXLSX, "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet"
	switch format {
	case "xlsx":
	case "csv":
		write, kind = writeCSV, "text/csv; charset=utf-8"
	default:
		return invalid("format must be xlsx or csv")
	}
	sheets, err := s.collect(r.Context())
	if err != nil {
		return err
	}
	var file bytes.Buffer // built first, so a failure is still an error reply
	if err := write(&file, sheets); err != nil {
		return err
	}
	w.Header().Set("Content-Type", kind)
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="wedding-data-%s.%s"`, time.Now().In(ist.Loc).Format(time.DateOnly), format))
	_, _ = w.Write(file.Bytes())
	return nil
}
