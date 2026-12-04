package planner

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

// Due is an expense with money still owing. Date is nil when none was set.
type Due struct {
	ID    string     `json:"id"`
	Title string     `json:"title"`
	Paise int64      `json:"paise"`
	Date  *time.Time `json:"date"`
}

type Overrun struct {
	Name          string `json:"name"`
	BudgetPaise   int64  `json:"budgetPaise"`
	ForecastPaise int64  `json:"forecastPaise"`
}

type Share struct {
	Name  string `json:"name"`
	Paise int64  `json:"paise"`
}

// Money is the wedding as a set of figures, for planning it against people's own finances.
type Money struct {
	WeddingDate   *time.Time `json:"-"`
	ReceptionDate *time.Time `json:"-"`

	BudgetPaise        int64     `json:"budgetPaise"`
	FamilyPaise        int64     `json:"familyPaise"` // still expected from family
	PaidPaise          int64     `json:"paidPaise"`   // net of paybacks received
	BookedUnpaidPaise  int64     `json:"bookedUnpaidPaise"`
	PlannedUnpaidPaise int64     `json:"plannedUnpaidPaise"`
	ForecastPaise      int64     `json:"forecastPaise"` // paid plus everything still owing
	Dues               []Due     `json:"-"`
	Overruns           []Overrun `json:"overruns"`
	PaidBy             []Share   `json:"paidBy"`
	SplitOwedPaise     int64     `json:"splitOwedPaise"` // paybacks still to come in
	CashGiftsPaise     int64     `json:"cashGiftsPaise"`
	ShoppingPaise      int64     `json:"shoppingPaise"` // to buy, not yet an expense

	ConfirmedHeads    int64 `json:"confirmedHeads"`
	EstimatedPaise    int64 `json:"estimatedPaise"` // over expenses that have both figures
	ActualPaise       int64 `json:"actualPaise"`
	UndatedCount      int   `json:"undatedCount"`
	UndatedPaise      int64 `json:"undatedPaise"`
	Rooms             int64 `json:"rooms"`
	GuestsNeedingRoom int   `json:"guestsNeedingRoom"`
	GuestsUnassigned  int   `json:"guestsUnassigned"`
}

type moneyRows struct {
	settings Settings
	cats     []Category
	expenses []Expense
	guests   []Guest
	hotels   []Hotel
	shopping []ShoppingItem
	gifts    []Gift
	splits   []Split
}

// Finance reads the wedding and works out its figures. people names who paid.
func Finance(ctx context.Context, mdb *mongo.Database, people []Person) (Money, error) {
	s := store{db: mdb}
	var r moneyRows
	if err := mdb.Collection("settings").FindOne(ctx, bson.M{}).Decode(&r.settings); err != nil && !errors.Is(err, mongo.ErrNoDocuments) {
		return Money{}, err
	}
	for _, load := range []struct {
		coll string
		out  any
	}{{"categories", &r.cats}, {"expenses", &r.expenses}, {"guests", &r.guests}, {"hotels", &r.hotels},
		{"shopping", &r.shopping}, {"gifts", &r.gifts}, {"splits", &r.splits}} {
		if err := s.all(ctx, load.coll, bson.M{}, bson.D{{Key: "_id", Value: 1}}, load.out); err != nil {
			return Money{}, err
		}
	}
	return figures(r, people), nil
}

func figures(r moneyRows, people []Person) Money {
	m := Money{WeddingDate: r.settings.Events.Wedding.Date, ReceptionDate: r.settings.Events.Reception.Date,
		BudgetPaise: r.settings.TotalBudgetPaise, FamilyPaise: r.settings.FamilyContributionPaise,
		Dues: []Due{}, Overruns: []Overrun{}, PaidBy: []Share{}}
	byCategory, paidBy := map[bson.ObjectID]int64{}, map[string]int64{}
	for _, e := range r.expenses {
		if e.Kind == "incoming" {
			m.PaidPaise -= e.ReceivedPaise
			continue
		}
		owing := e.balance()
		m.PaidPaise += e.PaidPaise
		if e.Status == "booked" || e.Status == "partially_paid" {
			m.BookedUnpaidPaise += owing
		} else {
			m.PlannedUnpaidPaise += owing
		}
		if e.CategoryID != nil {
			byCategory[*e.CategoryID] += max(e.total(), e.PaidPaise)
		}
		if e.PaidPaise > 0 {
			who := "Not recorded"
			if e.PaidBy != nil {
				if i := slices.IndexFunc(people, func(p Person) bool { return p.ID == *e.PaidBy }); i >= 0 {
					who = people[i].Name
				}
			}
			paidBy[who] += e.PaidPaise
		}
		if e.EstimatedPaise > 0 && e.ActualPaise > 0 {
			m.EstimatedPaise += e.EstimatedPaise
			m.ActualPaise += e.ActualPaise
		}
		if owing > 0 {
			m.Dues = append(m.Dues, Due{e.ID.Hex(), e.Item, owing, e.DueDate})
			if e.DueDate == nil {
				m.UndatedCount++
				m.UndatedPaise += owing
			}
		}
	}
	m.ForecastPaise = m.PaidPaise + m.BookedUnpaidPaise + m.PlannedUnpaidPaise
	for _, c := range r.cats {
		if c.BudgetPaise > 0 && byCategory[c.ID] > c.BudgetPaise {
			m.Overruns = append(m.Overruns, Overrun{c.Name, c.BudgetPaise, byCategory[c.ID]})
		}
	}
	slices.SortStableFunc(m.Overruns, func(a, b Overrun) int {
		return cmp.Compare(b.ForecastPaise-b.BudgetPaise, a.ForecastPaise-a.BudgetPaise)
	})
	for name, paise := range paidBy {
		m.PaidBy = append(m.PaidBy, Share{name, paise})
	}
	slices.SortFunc(m.PaidBy, func(a, b Share) int { return cmp.Or(cmp.Compare(b.Paise, a.Paise), cmp.Compare(a.Name, b.Name)) })
	for _, sp := range r.splits {
		for _, b := range balances(sp.Items, sp.Repayments) {
			m.SplitOwedPaise += b.OutstandingPaise
		}
	}
	for _, g := range r.gifts {
		if g.Type == "cash" {
			m.CashGiftsPaise += g.AmountPaise
		}
	}
	for _, i := range r.shopping {
		if i.Status != "bought" && i.ExpenseID == nil {
			m.ShoppingPaise += i.EstimatedPaise
		}
	}
	assigned := map[bson.ObjectID]bool{}
	for _, h := range r.hotels {
		m.Rooms += max(h.RoomsBooked, int64(len(h.Rooms)))
		for _, room := range h.Rooms {
			for _, id := range room.GuestIDs {
				assigned[id] = true
			}
		}
	}
	for _, g := range r.guests {
		if slices.ContainsFunc(g.Events, func(e string) bool { return g.RSVP[e] == "yes" }) {
			m.ConfirmedHeads += g.Adults + g.Kids
		}
		if g.NeedsAccommodation {
			m.GuestsNeedingRoom++
			m.GuestsUnassigned += count(!assigned[g.ID])
		}
	}
	return m
}
