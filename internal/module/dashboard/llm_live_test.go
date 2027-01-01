package dashboard

import (
	"context"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"ledger-backend/internal/nim"
)

// Runs the real chat loop and tool list on made-up figures. It costs API calls, so it only runs on request:
// LLM_LIVE=1 KRUTRIM_API_KEY=... go test -run LiveChat -v ./internal/module/dashboard/
func TestLiveChat(t *testing.T) {
	if os.Getenv("LLM_LIVE") == "" {
		t.Skip("set LLM_LIVE=1 to call the model")
	}
	_, llm, err := nim.FromEnv()
	if err != nil {
		t.Fatal(err)
	}
	results := map[string]string{
		"spend_by_category": `{"month":"2026-12","total":61250,"categories":[{"category":"Rent","rupees":28000},{"category":"Food","rupees":14320},{"category":"Travel","rupees":6100}]}`,
		"compare_months":    `{"month_a":{"month":"2026-11","total":52000},"month_b":{"month":"2026-12","total":61250},"change":9250,"categories":[{"category":"Food","a":9800,"b":14320}]}`,
		"transactions":      `{"vendor":"Swiggy","total":7430,"count":19,"latest":[{"date":"2026-12-30","rupees":412}]}`,
		"purchase_check":    `{"verdict":"wait","runwayDays":18,"reasons":["Rent of 28000 is due on 5 Jan","Balance would fall below the buffer"]}`,
		"upcoming_money":    `{"days":7,"lowestBalance":3100,"payments":[{"name":"Rent","date":"2027-01-05","rupees":-28000}]}`,
		"remember":          `{"saved":true}`,
	}
	cases := []struct{ question, tool, figure, args string }{
		{"How much did I spend on food last month?", "spend_by_category", "14320", "2026-12"},
		{"Why did I spend more in December than November?", "compare_months", "9250", "2026-11"},
		{"How much have I spent on Swiggy?", "transactions", "7430", "Swiggy"},
		{"Can I buy headphones for 12000?", "purchase_check", "18", "12000"},
		{"What payments are coming this week?", "upcoming_money", "28000", ""},
		{"I want to save 5 lakh by December 2027.", "remember", "", "lakh"},
	}
	// The same date line Chat sends, plus a run id so a provider cache cannot replay an earlier run.
	system := "Today is 2027-01-01 (Friday). Month names without a year mean the most recent one that has started; tool months are YYYY-MM.\n\n" +
		chatSystem + "\n\nRun id: " + strconv.FormatInt(time.Now().UnixNano(), 10)
	passed := 0
	for _, c := range cases {
		var called []string
		ctx, cancel := context.WithTimeout(context.Background(), 150*time.Second)
		start := time.Now()
		a, err := Ask(ctx, llm, system, []nim.Message{{Role: "user", Content: c.question}}, aiTools, func(_ context.Context, tc nim.ToolCall) string {
			called = append(called, tc.Function.Name+tc.Function.Arguments)
			if r, ok := results[tc.Function.Name]; ok {
				return r
			}
			return `{"error":"no data"}`
		})
		cancel()
		if err != nil {
			t.Errorf("%q: %v", c.question, err)
			continue
		}
		text := a.Conclusion
		for _, m := range a.Metrics {
			if m.Rupees != nil {
				text += " " + formatPlain(*m.Rupees)
			}
			text += " " + m.Text
		}
		used := slices.ContainsFunc(called, func(s string) bool { return strings.HasPrefix(s, c.tool) && strings.Contains(s, c.args) })
		// Asking for a tool that does not exist, or for a year that has not happened, is a miss even if the reply reads well.
		sound := !slices.ContainsFunc(called, func(s string) bool {
			name, args, _ := strings.Cut(s, "{")
			_, known := results[name]
			return (!known && name != "safe_to_spend" && name != "delay_scenarios") || strings.Contains(args, "2027-11") || strings.Contains(args, "2027-12\"")
		})
		shown := c.figure == "" || strings.Contains(strings.ReplaceAll(text, ",", ""), c.figure)
		structured := !strings.HasPrefix(strings.TrimSpace(a.Conclusion), "{") && (c.figure == "" || len(a.Metrics) > 0)
		if used && sound && shown && structured {
			passed++
		} else {
			t.Errorf("%q: right call=%v sound calls=%v figure shown=%v structured=%v", c.question, used, sound, shown, structured)
		}
		t.Logf("%q %s calls=%v\n    %s", c.question, time.Since(start).Round(time.Second), called, a.Conclusion)
	}
	t.Logf("%s: %d/%d passed", llm.Model, passed, len(cases))
}

func formatPlain(f float64) string { return strconv.FormatFloat(f, 'f', -1, 64) }
