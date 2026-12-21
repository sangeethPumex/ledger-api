package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"ledger-backend/internal/db/dbtest"
	"ledger-backend/internal/module/planner"
	"ledger-backend/internal/nim"
)

// The wedding report end to end, over one real user's API. Needs DATABASE_TEST_URL and MONGODB_TEST_URL.
func TestWeddingMoney(t *testing.T) {
	url := os.Getenv("MONGODB_TEST_URL")
	if url == "" {
		t.Skip("MONGODB_TEST_URL not set")
	}
	d := dbtest.New(t)
	ctx := context.Background()
	client, err := mongo.Connect(options.Client().ApplyURI(url))
	if err != nil {
		t.Fatal(err)
	}
	mdb := client.Database("wedding_it_" + bson.NewObjectID().Hex())
	t.Cleanup(func() { _ = mdb.Drop(ctx); _ = client.Disconnect(ctx) })
	if _, err := mdb.Collection("expenses").InsertOne(ctx, bson.M{"item": "Hall", "status": "booked", "actualPaise": 5000, "dueDate": nil}); err != nil {
		t.Fatal(err)
	}
	me := planner.Person{ID: bson.NewObjectID(), Name: "Me"}
	llm := nim.New("http://127.0.0.1:1", "none", "none")
	members := []member{{"Me", build(ctx, d, user{ID: d.UserID, Name: "smoke", Holder: "TEST"}, llm, llm, nil, mdb, nil, []planner.Person{me}, "http://127.0.0.1:1", nil)}}
	all := func() []member { return members }
	get := func(h http.Handler) string {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
		if w.Code != 200 {
			t.Error(w.Code, w.Body)
		}
		return w.Body.String()
	}
	got := get(weddingMoney(mdb, []planner.Person{me}, 0, all))
	for _, want := range []string{`"unpaidPaise":5000`, `"gapPaise":-5000`, `"missing":[]`} {
		if !strings.Contains(got, want) {
			t.Error("lacks", want, got)
		}
	}
	if paid := get(weddingPaid(all)); strings.TrimSpace(paid) != "{}" {
		t.Error(paid)
	}
}
