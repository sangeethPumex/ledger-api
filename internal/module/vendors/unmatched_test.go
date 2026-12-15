package vendors

import (
	"context"
	"slices"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"ledger-backend/internal/db/dbtest"
)

func TestAlike(t *testing.T) {
	for _, c := range []struct{ a, b, want string }{
		{Key("TRANS ASIA"), Key("transAsia"), "same"},
		{Key("JANATHA RESTAU"), Key("JANATHA RESTAURANT"), "prefix"},
		{Key("SANGEETH PROMO"), Key("Sangeeth Promod"), "prefix"},
		{Key("transasia"), Key("transaisa"), "typo"},
		{Key("transasia"), Key("transasiaa"), "prefix"},
		{Key("transasia"), Key("transesia"), "typo"},
		{Key("ola"), Key("olacabs"), ""}, // too short to call a cut name
		{Key("swiggy"), Key("zomato"), ""},
		{Key("IGST VPS2729065682484"), Key("IGST VPS2729065682482"), ""}, // two bills, not a typo
		{Key("faisalks"), Key("faisalk"), ""},
		{"", "", ""},
	} {
		if got := alike(c.a, c.b); got != c.want {
			t.Errorf("alike(%q, %q) = %q, want %q", c.a, c.b, got, c.want)
		}
	}
}

func TestClusterGroups(t *testing.T) {
	day := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	janatha := Vendor{ID: bson.NewObjectID(), Name: "Janatha Restaurant"}
	rail := Vendor{ID: bson.NewObjectID(), Name: "IRCTC", Aliases: []string{"railways-bdpg.ir@sbi"}}
	groups := []Group{
		{Key: "", Names: []string{""}, UPIs: []string{""}, Count: 15, Paise: 100},
		{Key: "indianrailways", Names: []string{"INDIAN RAILWAYS"}, UPIs: []string{"railways-bdpg.ir@sbi", "railways-bdpg2.ir@sbi"}, Count: 4, Paise: 900, Last: day},
		{Key: "janatharestau", Names: []string{"JANATHA RESTAU"}, UPIs: []string{""}, Count: 1, Paise: 50},
		{Key: "janatharestaurant", Names: []string{"JANATHA RESTAURANT"}, UPIs: []string{""}, Count: 1, Paise: 200, Last: day},
		{Key: "m", Names: []string{"M"}, UPIs: []string{""}, Count: 3, Paise: 70},
		{Key: "xxxxxxxxxx8373", Names: []string{"XXXXXXXXXX8373"}, UPIs: []string{""}, Count: 2, Paise: 31000},
		{Key: "9633425837pty", Names: []string{"9633425837@pty"}, UPIs: []string{"9633425837@pty"}, Count: 1, Paise: 30},
	}
	cs := ClusterGroups(groups, []Vendor{janatha, rail})
	by := map[string]Cluster{}
	for _, c := range cs {
		by[c.Name] = c
	}
	if cs[0].Paise != 31000 {
		t.Errorf("first cluster = %q, want the biggest spend first", cs[0].Name)
	}
	j := by["JANATHA RESTAURANT"]
	if !slices.Equal(j.Keys, []string{"janatharestau", "janatharestaurant"}) || j.Count != 2 || j.Paise != 250 || !j.Last.Equal(day) {
		t.Errorf("janatha = %+v, want both spellings in one cluster", j)
	}
	if j.Suggest == nil || j.Suggest.VendorID != janatha.ID {
		t.Errorf("janatha suggestion = %+v", j.Suggest)
	}
	if r := by["INDIAN RAILWAYS"]; r.Suggest == nil || r.Suggest.Why != "upi" {
		t.Errorf("railways suggestion = %+v, want the vendor holding its UPI id", r.Suggest)
	}
	for name, want := range map[string]string{"": "no_name", "M": "short", "XXXXXXXXXX8373": "unreadable", "9633425837@pty": "unreadable"} {
		if c, ok := by[name]; !ok || len(c.Flags) != 1 || c.Flags[0] != want {
			t.Errorf("%q flags = %v, want %s", name, c.Flags, want)
		}
	}
	if by[""].Suggest != nil || by["M"].Suggest != nil {
		t.Error("a blank or one-letter name was given a vendor")
	}
}

