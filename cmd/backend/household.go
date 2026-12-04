package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"

	"ledger-backend/internal/httpx"
)

type member struct {
	name string
	api  http.Handler // that person's own API
}

type day struct {
	Date  string          `json:"date"`
	Paise int64           `json:"paise"`
	Top   json.RawMessage `json:"top,omitempty"`
}

type totals struct {
	Name             string `json:"name"`
	CashPaise        int64  `json:"cashPaise"`
	InvestmentsPaise int64  `json:"investmentsPaise"`
	Days             []day  `json:"days"`
	Failed           bool   `json:"failed,omitempty"`
}

// household is each person's cash, investments and last spending days. Only these figures cross between people, never transactions.
func household(members func() []member) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		people := []totals{}
		for _, m := range members() {
			get := func(path string, v any) bool {
				req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, path, nil)
				if err != nil {
					return false
				}
				rec := httptest.NewRecorder()
				m.api.ServeHTTP(rec, req)
				return rec.Code == http.StatusOK && json.Unmarshal(rec.Body.Bytes(), v) == nil
			}
			var dash struct {
				Position struct {
					CashPaise    int64 `json:"cashPaise"`
					CurrentPaise int64 `json:"currentPaise"`
				} `json:"position"`
			}
			var days []day
			t := totals{Name: m.name, Days: []day{}}
			if get("/dashboard?period=month", &dash) && get("/dashboard/daily", &days) {
				t.CashPaise, t.InvestmentsPaise = dash.Position.CashPaise, dash.Position.CurrentPaise
				for _, d := range days {
					if d.Paise > 0 {
						t.Days = append(t.Days, d)
					}
				}
				t.Days = t.Days[max(0, len(t.Days)-14):]
			} else {
				t.Failed = true // one person's trouble must not hide the other's numbers
			}
			people = append(people, t)
		}
		httpx.WriteJSON(w, 200, map[string]any{"people": people})
	}
}
