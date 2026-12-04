// Package planner is the shared wedding planner: one set of data for everyone who can sign in.
package planner

import (
	"cmp"
	"errors"
	"net/http"
	"slices"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"

	"ledger-backend/internal/httpx"
	"ledger-backend/internal/ist"
)

type guestStats struct {
	Invited            int   `json:"invited"`
	Yes                int   `json:"yes"`
	No                 int   `json:"no"`
	Maybe              int   `json:"maybe"`
	Pending            int   `json:"pending"`
	HeadcountConfirmed int64 `json:"headcountConfirmed"`
	HeadcountInvited   int64 `json:"headcountInvited"`
}

type hotel struct {
	RoomsBooked int `bson:"roomsBooked"`
	Rooms       []struct {
		GuestIDs []bson.ObjectID `bson:"guestIds"`
	} `bson:"rooms"`
}

type spend struct {
	ActualPaise int64 `json:"actualPaise"`
	PaidPaise   int64 `json:"paidPaise"`
}

type categorySpend struct {
	CategoryID     bson.ObjectID `json:"categoryId"`
	Name           string        `json:"name"`
	BudgetPaise    int64         `json:"budgetPaise"`
	ActualPaise    int64         `json:"actualPaise"`
	PaidPaise      int64         `json:"paidPaise"`
	EstimatedPaise int64         `json:"estimatedPaise"`
}

type payment struct {
	ID          bson.ObjectID `json:"id"`
	Title       string        `json:"title"`
	VendorName  *string       `json:"vendorName"`
	AmountPaise int64         `json:"amountPaise"`
	DueDate     time.Time     `json:"dueDate"`
	Overdue     bool          `json:"overdue"`
}

type payer struct {
	UserID    bson.ObjectID `json:"userId"`
	Name      string        `json:"name"`
	PaidPaise int64         `json:"paidPaise"`
}

type nextTask struct {
	ID        bson.ObjectID `json:"id"`
	Title     string        `json:"title"`
	DueDate   *time.Time    `json:"dueDate"`
	Timeframe string        `json:"timeframe"`
}

