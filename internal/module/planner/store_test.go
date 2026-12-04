package planner

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

func TestSettingsChange(t *testing.T) {
	parse := func(s string) (change, error) {
		var m map[string]json.RawMessage
		if err := json.Unmarshal([]byte(s), &m); err != nil {
			t.Fatal(err)
		}
		return settingsChange(m)
	}
	c, err := parse(`{"coupleNames":"A & B","events":{"wedding":{"date":null,"venue":"Hall"},"reception":{"date":"2027-01-02T18:30:00.000Z"}},"junk":1}`)
	if err != nil || c.set["events.wedding.venue"] != "Hall" || c.set["events.reception.date"] == nil || c.unset["events.wedding.date"] == nil || len(c.set) != 3 {
		t.Fatalf("%v %v %v", c.set, c.unset, err)
	}
	for _, bad := range []string{`{"totalBudgetPaise":-1}`, `{"totalBudgetPaise":1.5}`, `{"coupleNames":null}`, `{"events":null}`, `{"events":{"wedding":null}}`, `{"events":{"wedding":{"date":"soon"}}}`} {
		if _, err := parse(bad); err == nil {
			t.Error("accepted", bad)
		}
	}
}

// Runs against the Mongo at MONGODB_TEST_URL (never live data), in a database it drops afterwards.
func TestMongoRoutes(t *testing.T) {
	url := os.Getenv("MONGODB_TEST_URL")
	if url == "" {
		t.Skip("MONGODB_TEST_URL not set")
	}
	ctx := context.Background()
	client, err := mongo.Connect(options.Client().ApplyURI(url))
	if err != nil {
		t.Fatal(err)
	}
	mdb := client.Database("planner_it_" + bson.NewObjectID().Hex())
	t.Cleanup(func() { _ = mdb.Drop(ctx); _ = client.Disconnect(ctx) })
	me := Person{ID: bson.NewObjectID(), Name: "Boss"}
	call := func(method, path, body string, want int) string {
		t.Helper()
		mux := http.NewServeMux()
		RegisterRoutes(mux, nil, mdb, me, []Person{me}, func(h http.Handler) http.Handler { return h })
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest(method, "/planner/"+path, strings.NewReader(body)))
		if w.Code != want {
			t.Errorf("%s %s: %d %s", method, path, w.Code, w.Body)
		}
		return w.Body.String()
	}
	if team := call("GET", "me/team", "", 200); !strings.Contains(team, me.ID.Hex()) {
		t.Error(team)
	}
	call("GET", "settings", "", 200)
	call("PATCH", "settings", `{"totalBudgetPaise":100,"events":{"wedding":{"venue":"Hall","date":"2027-01-02"}}}`, 200)
	got := call("PATCH", "settings", `{"events":{"wedding":{"date":null}}}`, 200)
	if !strings.Contains(got, `"venue":"Hall"`) || !strings.Contains(got, `"totalBudgetPaise":100`) || strings.Contains(got, `"date"`) {
		t.Error(got)
	}
	call("POST", "categories", `{"name":" "}`, 400)
	var cat Category
	if err := json.Unmarshal([]byte(call("POST", "categories", `{"name":" Venue ","order":2}`, 201)), &cat); err != nil || cat.Name != "Venue" {
		t.Fatal(cat, err)
	}
	id := "categories/" + cat.ID.Hex()
	if got := call("PATCH", id, `{"budgetPaise":500}`, 200); !strings.Contains(got, `"budgetPaise":500`) || !strings.Contains(got, `"order":2`) {
		t.Error(got)
	}
	if _, err := mdb.Collection("vendors").InsertOne(ctx, bson.M{"categoryId": cat.ID}); err != nil {
		t.Fatal(err)
	}
	call("DELETE", id, "", 409)
	_ = mdb.Collection("vendors").Drop(ctx)
	call("DELETE", id, "", 200)
	call("GET", id, "", 404)
	if got := call("GET", "categories", "", 200); strings.TrimSpace(got) != "[]" {
		t.Error(got)
	}
}