func TestDuplicates(t *testing.T) {
	vs := []Vendor{{ID: bson.NewObjectID(), Name: "TRANS ASIA"}, {ID: bson.NewObjectID(), Name: "TransAsia"}, {ID: bson.NewObjectID(), Name: "Swiggy"}, {ID: bson.NewObjectID(), Name: "OLA"}, {ID: bson.NewObjectID(), Name: "ola"}}
	d := Duplicates(vs)
	if len(d) != 1 || d[0].AName != "TRANS ASIA" || d[0].BName != "TransAsia" || d[0].Why != "same" {
		t.Errorf("duplicates = %+v, want only the Trans Asia pair (OLA is too short to judge)", d)
	}
}

func TestMatchInKey(t *testing.T) {
	v := Vendor{ID: bson.NewObjectID(), Name: "Trans Asia", Aliases: []string{"trans asia"}}
	if MatchIn([]Vendor{v}, "TRANSASIA", "UPI/TRANSASIA/YESB") == nil {
		t.Error("TRANSASIA did not match the vendor Trans Asia")
	}
	if MatchIn([]Vendor{{ID: bson.NewObjectID(), Name: "M M"}}, "mm", "x") != nil {
		t.Error("a key under four letters matched")
	}
}

func TestLink(t *testing.T) {
	d := dbtest.New(t)
	ctx := context.Background()
	s := NewService(d)
	add := func(raw, upi, typ string) bson.ObjectID {
		id := bson.NewObjectID()
		if _, err := d.Exec(ctx, `INSERT INTO ledger.transactions (user_id, id, raw_id, type, amount_paise, occurred_at, received_at, raw_vendor, upi_id, needs_review, review_reason)
			VALUES ($1, $2, $3, $4, 100, now(), now(), $5, $6, true, 'unknown_vendor')`, d.UserID, id, bson.NewObjectID(), typ, raw, upi); err != nil {
			t.Fatal(err)
		}
		return id
	}
	add("TRANS ASIA", "", "expense")
	add("TransAsia", "transasia@yesb", "expense")
	add("Trans-Asia", "", "transfer") // a transfer is never a vendor's payment
	add("M", "", "expense")
	other, err := s.Create(ctx, "Other", nil, []string{"transasia@yesb"})
	if err != nil {
		t.Fatal(err)
	}

	u, err := s.Unmatched(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var keys []string
	for _, c := range u.Clusters {
		if c.Name == "TRANS ASIA" || c.Name == "transasia@yesb" || slices.Contains(c.Keys, "transasia") {
			keys = c.Keys
			if c.Count != 2 {
				t.Errorf("trans asia count = %d, want 2 (the transfer left out)", c.Count)
			}
		}
	}
	if !slices.Equal(keys, []string{"transasia"}) {
		t.Fatalf("clusters = %+v", u.Clusters)
	}

	if _, err := s.Link(ctx, []string{""}, nil, "Blank", nil); err != ErrInvalid {
		t.Errorf("linking the blank key = %v, want ErrInvalid", err)
	}
	res, err := s.Link(ctx, keys, nil, "Trans Asia", nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.Linked != 2 || !slices.Equal(res.Aliases, []string{"trans asia", "transasia"}) || !slices.Equal(res.Taken, []string{"transasia@yesb"}) {
		t.Errorf("link = %+v", res)
	}
	var review int
	if err := d.QueryRow(ctx, `SELECT count(*) FROM ledger.transactions WHERE user_id = $1 AND vendor_id = $2 AND NOT needs_review`, d.UserID, res.VendorID).Scan(&review); err != nil || review != 2 {
		t.Errorf("linked and out of review = %d, %v", review, err)
	}
	if _, err := s.Link(ctx, keys, &other.ID, "", nil); err == nil {
		t.Error("linking again found payments that were already linked")
	}
	// The same name again reuses the vendor instead of failing on the unique name.
	add("TRANS  ASIA", "", "expense")
	again, err := s.Link(ctx, keys, nil, "Trans Asia", nil)
	if err != nil || again.VendorID != res.VendorID || again.Linked != 1 {
		t.Errorf("second link = %+v, %v", again, err)
	}
}
