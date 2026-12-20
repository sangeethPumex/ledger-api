package cardrsvp

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"go.mongodb.org/mongo-driver/v2/bson"

	"ledger-backend/internal/db/dbtest"
)

// Send, amend, read back and delete a reply over HTTP. Needs DATABASE_TEST_URL.
func TestRoutes(t *testing.T) {
	s := NewService(dbtest.New(t).Pool)
	id := "it-" + bson.NewObjectID().Hex()
	t.Cleanup(func() {
		_, _ = s.pool.Exec(context.Background(), `DELETE FROM planner.card_rsvps WHERE id = $1`, id)
	})
	mux := http.NewServeMux()
	mux.HandleFunc("POST /public/card-rsvp", s.Submit)
	RegisterRoutes(mux, s, func(h http.Handler) http.Handler { return h })
	call := func(method, path, body string, want int) string {
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest(method, path, strings.NewReader(body)))
		if w.Code != want {
			t.Fatal(method, path, w.Code, w.Body)
		}
		return w.Body.String()
	}
	call("POST", "/public/card-rsvp", `{"id":"`+id+`","name":"Asha","attending":"yes","guests":2,"guestNames":["Ravi"]}`, 200)
	if got := call("GET", "/card-rsvps", "", 200); !strings.Contains(got, `"guests":2,"guestNames":["Ravi"]`) {
		t.Fatal(got)
	}
	call("POST", "/public/card-rsvp", `{"id":"`+id+`","name":"Asha","attending":"no"}`, 200)
	got := call("GET", "/card-rsvps", "", 200)
	if strings.Count(got, id) != 1 || !strings.Contains(got, `"attending":false,"guests":0,"guestNames":[]`) {
		t.Fatal("amending must change the row:", got)
	}
	call("POST", "/public/card-rsvp", `{"id":"`+id+`"}`, 400)
	call("POST", "/public/card-rsvp", `{"id":"`+id+`","event":"reception","name":"Asha","attending":"no"}`, 200)
	if got := call("GET", "/card-rsvps", "", 200); !strings.Contains(got, `"event":"reception"`) {
		t.Fatal("event not saved:", got)
	}
	call("DELETE", "/card-rsvps/"+id, "", 200)
	if got := call("GET", "/card-rsvps", "", 200); strings.Contains(got, id) {
		t.Fatal("not deleted:", got)
	}
}
