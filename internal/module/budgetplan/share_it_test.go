package budgetplan

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"ledger-backend/internal/db/dbtest"
)

// Needs DATABASE_TEST_URL. A linked partner works in the owner's planner and cannot change who it is shared with.
func TestShared(t *testing.T) {
	d1, d2, ctx := dbtest.New(t), dbtest.New(t), context.Background()
	apis := map[int64]http.Handler{}
	handler := func(s *Service) http.Handler {
		mux := http.NewServeMux()
		RegisterRoutes(mux, NewController(s), func(h http.Handler) http.Handler { return h })
		apis[s.db.UserID] = mux
		return Shared(s, mux, func(id int64) http.Handler { return apis[id] })
	}
	owner, partner := NewService(d1, Sources{}), NewService(d2, Sources{})
	a, b := handler(owner), handler(partner)
	call := func(h http.Handler, method, path, body string, want int) string {
		t.Helper()
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequestWithContext(ctx, method, path, strings.NewReader(body)))
		if w.Code != want {
			t.Fatalf("%s %s = %d %s", method, path, w.Code, w.Body)
		}
		return w.Body.String()
	}
	body := func(link *int64) string {
		j, _ := json.Marshal(household("A", "B", 100, 200, link))
		return string(j)
	}

	call(b, "GET", "/budget/household", "", 404) // nothing shared yet
	call(a, "PUT", "/budget/household", body(&d2.UserID), 200)
	call(a, "POST", "/budget/plans", `{"month":"2027-01"}`, 201)

	if got := call(b, "GET", "/budget/household", "", 200); !strings.Contains(got, `"shared_with_me":true`) {
		t.Fatalf("partner sees %s", got)
	}
	call(b, "POST", "/budget/plans/2027-01/lines", `{"name":"Milk","bucket":"essential","amount_type":"fixed","amount_paise":100}`, 201)
	if got := call(a, "GET", "/budget/plans/2027-01", "", 200); !strings.Contains(got, "Milk") {
		t.Fatalf("owner sees %s", got)
	}

	// The partner saves names without a link; the share must survive.
	call(b, "PUT", "/budget/household", body(nil), 200)
	call(b, "GET", "/budget/plans/2027-01", "", 200)

	// Only the owner can stop sharing.
	call(a, "PUT", "/budget/household", body(nil), 200)
	call(b, "GET", "/budget/household", "", 404)
}
