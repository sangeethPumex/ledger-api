package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"time"

	"go.mongodb.org/mongo-driver/v2/mongo"

	"ledger-backend/internal/httpx"
	"ledger-backend/internal/module/planner"
	"ledger-backend/internal/module/weddingfinance"
)

// read asks one person's own API.
func (m member) read(ctx context.Context, path string, v any) bool {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, path, nil)
	if err != nil {
		return false
	}
	rec := httptest.NewRecorder()
	m.api.ServeHTTP(rec, req)
	return rec.Code == http.StatusOK && json.Unmarshal(rec.Body.Bytes(), v) == nil
}

// money gathers what the wedding report needs from one person.
func (m member) money(ctx context.Context, days int) weddingfinance.Member {
	out := weddingfinance.Member{Name: m.name}
	var dash struct {
		Position struct {
			NetWorthPaise int64 `json:"netWorthPaise"`
			Allocation    []struct {
				Name  string `json:"name"`
				Paise int64  `json:"paise"`
			} `json:"allocation"`
		} `json:"position"`
		Cashflow struct {
			WeddingPaise int64 `json:"weddingPaise"`
		} `json:"cashflow"`
	}
	var funds struct {
		Summary struct {
			ByType []struct {
				Name  string  `json:"name"`
				Value float64 `json:"value"`
			} `json:"byType"`
		} `json:"summary"`
	}
	if !m.read(ctx, fmt.Sprintf("/copilot/outlook?days=%d", days), &out.Outlook) || !m.read(ctx, "/dashboard?period=month", &dash) || !m.read(ctx, "/funds", &funds) {
		out.Failed = true
		return out
	}
	out.NetWorthPaise, out.WeddingSpentPaise = dash.Position.NetWorthPaise, dash.Cashflow.WeddingPaise
	for _, a := range dash.Position.Allocation {
		switch a.Name {
		case "Mutual Funds":
			out.MFPaise = a.Paise
		case "Stocks":
			out.StocksPaise = a.Paise
		case "Other":
			out.OtherPaise = a.Paise
		}
	}
	for _, f := range funds.Summary.ByType {
		paise := int64(f.Value * 100)
		switch f.Name {
		case "Debt":
			out.DebtFundsPaise += paise
		case "Metal":
			out.MetalFundsPaise += paise
		default:
			out.EquityFundsPaise += paise
		}
	}
	return out
}

// weddingMoney sets everyone's own money against what the wedding still needs. me is the position of the signed-in user in members.
func weddingMoney(mdb *mongo.Database, team []planner.Person, me int, members func() []member) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if mdb == nil {
			httpx.Err(w, 503, "the planner is not set up: MONGODB_URI is missing")
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
		defer cancel()
		wedding, err := planner.Finance(ctx, mdb, team)
		if err != nil {
			log.Printf("wedding money: %v", err)
			httpx.Err(w, 500, "could not read the wedding")
			return
		}
		now := time.Now()
		days := max(weddingfinance.Horizon(wedding, now), 90)
		people := []weddingfinance.Member{}
		for i, m := range members() {
			p := m.money(ctx, days)
			p.Me = i == me
			people = append(people, p)
		}
		httpx.WriteJSON(w, 200, weddingfinance.Build(wedding, people, now))
	}
}

// weddingPaid is, per wedding expense, what everyone's linked bank payments add up to. Only the sums cross between people.
func weddingPaid(members func() []member) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		total := map[string]int64{}
		for _, m := range members() {
			var own map[string]int64
			if !m.read(r.Context(), "/wedding-links/totals", &own) {
				httpx.Err(w, 500, "could not add up the linked payments")
				return
			}
			for id, paise := range own {
				total[id] += paise
			}
		}
		httpx.WriteJSON(w, 200, total)
	}
}
