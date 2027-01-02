package dashboard

import (
	"testing"
	"time"

	"ledger-backend/internal/ist"
)

func TestFillMonths(t *testing.T) {
	// 31 March: counting months back from a long month must not skip February.
	now := time.Date(2027, time.March, 31, 23, 0, 0, 0, ist.Loc)
	got := fillMonths([]Month{{Month: "2027-02", Income: 100, Spent: 40}, {Month: "2025-01", Income: 9}}, now)
	if len(got) != 12 || got[0].Month != "2026-04" || got[11].Month != "2027-03" {
		t.Fatalf("months: %+v", got)
	}
	if got[10] != (Month{Month: "2027-02", Income: 100, Spent: 40}) || got[11].Income != 0 {
		t.Errorf("figures: %+v %+v", got[10], got[11])
	}
}
