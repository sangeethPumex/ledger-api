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
		RegisterRoutes(mux, mdb, me, []Person{me}, func(h http.Handler) http.Handler { return h })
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

	// Expenses derive paid, status and balance; vendors total them.
	into := func(raw string, out any) {
		t.Helper()
		if err := json.Unmarshal([]byte(raw), out); err != nil {
			t.Fatal(err, raw)
		}
	}
	var ven Vendor
	call("POST", "vendors", `{"name":"Hall","email":"nope"}`, 400)
	into(call("POST", "vendors", `{"name":"Hall","events":["wedding"],"categoryId":null}`, 201), &ven)
	call("POST", "expenses", `{"item":"x","vendorId":"zz"}`, 400)
	call("POST", "expenses", `{"item":"x","event":"party"}`, 400)
	var e Expense
	into(call("POST", "expenses", `{"item":"hall","vendorId":"`+ven.ID.Hex()+`","actualPaise":50000,"advancePaise":20000,"paidBy":"`+me.ID.Hex()+`","dueDate":"2020-01-01"}`, 201), &e)
	if e.PaidPaise != 20000 || e.Status != "partially_paid" || e.BalancePaise != 30000 || e.Event != "wedding" {
		t.Errorf("derived: %+v", e)
	}
	into(call("PATCH", "expenses/"+e.ID.Hex(), `{"notes":"n"}`, 200), &e)
	if e.PaidPaise != 20000 || e.Status != "partially_paid" {
		t.Errorf("untouched: %+v", e)
	}
	into(call("GET", "vendors/"+ven.ID.Hex(), "", 200), &ven)
	if ven.TotalPaise != 50000 || ven.PaidPaise != 20000 || ven.BalancePaise != 30000 {
		t.Errorf("vendor totals: %+v", ven)
	}
	call("DELETE", "vendors/"+ven.ID.Hex(), "", 409)

	// Tasks: seed once, toggle both ways.
	var list []Task
	into(call("POST", "tasks/seed-defaults", "", 201), &list)
	if len(list) != 40 || list[0].Timeframe != "12+ months" || list[0].Events == nil {
		t.Fatalf("seed: %d %+v", len(list), list[0])
	}
	call("POST", "tasks/seed-defaults", "", 409)
	toggle := "tasks/" + list[0].ID.Hex() + "/toggle"
	var task Task
	into(call("PATCH", toggle, "", 200), &task)
	if !task.Done || task.DoneAt == nil {
		t.Errorf("toggle on: %+v", task)
	}
	task = Task{}
	into(call("PATCH", toggle, "", 200), &task)
	if task.Done || task.DoneAt != nil {
		t.Errorf("toggle off: %+v", task)
	}
	call("PATCH", toggle, "", 200)
	call("PATCH", "tasks/"+list[5].ID.Hex(), `{"dueDate":"2030-01-01"}`, 200)

	insert := func(coll string, docs ...any) {
		t.Helper()
		if _, err := mdb.Collection(coll).InsertMany(ctx, docs); err != nil {
			t.Fatal(err)
		}
	}
	g1 := bson.NewObjectID()
	insert("expenses", bson.M{"item": "payback", "kind": "incoming", "receivedPaise": 5000.0})
	insert("guests", bson.M{"_id": g1, "events": bson.A{"wedding", "reception"}, "rsvp": bson.M{"wedding": "yes"}, "adults": 2, "kids": 1, "needsAccommodation": true},
		bson.M{"events": bson.A{"wedding"}, "adults": 1, "needsAccommodation": true})
	insert("hotels", bson.M{"roomsBooked": 3, "rooms": bson.A{bson.M{"guestIds": bson.A{g1}}}})
	insert("shopping", bson.M{"status": "to_buy", "estimatedPaise": 900}, bson.M{"status": "bought", "estimatedPaise": 100})
	insert("gifts", bson.M{"type": "cash", "amountPaise": 1100})
	d := call("GET", "dashboard", "", 200)
	for _, want := range []string{
		`"budget":{"committedPaise":30000,"remainingPaise":-44900,"spentPaise":15000,"totalPaise":100}`,
		`"overdueCount":1`, `"dueWeekPaise":30000`, `"vendorName":"Hall"`, `"done":1`,
		`"wedding":{"invited":2,"yes":1,"no":0,"maybe":0,"pending":1,"headcountConfirmed":3,"headcountInvited":4}`,
		`"hotels":{"guestsAssigned":1,"guestsNeedingRooms":2,"hotels":1,"roomsBooked":3,"unassignedGuests":1}`,
		`"shopping":{"bought":1,"remaining":1,"remainingEstimatedPaise":900}`,
		`"gifts":{"cashTotalPaise":1100,"count":1}`,
		`"name":"Boss","paidPaise":20000`,
		`"next":[{"id":"` + list[5].ID.Hex(),
	} {
		if !strings.Contains(d, want) {
			t.Error("dashboard lacks", want, d)
		}
	}
	call("DELETE", "expenses/"+e.ID.Hex(), "", 200)
	call("DELETE", "vendors/"+ven.ID.Hex(), "", 200)

	for _, coll := range []string{"expenses", "guests", "gifts", "hotels", "shopping", "categories"} {
		if err := mdb.Collection(coll).Drop(ctx); err != nil {
			t.Fatal(err)
		}
	}
	has := func(got string, wants ...string) {
		t.Helper()
		for _, want := range wants {
			if !strings.Contains(got, want) {
				t.Error("lacks", want, got)
			}
		}
	}

	// Guests: CRUD, CSV both ways, and no dangling references after delete.
	var gu Guest
	into(call("POST", "guests", `{"name":"Asha"}`, 201), &gu)
	if gu.RSVP["wedding"] != "pending" || gu.Adults != 1 || gu.Events == nil {
		t.Errorf("guest defaults: %+v", gu)
	}
	call("PATCH", "guests/"+gu.ID.Hex(), `{"rsvp":{"wedding":"yes"}}`, 400)
	call("PATCH", "guests/"+gu.ID.Hex(), `{"adults":-1}`, 400)
	has(call("PATCH", "guests/"+gu.ID.Hex(), `{"rsvp":{"wedding":"yes","reception":"no"}}`, 200), `"wedding":"yes"`, `"reception":"no"`)
	has(call("POST", "guests/import", `{"csv":"Name,Side,RSVP Wedding,Adults,Food,Needs Accommodation,notes\n\"Nair, R\",Bride,Yes,2,Non-Veg,yes,\"a\nb\"\n,groom,,,,,\n\nRavi\n"}`, 201),
		`"imported":2`, `"skipped":1`, `"line":4`)
	call("POST", "guests/import", `{"csv":"phone\n1\n"}`, 400)
	call("POST", "guests/import", `{"csv":"name\nok\n\"broken\n"}`, 400)
	call("POST", "guests/import", `{"csv":"name\n`+strings.Repeat(`x\n`, 40000)+`"}`, 201) // over the usual 64 KB limit
	if _, err := mdb.Collection("guests").DeleteMany(ctx, bson.M{"name": "x"}); err != nil {
		t.Fatal(err)
	}
	exported := call("GET", "guests/export", "", 200)
	has(exported, "name,side,group", `"Nair, R",bride`, "wedding;reception,yes,pending,2,0,non_veg,yes,no", "Ravi,both")
	if rows, errs := parseGuests(exported); len(rows) != 3 || len(errs) != 0 || rows[1]["name"] != "Nair, R" {
		t.Errorf("round trip: %v %v", rows, errs)
	}

	var gf Gift
	into(call("POST", "gifts", `{"guestId":"`+gu.ID.Hex()+`","giverName":"Asha","amountPaise":1100}`, 201), &gf)
	call("POST", "gifts", `{"event":"both"}`, 400)
	insert("hotels", bson.M{"rooms": bson.A{bson.M{"guestIds": bson.A{gu.ID}}}}, bson.M{"name": "no rooms"})
	call("DELETE", "guests/"+gu.ID.Hex(), "", 200)
	has(call("GET", "gifts/"+gf.ID.Hex(), "", 200), `"guestId":null`)
	if n, err := mdb.Collection("hotels").CountDocuments(ctx, bson.M{"rooms.guestIds": gu.ID}); err != nil || n != 0 {
		t.Error("room still holds the guest", n, err)
	}

	// Shopping: converting makes exactly one paid expense.
	insert("categories", bson.M{"name": "Attire"})
	var item ShoppingItem
	into(call("POST", "shopping", `{"name":"Saree","category":"attire","estimatedPaise":900}`, 201), &item)
	call("POST", "shopping", `{"name":"x","category":"food"}`, 400)
	convert := "shopping/" + item.ID.Hex() + "/convert-to-expense"
	var made struct {
		Item    ShoppingItem
		Expense Expense
	}
	into(call("POST", convert, `{}`, 201), &made)
	if made.Item.Status != "bought" || made.Item.ExpenseID == nil || *made.Item.ExpenseID != made.Expense.ID ||
		made.Expense.PaidPaise != 900 || made.Expense.Status != "paid" || made.Expense.CategoryID == nil {
		t.Errorf("convert: %+v", made)
	}
	call("POST", convert, `{}`, 409)
	call("POST", "shopping/"+bson.NewObjectID().Hex()+"/convert-to-expense", `{}`, 404)
	has(call("GET", "dashboard", "", 200), `"shopping":{"bought":1,"remaining":0,"remainingEstimatedPaise":0}`)

	// Splits: totals, paybacks as incoming expenses, undo, delete.
	call("POST", "splits", `{"title":"s","totalPaise":10,"items":[{"label":"a","amountPaise":20}]}`, 400)
	var sp Split
	into(call("POST", "splits", `{"title":"Dress","expenseId":"`+made.Expense.ID.Hex()+`","items":[{"label":"a","amountPaise":700,"owedBy":"Dad"},{"label":"b","amountPaise":530,"owedBy":" dad "},{"label":"c","amountPaise":300}]}`, 201), &sp)
	if sp.TotalPaise != 1530 || len(sp.Balances) != 1 || sp.Balances[0].OutstandingPaise != 1230 {
		t.Fatalf("split: %+v", sp)
	}
	split := "splits/" + sp.ID.Hex()
	call("PATCH", split, `{"totalPaise":100}`, 400)
	has(call("PATCH", split, `{"notes":"n"}`, 200), `"totalPaise":1530`)
	call("POST", split+"/repayments", `{"fromName":"Mum","amountPaise":1}`, 400)
	call("POST", split+"/repayments", `{"fromName":"Dad","amountPaise":1231}`, 400)
	call("POST", split+"/repayments", `{"fromName":"Dad","amountPaise":0}`, 400)
	into(call("POST", split+"/repayments", `{"fromName":"DAD","amountPaise":1200,"settle":true,"mode":"upi"}`, 201), &sp)
	if b := sp.Balances[0]; b.RepaidPaise != 1200 || b.WriteOffPaise != 30 || b.OutstandingPaise != 0 || len(sp.Repayments) != 1 {
		t.Fatalf("repaid: %+v", sp)
	}
	incoming := bson.M{"splitId": sp.ID, "kind": "incoming", "receivedPaise": 1200, "categoryId": *made.Expense.CategoryID}
	rows := func(want int64) {
		t.Helper()
		if n, err := mdb.Collection("expenses").CountDocuments(ctx, incoming); err != nil || n != want {
			t.Error("incoming rows", n, want, err)
		}
	}
	rows(1)
	undo := split + "/repayments/" + sp.Repayments[0].ID.Hex()
	has(call("DELETE", undo, "", 200), `"outstandingPaise":1230`, `"repayments":[]`)
	rows(0)
	call("DELETE", undo, "", 404)
	call("POST", split+"/repayments", `{"fromName":"dad","amountPaise":1200}`, 201)
	rows(1)
	call("DELETE", split, "", 200)
	rows(0)
}
