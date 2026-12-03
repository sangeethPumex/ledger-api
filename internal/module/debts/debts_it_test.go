package debts

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"ledger-backend/internal/db/dbtest"
)

// Save, list, mark paid and delete through the routes. Needs DATABASE_TEST_URL.
func TestDebtRoutes(t *testing.T) {
	d := dbtest.New(t)
	mux := http.NewServeMux()
	RegisterRoutes(mux, NewController(NewService(d)), func(h http.Handler) http.Handler { return h })
	do := func(method, path, body string, want int) string {
		t.Helper()
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest(method, path, strings.NewReader(body)))
		if w.Code != want {
			t.Fatalf("%s %s: %d %s", method, path, w.Code, w.Body)
		}
		return w.Body.String()
	}
	made := do("POST", "/debts", `{"person":"Asha","group":"Trip","source":"Cash","amount_paise":500}`, 201)
	_, rest, _ := strings.Cut(made, `"id":"`)
	id := rest[:24]
	do("PATCH", "/debts/"+id, `{"paid":true}`, 204)
	if got := do("GET", "/debts", "", 200); !strings.Contains(got, `"group":"Trip"`) || !strings.Contains(got, `"paid_at"`) {
		t.Fatal(got)
	}
	do("PATCH", "/debts/"+id, `{"paid":false}`, 204)
	do("DELETE", "/debts/"+id, "", 204)
	do("PATCH", "/debts/"+id, `{"paid":true}`, 404)
}
