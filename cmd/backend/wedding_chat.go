package main

import (
	"context"
	"encoding/json"
	"log"
	"net/http"
	"net/http/httptest"
	"slices"
	"time"

	"ledger-backend/internal/httpx"
	"ledger-backend/internal/ist"
	"ledger-backend/internal/module/copilot"
	"ledger-backend/internal/module/dashboard"
	"ledger-backend/internal/nim"
)

const weddingSystem = `You are a calm, practical assistant for a couple planning their wedding in India. Amounts are Indian rupees.

DATA
- Everything comes from tools. Call wedding_overview first for budget, due payments, tasks, guests, hotels, shopping and gifts; wedding_money for whether the couple's own cash covers what is still to pay; wedding_list for the rows behind a figure (who, which vendor, which date). Never guess or invent a figure; if a tool returns nothing or an error, say exactly that.
- Take a figure only from the tool result it belongs to. This chat reads the planner; it changes nothing.

OUTPUT: your final message is ONE JSON object and nothing else: no prose, no code fences, no trailing commas. Double quotes only. Keys in this order:
{"conclusion":string,"metrics":[{"label":string,"rupees":number,"source":"recorded"|"estimated","note":string}],"chart":{"kind":"bar"|"line","title":string,"points":[{"label":string,"rupees":number}]},"insights":[string],"links":[{"label":string,"href":string}]}
- conclusion: the answer in two or three plain sentences. Lead with it.
- metrics: 2 to 6 KPI cards. Money goes in "rupees" (whole rupees, a number). Anything else (guests, days, percent) uses "text":string instead of "rupees". source: "recorded" = planner data; "estimated" = forecasts and estimates. note: at most 10 words.
- chart: only when a picture helps, otherwise leave the key out. 2 to 12 points.
- insights: 1 to 3 plain one-sentence strings; the last is a concrete next step.
- links: up to 3 pages, href only from: /wedding /wedding-money /wedding/expenses /wedding/splits /wedding/vendors /wedding/shopping /wedding/guests /wedding/hotels /wedding/gifts /wedding/checklist.`

var weddingLists = []string{"expenses", "tasks", "guests", "vendors", "gifts", "shopping", "hotels", "splits"}

var weddingTools = []nim.Tool{
	wtool("wedding_overview", "Budget, spent and committed, spend per category, payments due soon, next tasks, guest RSVPs, hotels, shopping and gifts.", map[string]any{}),
	wtool("wedding_money", "The wedding set against the couple's own cash and bills: what is still to pay, the gap, runway, forecast low point, payment calendar and which investments to sell first.",
		map[string]any{}),
	wtool("wedding_list", "The first 40 rows of one planner list.", map[string]any{"kind": map[string]any{"type": "string", "enum": weddingLists}}, "kind"),
}

func wtool(name, desc string, props map[string]any, required ...string) nim.Tool {
	t := nim.Tool{Type: "function"}
	t.Function.Name, t.Function.Description = name, desc
	if required == nil {
		required = []string{} // see the finance chat's tool()
	}
	t.Function.Parameters = map[string]any{"type": "object", "properties": props, "required": required}
	return t
}

// weddingChat answers questions about the shared planner. Its tools read the same endpoints the wedding pages use, so a figure here is the figure on screen.
// Same request and reply as the finance chat; nothing is saved, since the planner is shared.
func weddingChat(llm dashboard.Chatter, api http.Handler) http.HandlerFunc {
	get := func(ctx context.Context, path string) any {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, path, nil)
		if err != nil {
			return map[string]string{"error": "bad request"}
		}
		rec := httptest.NewRecorder()
		api.ServeHTTP(rec, req)
		var v any
		if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &v) != nil {
			return map[string]string{"error": "could not read that"}
		}
		return v
	}
	run := func(ctx context.Context, tc nim.ToolCall) string {
		var args struct{ Kind string }
		_ = json.Unmarshal([]byte(tc.Function.Arguments), &args)
		var v any
		switch tc.Function.Name {
		case "wedding_overview":
			v = get(ctx, "/planner/dashboard")
		case "wedding_money":
			v = get(ctx, "/wedding-finance")
			if m, ok := v.(map[string]any); ok {
				delete(m, "forecast") // up to a year of daily points; lowest says what matters
			}
		case "wedding_list":
			if !slices.Contains(weddingLists, args.Kind) {
				return `{"error":"unknown list"}`
			}
			v = get(ctx, "/planner/"+args.Kind)
			if rows, ok := v.([]any); ok {
				v = rows[:min(len(rows), 40)]
			}
		default:
			return `{"error":"unknown tool"}`
		}
		v, err := copilot.RupeeView(v)
		if err != nil {
			return `{"error":"could not read that"}`
		}
		b, _ := json.Marshal(v)
		return string(b)
	}
	return func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Messages []dashboard.ChatMsg `json:"messages"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 512<<10)).Decode(&in); err != nil || len(in.Messages) == 0 || len(in.Messages) > 100 || in.Messages[len(in.Messages)-1].Role != "user" {
			httpx.Err(w, 400, "messages required, the last from the user")
			return
		}
		hist := []nim.Message{}
		for _, m := range in.Messages[max(len(in.Messages)-20, 0):] {
			if (m.Role != "user" && m.Role != "assistant") || m.Content == "" || len(m.Content) > 4000 {
				httpx.Err(w, 400, "a message is invalid")
				return
			}
			hist = append(hist, nim.Message{Role: m.Role, Content: m.Content})
		}
		ctx, cancel := context.WithTimeout(r.Context(), 150*time.Second)
		defer cancel()
		today := "Today is " + time.Now().In(ist.Loc).Format("2006-01-02 (Monday)") + ".\n\n"
		ans, err := dashboard.Ask(ctx, llm, today+weddingSystem, hist, weddingTools, run)
		if err != nil {
			log.Printf("wedding chat: %v", err)
			httpx.Err(w, 502, "the AI is unavailable right now")
			return
		}
		httpx.WriteJSON(w, 200, map[string]any{"answer": ans})
	}
}
