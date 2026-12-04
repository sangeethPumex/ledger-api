package planner

import (
	"context"
	"encoding/json"
	"testing"

	"ledger-backend/internal/db/dbtest"
)

func TestDashboard(t *testing.T) {
	d := dbtest.New(t)
	ctx := context.Background()
	wipe := `TRUNCATE planner.people, planner.settings, planner.categories, planner.vendors, planner.expenses, planner.tasks,
		planner.guests, planner.hotels, planner.hotel_rooms, planner.shopping_items, planner.gifts`
	exec := func(sql string) {
		t.Helper()
		if _, err := d.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	type stats struct{ Invited, Yes, Pending, HeadcountConfirmed, HeadcountInvited int }
	var got struct {
		Budget           struct{ TotalPaise, SpentPaise, CommittedPaise, RemainingPaise int }
		Categories       []struct{ ActualPaise int }
		EventSpend       map[string]struct{ ActualPaise int }
		UpcomingPayments struct {
			OverdueCount, DueWeekPaise int
			Items                      []struct {
				VendorName  string
				AmountPaise int
			}
		}
		Checklist struct {
			Total, Done int
			Next        []struct{ Title string }
		}
		Guests struct {
			Total              int
			Wedding, Reception stats
		}
		Hotels   struct{ RoomsBooked, GuestsAssigned, UnassignedGuests int }
		Shopping struct{ Bought, Remaining, RemainingEstimatedPaise int }
		Gifts    struct{ Count, CashTotalPaise int }
		WhoPaid  []struct {
			Name      string
			PaidPaise int
		}
	}
	load := func() {
		t.Helper()
		raw, err := Dashboard(ctx, d)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatal(err)
		}
	}

	exec(wipe)
	t.Cleanup(func() { exec(wipe) })
	load() // an empty planner still answers, with lists rather than nulls
	if got.Categories == nil || got.WhoPaid == nil || got.Checklist.Next == nil || len(got.EventSpend) != 3 || got.Guests.Wedding.Invited != 0 {
		t.Fatalf("empty: %+v", got)
	}

	id := func(c string) string { return "'00000000000000000000000" + c + "'" }
	exec(`INSERT INTO planner.settings (total_budget_paise) VALUES (100000)`)
	exec(`INSERT INTO planner.people (id, name, side) VALUES (` + id("1") + `, 'Asha', 'bride')`)
	exec(`INSERT INTO planner.categories (id, name) VALUES (` + id("2") + `, 'Venue')`)
	exec(`INSERT INTO planner.vendors (id, name) VALUES (` + id("3") + `, 'Hall')`)
	exec(`INSERT INTO planner.expenses (id, item, category_id, vendor_id, actual_paise, paid_paise, status, paid_by, due_date) VALUES
		(` + id("4") + `, 'hall', ` + id("2") + `, ` + id("3") + `, 50000, 20000, 'partially_paid', ` + id("1") + `, now() - interval '1 day')`)
	exec(`INSERT INTO planner.expenses (id, item, estimated_paise, due_date) VALUES (` + id("5") + `, 'later', 7000, now() + interval '30 days')`)
	exec(`INSERT INTO planner.expenses (id, item, kind, received_paise) VALUES (` + id("6") + `, 'payback', 'incoming', 5000)`)
	exec(`INSERT INTO planner.tasks (id, title, done, due_date) VALUES (` + id("7") + `, 'undated', false, NULL),
		(` + id("8") + `, 'dated', false, now()), (` + id("9") + `, 'finished', true, NULL)`)
	exec(`INSERT INTO planner.guests (id, name, events, rsvp_wedding, adults, kids, needs_accommodation) VALUES
		(` + id("a") + `, 'g1', '{wedding,reception}', 'yes', 2, 1, true), (` + id("b") + `, 'g2', '{wedding}', 'pending', 1, 0, true)`)
	exec(`INSERT INTO planner.hotels (id, name, rooms_booked) VALUES (` + id("c") + `, 'Inn', 3)`)
	exec(`INSERT INTO planner.hotel_rooms (id, hotel_id, guest_ids) VALUES (` + id("d") + `, ` + id("c") + `, ARRAY[` + id("a") + `])`)
	exec(`INSERT INTO planner.shopping_items (id, name, status, estimated_paise) VALUES (` + id("e") + `, 'saree', 'to_buy', 900), (` + id("f") + `, 'ring', 'bought', 100)`)
	exec(`INSERT INTO planner.gifts (id, type, amount_paise) VALUES (` + id("0") + `, 'cash', 1100)`)
	load()

	check := func(name string, ok bool) {
		t.Helper()
		if !ok {
			t.Errorf("%s: %+v", name, got)
		}
	}
	b := got.Budget
	check("budget", b.TotalPaise == 100000 && b.SpentPaise == 15000 && b.CommittedPaise == 30000 && b.RemainingPaise == 55000)
	check("categories", len(got.Categories) == 1 && got.Categories[0].ActualPaise == 50000)
	check("event spend", got.EventSpend["wedding"].ActualPaise == 50000 && got.EventSpend["both"].ActualPaise == 0)
	u := got.UpcomingPayments
	check("payments", u.OverdueCount == 1 && u.DueWeekPaise == 30000 && len(u.Items) == 2 && u.Items[0].VendorName == "Hall" && u.Items[0].AmountPaise == 30000)
	check("checklist", got.Checklist.Total == 3 && got.Checklist.Done == 1 && len(got.Checklist.Next) == 2 && got.Checklist.Next[0].Title == "dated")
	check("guests", got.Guests.Total == 2 && got.Guests.Wedding == stats{2, 1, 1, 3, 4} && got.Guests.Reception == stats{1, 0, 1, 0, 3})
	check("hotels", got.Hotels.RoomsBooked == 3 && got.Hotels.GuestsAssigned == 1 && got.Hotels.UnassignedGuests == 1)
	check("shopping", got.Shopping.Bought == 1 && got.Shopping.Remaining == 1 && got.Shopping.RemainingEstimatedPaise == 900)
	check("gifts", got.Gifts.Count == 1 && got.Gifts.CashTotalPaise == 1100)
	check("who paid", len(got.WhoPaid) == 1 && got.WhoPaid[0].Name == "Asha" && got.WhoPaid[0].PaidPaise == 20000)
}