// dashboard is one summary across every planner collection.
// ponytail: loads every row and sums here; a wedding is small. Aggregate in Mongo if it ever is not.
func (s store) dashboard(w http.ResponseWriter, r *http.Request, _ Person) error {
	ctx := r.Context()
	var settings Settings
	if err := s.db.Collection("settings").FindOne(ctx, bson.M{}).Decode(&settings); err != nil && !errors.Is(err, mongo.ErrNoDocuments) {
		return err
	}
	var (
		cats     []Category
		expenses []Expense
		vendors  []Vendor
		todo     []Task
		guests   []Guest
		hotels   []hotel
		shopping []ShoppingItem
		gifts    []Gift
	)
	byOrder := bson.D{{Key: "order", Value: 1}, {Key: "name", Value: 1}}
	for _, load := range []struct {
		coll string
		sort bson.D
		out  any
	}{
		{"categories", byOrder, &cats},
		{"expenses", bson.D{{Key: "dueDate", Value: 1}, {Key: "_id", Value: 1}}, &expenses},
		{"vendors", bson.D{}, &vendors},
		{"tasks", bson.D{{Key: "order", Value: 1}, {Key: "_id", Value: 1}}, &todo},
		{"guests", bson.D{}, &guests},
		{"hotels", bson.D{}, &hotels},
		{"shopping", bson.D{}, &shopping},
		{"gifts", bson.D{}, &gifts},
	} {
		if err := s.all(ctx, load.coll, bson.M{}, load.sort, load.out); err != nil {
			return err
		}
	}

	vendorNames := map[bson.ObjectID]string{}
	for _, v := range vendors {
		vendorNames[v.ID] = v.Name
	}
	perCategory := make([]categorySpend, len(cats))
	catAt := map[bson.ObjectID]*categorySpend{}
	for i, c := range cats {
		perCategory[i] = categorySpend{CategoryID: c.ID, Name: c.Name, BudgetPaise: c.BudgetPaise}
		catAt[c.ID] = &perCategory[i]
	}

	now := time.Now()
	week := ist.Midnight(now).AddDate(0, 0, 8) // today and the next seven days
	events := map[string]*spend{"wedding": {}, "reception": {}, "both": {}}
	paidBy := map[bson.ObjectID]int64{}
	due := []payment{}
	var spent, committed, dueWeek int64
	overdue := 0
	for _, e := range expenses {
		spent += e.PaidPaise - e.ReceivedPaise // paybacks from splits offset what was spent
		if e.Status == "booked" || e.Status == "partially_paid" {
			committed += max(0, e.ActualPaise-e.PaidPaise)
		}
		if e.CategoryID != nil && catAt[*e.CategoryID] != nil {
			c := catAt[*e.CategoryID]
			c.ActualPaise += e.ActualPaise
			c.PaidPaise += e.PaidPaise
			c.EstimatedPaise += e.EstimatedPaise
		}
		if ev := events[e.Event]; ev != nil {
			ev.ActualPaise += e.ActualPaise
			ev.PaidPaise += e.PaidPaise
		}
		if e.PaidBy != nil && e.PaidPaise > 0 {
			paidBy[*e.PaidBy] += e.PaidPaise
		}
		if e.DueDate == nil || e.balance() == 0 {
			continue
		}
		late := e.DueDate.Before(now)
		if late {
			overdue++
		}
		if e.DueDate.Before(week) {
			dueWeek += e.balance()
		}
		if len(due) < 5 {
			p := payment{ID: e.ID, Title: e.Item, AmountPaise: e.balance(), DueDate: *e.DueDate, Overdue: late}
			if e.VendorID != nil {
				if n, ok := vendorNames[*e.VendorID]; ok {
					p.VendorName = &n
				}
			}
			due = append(due, p)
		}
	}

	who := []payer{}
	for id, paid := range paidBy {
		p := payer{UserID: id, Name: "Unknown", PaidPaise: paid}
		if i := slices.IndexFunc(s.people, func(u Person) bool { return u.ID == id }); i >= 0 {
			p.Name = s.people[i].Name
		}
		who = append(who, p)
	}
	slices.SortFunc(who, func(a, b payer) int {
		return cmp.Or(cmp.Compare(b.PaidPaise, a.PaidPaise), cmp.Compare(a.UserID.Hex(), b.UserID.Hex()))
	})

	done := 0
	open := []nextTask{}
	for _, t := range todo {
		if t.Done {
			done++
		} else {
			open = append(open, nextTask{t.ID, t.Title, t.DueDate, t.Timeframe})
		}
	}
	slices.SortStableFunc(open, func(a, b nextTask) int { // soonest first, undated last
		if a.DueDate == nil || b.DueDate == nil {
			return cmp.Compare(count(a.DueDate == nil), count(b.DueDate == nil))
		}
		return a.DueDate.Compare(*b.DueDate)
	})

	stats := map[string]*guestStats{"wedding": {}, "reception": {}}
	for _, g := range guests {
		for ev, st := range stats {
			if !slices.Contains(g.Events, ev) {
				continue
			}
			heads := g.Adults + g.Kids
			st.Invited++
			st.HeadcountInvited += heads
			switch g.RSVP[ev] {
			case "yes":
				st.Yes++
				st.HeadcountConfirmed += heads
			case "no":
				st.No++
			case "maybe":
				st.Maybe++
			default:
				st.Pending++
			}
		}
	}

	assigned := map[bson.ObjectID]bool{}
	rooms := 0
	for _, h := range hotels {
		rooms += max(h.RoomsBooked, len(h.Rooms))
		for _, room := range h.Rooms {
			for _, id := range room.GuestIDs {
				assigned[id] = true
			}
		}
	}
	needing, unassigned := 0, 0
	for _, g := range guests {
		if g.NeedsAccommodation {
			needing++
			unassigned += count(!assigned[g.ID])
		}
	}

	bought := 0
	var remainingPaise, cash int64
	for _, i := range shopping {
		if i.Status == "bought" {
			bought++
		} else {
			remainingPaise += i.EstimatedPaise
		}
	}
	for _, g := range gifts {
		if g.Type == "cash" {
			cash += g.AmountPaise
		}
	}

	httpx.WriteJSON(w, 200, map[string]any{
		"couple": map[string]any{"names": settings.CoupleNames, "wedding": settings.Events.Wedding, "reception": settings.Events.Reception},
		"budget": map[string]int64{"totalPaise": settings.TotalBudgetPaise, "spentPaise": spent, "committedPaise": committed,
			"remainingPaise": settings.TotalBudgetPaise - spent - committed},
		"categories":       perCategory,
		"eventSpend":       events,
		"upcomingPayments": map[string]any{"overdueCount": overdue, "dueWeekPaise": dueWeek, "items": due},
		"checklist":        map[string]any{"total": len(todo), "done": done, "next": open[:min(3, len(open))]},
		"guests":           map[string]any{"total": len(guests), "wedding": stats["wedding"], "reception": stats["reception"]},
		"hotels": map[string]int{"hotels": len(hotels), "roomsBooked": rooms, "guestsAssigned": len(assigned),
			"guestsNeedingRooms": needing, "unassignedGuests": unassigned},
		"shopping": map[string]any{"bought": bought, "remaining": len(shopping) - bought, "remainingEstimatedPaise": remainingPaise},
		"gifts":    map[string]any{"count": len(gifts), "cashTotalPaise": cash},
		"whoPaid":  who,
	})
	return nil
}

func count(b bool) int {
	if b {
		return 1
	}
	return 0
}
