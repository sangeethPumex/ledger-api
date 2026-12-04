package copilot

import (
	"context"
	"log"
	"net/http"
	"strconv"
	"time"

	"ledger-backend/internal/httpx"
	"ledger-backend/internal/ist"
)

// Outlook is what a longer plan needs from one person: the money now, the usual day and every known movement ahead.
type Outlook struct {
	CashPaise      int64   `json:"cashPaise"`
	BufferPaise    int64   `json:"bufferPaise"`
	PaceDailyPaise int64   `json:"paceDailyPaise"`
	BurnDailyPaise int64   `json:"burnDailyPaise"` // a day with no salary coming in
	Events         []Event `json:"events"`
}

// WeddingSpend is the wedding's share of spending per IST day in [from, to).
type WeddingSpend func(ctx context.Context, from, to time.Time) (map[string]int64, error)

// UseWeddingSpend keeps wedding payments out of the usual day's spending.
func (s *Service) UseWeddingSpend(f WeddingSpend) { s.wedding = f }

// dropWedding takes linked wedding payments out of the finished days and out of today. Cash is untouched: that money has left.
func (st *State) dropWedding(byDay map[string]int64) {
	for i := range st.Days {
		st.Days[i].Spent = max(st.Days[i].Spent-byDay[st.Days[i].Date], 0)
	}
	st.TodaySpent = max(st.TodaySpent-byDay[st.today().Format("2006-01-02")], 0)
	st.TodayCard = min(st.TodayCard, st.TodaySpent)
}

func (s *Service) excludeWedding(ctx context.Context, st *State) {
	if s.wedding == nil {
		return
	}
	today := ist.Midnight(st.Now)
	byDay, err := s.wedding(ctx, today.AddDate(0, 0, -historyDays), today.AddDate(0, 0, 1))
	if err != nil {
		log.Printf("copilot: wedding spend: %v", err) // the numbers still work, only more cautious
		return
	}
	st.dropWedding(byDay)
}

// Outlook serves the next `days` (1 to 365) of this user's money.
func (c *Controller) Outlook(w http.ResponseWriter, r *http.Request) {
	days, err := strconv.Atoi(r.URL.Query().Get("days"))
	if err != nil || days < 1 || days > 365 {
		httpx.Err(w, 400, "days must be 1 to 365")
		return
	}
	st, err := c.svc.State(r.Context(), time.Now())
	if err != nil {
		log.Printf("copilot: outlook: %v", err)
		httpx.Err(w, 500, "could not compute your numbers")
		return
	}
	events := st.Events(days)
	if events == nil {
		events = []Event{}
	}
	httpx.WriteJSON(w, 200, Outlook{CashPaise: st.Cash, BufferPaise: st.Buffer, PaceDailyPaise: st.PaceDaily(), BurnDailyPaise: int64(st.BurnDaily()), Events: events})
}
