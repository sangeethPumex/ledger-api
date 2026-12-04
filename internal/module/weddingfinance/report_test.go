package weddingfinance

import (
	"testing"
	"time"

	"ledger-backend/internal/ist"
	"ledger-backend/internal/module/copilot"
	"ledger-backend/internal/module/planner"
)

func TestBuild(t *testing.T) {
	now := time.Date(2026, 1, 1, 10, 0, 0, 0, ist.Loc)
	on := func(off int) *time.Time { d := ist.Midnight(now).AddDate(0, 0, off); return &d }
	w := planner.Money{WeddingDate: on(61), BookedUnpaidPaise: 8000, PlannedUnpaidPaise: 2000, FamilyPaise: 5000, ForecastPaise: 20000,
		ConfirmedHeads: 4, CashGiftsPaise: 5000, EstimatedPaise: 100, ActualPaise: 120,
		Dues: []planner.Due{{Title: "late", Paise: 2000, Date: on(-3)}, {Title: "hall", Paise: 6000, Date: on(10)}, {Title: "undated", Paise: 2000}}}
	r := Build(w, []Member{
		{Name: "A", Me: true, NetWorthPaise: 50000, DebtFundsPaise: 3000, StocksPaise: 9000, Outlook: copilot.Outlook{CashPaise: 4000, BufferPaise: 500, PaceDailyPaise: 10, BurnDailyPaise: 20,
			Events: []copilot.Event{{Offset: 5, Date: "2026-01-06", Name: "Car loan", Paise: -1000, Kind: "emi"}, {Offset: 30, Date: "2026-01-31", Name: "Salary", Paise: 3000, Kind: "salary"},
				{Offset: 31, Date: "2026-02-01", Name: "Fund", Paise: -100, Kind: "sip"}, {Offset: 120, Date: "2026-05-01", Name: "Far", Paise: -9999, Kind: "mandate"}}}},
		{Name: "B", Outlook: copilot.Outlook{CashPaise: 1000, Events: []copilot.Event{{Offset: 6, Date: "2026-01-07", Name: "Secret", Paise: -200, Kind: "mandate"}}}},
		{Name: "C", Failed: true, Outlook: copilot.Outlook{CashPaise: 999999}},
	}, now)
	check := func(name string, got, want int64) {
		t.Helper()
		if got != want {
			t.Errorf("%s: %d, want %d", name, got, want)
		}
	}
	check("unpaid", r.UnpaidPaise, 10000)
	check("to pay", r.ToPayPaise, 5000)
	check("cash", r.CashPaise, 5000)
	check("bills", r.BillsPaise, 1200)
	check("gap", r.GapPaise, 5000-5000-1200-500)
	check("save", r.SavePerMonthPaise, 848) // 1700 over 61 days
	check("runway", r.RunwayAfterDays, 0)
	check("net worth after", r.NetWorthAfterPaise, 45000)
	check("per guest", r.CostPerGuestPaise, 5000)
	check("gifts", r.GiftRecoveryPct, 25)
	check("accuracy", r.EstimateAccuracyPct, 120)
	check("days", int64(len(r.Forecast)), 62)
	// Half of each due is the family's: 1000 overdue today, 3000 on day 10, 1000 on the day.
	check("day 0", r.Forecast[0].Paise, 4000)
	check("day 10", r.Forecast[10].Paise, 4000-100-1000-200-3000)
	end := int64(5000 - 610 - 1000 - 200 - 100 + 3000 - 1000 - 3000 - 1000)
	check("last", r.Forecast[61].Paise, end)
	// Just before salary on day 30.
	check("lowest", r.Lowest.Paise, 5000-290-1000-200-1000-3000)
	if r.Lowest.Date != "2026-01-30" || r.EventDate != "2026-03-03" || len(r.Missing) != 1 {
		t.Error(r.Lowest, r.EventDate, r.Missing)
	}
	if len(r.Calendar) != 4 || !r.Calendar[0].Overdue || r.Calendar[1].Title != "Car loan" || r.Calendar[2].Title != "B · Bill" {
		t.Errorf("calendar: %+v", r.Calendar)
	}
	// Cash above buffer 4500, then debt funds, then stocks; 6200 is needed.
	if len(r.Ladder) != 3 || !r.Ladder[1].Needed || r.Ladder[2].Needed || r.Ladder[2].CumulativePaise != 4500+3000+9000 {
		t.Errorf("ladder: %+v", r.Ladder)
	}
	if empty := Build(planner.Money{}, nil, now); len(empty.Forecast) != 91 || empty.SavePerMonthPaise != 0 || empty.EventDate != "" {
		t.Error("empty", len(empty.Forecast))
	}
}
