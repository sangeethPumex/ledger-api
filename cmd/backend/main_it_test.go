package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"ledger-backend/internal/db"
	"ledger-backend/internal/db/dbtest"
	"ledger-backend/internal/nim"
)

// Every read route answers for a new user, and with SMOKE_ALL set for every user in the test database too (to run over copied
// data). Needs DATABASE_TEST_URL. Nothing is sent to the model or the market: both point at a closed port.
func TestReadRoutes(t *testing.T) {
	own := dbtest.New(t)
	ctx := context.Background()
	handles := []*db.DB{own}
	if os.Getenv("SMOKE_ALL") != "" {
		rows, err := own.Query(ctx, `SELECT id FROM ledger.users ORDER BY id`)
		if err != nil {
			t.Fatal(err)
		}
		ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
		if err != nil {
			t.Fatal(err)
		}
		for _, id := range ids {
			handles = append(handles, db.For(own.Pool, id))
		}
	}
	llm := nim.New("http://127.0.0.1:1", "none", "none")
	for _, d := range handles {
		h := build(ctx, d, user{ID: d.UserID, Name: "smoke", Holder: "TEST"}, llm, llm, nil, nil, nil, nil, "http://127.0.0.1:1", nil)
		get := func(path string) []byte {
			w := httptest.NewRecorder()
			h.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
			if w.Code != http.StatusOK {
				t.Errorf("user %d GET %s: %d %.200s", d.UserID, path, w.Code, w.Body)
				return nil
			}
			return w.Body.Bytes()
		}
		for _, p := range strings.Fields(`/accounts /alerts /budgets /cards /categories /copilot /copilot/nudges /copilot/outlook?days=365 /wedding-links/totals /copilot/wants /dashboard
			/dashboard/chats /dashboard/daily /dashboard/monthly /dashboard/networth /debts /emis /emis/payoff /funds /insights /insights/patterns /jogger
			/mandates /mandates/suggestions /portfolio /portfolio/income /profile /raw-transactions/unparsed /snapshots /stocks /summary
			/transactions /vehicles /vehicles/suggestions /vendors /views`) {
			get(p)
		}
		// One page per record, for the lists that answer with a plain array.
		for list, pages := range map[string][]string{"/accounts": {""}, "/cards": {"/activity", "/payments"}, "/emis": {"/schedule"}, "/vehicles": {""}} {
			var items []struct {
				ID string `json:"id"`
			}
			if json.Unmarshal(get(list), &items) != nil {
				continue
			}
			for _, it := range items {
				for _, page := range pages {
					get(list + "/" + it.ID + page)
				}
			}
		}
	}
}
