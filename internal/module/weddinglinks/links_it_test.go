package weddinglinks

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"ledger-backend/internal/db/dbtest"
)

// Needs DATABASE_TEST_URL.
func TestLinks(t *testing.T) {
	d := dbtest.New(t)
	ctx := context.Background()
	at := time.Date(2026, 5, 1, 20, 0, 0, 0, time.UTC) // 2 May in India
	add := func(kind, direction string) bson.ObjectID {
		t.Helper()
		id := bson.NewObjectID()
		if _, err := d.Exec(ctx, `INSERT INTO ledger.transactions (user_id, id, raw_id, type, amount_paise, occurred_at, received_at, direction, model, prompt_version, created_at)
			VALUES ($1, $2, $3, $4, 500, $5, $5, $6, 'test', 'test', $5)`, d.UserID, id, bson.NewObjectID(), kind, at, direction); err != nil {
			t.Fatal(err)
		}
		return id
	}
	s := NewService(d)
	changes := 0
	mux := http.NewServeMux()
	RegisterRoutes(mux, s, func() { changes++ }, func(h http.Handler) http.Handler { return h })
	call := func(method, path, body string, want int) string {
		t.Helper()
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest(method, path, strings.NewReader(body)))
		if w.Code != want {
			t.Errorf("%s %s: %d %s", method, path, w.Code, w.Body)
		}
		return w.Body.String()
	}
	paid, bill, expense := add("expense", "debit"), add("card_bill_payment", "debit"), bson.NewObjectID().Hex()
	body := `{"expense_id":"` + expense + `"}`
	call("PUT", "/wedding-links/"+paid.Hex(), body, 200)
	call("PUT", "/wedding-links/"+paid.Hex(), body, 200)
	call("PUT", "/wedding-links/"+bill.Hex(), body, 404)
	call("PUT", "/wedding-links/"+bson.NewObjectID().Hex(), body, 404)
	if got := call("GET", "/wedding-links?expense_id="+expense, "", 200); !strings.Contains(got, `"paise":500`) || strings.Count(got, `"id"`) != 1 {
		t.Error(got)
	}
	if got, err := s.Totals(ctx); err != nil || got[expense] != 500 {
		t.Error(got, err)
	}
	if got, err := s.ByDay(ctx, at.AddDate(0, 0, -2), at.AddDate(0, 0, 2)); err != nil || got["2026-05-02"] != 500 {
		t.Error(got, err)
	}
	clean := s.CleanUp(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	clean.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("DELETE", "/planner/expenses/"+expense, nil))
	if got, err := s.Totals(ctx); err != nil || len(got) != 0 {
		t.Error("link survived its expense", got, err)
	}
	call("DELETE", "/wedding-links/"+paid.Hex(), "", 200)
	if changes != 3 {
		t.Error("changes", changes)
	}
}
