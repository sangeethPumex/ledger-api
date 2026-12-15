package transactions

import (
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestParseFilter(t *testing.T) {
	f, msg := ParseFilter(url.Values{"q": {"swiggy (1)"}, "type": {"expense"}, "min": {"100.50"}, "from": {"2026-10-01"}, "to": {"2026-10-31"}, "owed": {"true"}})
	if msg != "" || f.Limit != 50 || f.MinPaise != 10050 || !f.Owed {
		t.Fatalf("%+v %q", f, msg)
	}
	where, args := f.Where(7)
	if !strings.Contains(where, "raw_vendor ILIKE") || !strings.Contains(where, "type = $") || !strings.Contains(where, "owed_paise > 0") {
		t.Errorf("where %s", where)
	}
	// "to" is inclusive: the range ends at the start of the next IST day.
	if got := args[len(args)-2].(time.Time); !got.Equal(time.Date(2026, 10, 31, 18, 30, 0, 0, time.UTC)) {
		t.Errorf("31 Oct must be included, range ends %v (%s)", got, where)
	}
	for _, bad := range []url.Values{{"type": {"nope"}}, {"direction": {"sideways"}}, {"from": {"yesterday"}}, {"min": {"-1"}}, {"limit": {"0"}}, {"category_id": {"x"}}} {
		if _, msg := ParseFilter(bad); msg == "" {
			t.Errorf("accepted %v", bad)
		}
	}
	if f, _ := ParseFilter(url.Values{}); first(f.Where(7)) != "user_id = $1" {
		t.Errorf("empty filter should match all of the user's rows: %s", first(f.Where(7)))
	}
}

func TestParseFilterHasLocation(t *testing.T) {
	f, _ := ParseFilter(url.Values{"has_location": {"true"}})
	if where, _ := f.Where(7); !strings.Contains(where, "lat IS NOT NULL AND lng IS NOT NULL") {
		t.Errorf("where %s", where)
	}
	f, _ = ParseFilter(url.Values{})
	if where, _ := f.Where(7); strings.Contains(where, "lat") {
		t.Errorf("no filter should not mention lat: %s", where)
	}
}

func TestPlace(t *testing.T) {
	lat, lng, acc, neg := 12.97, 77.59, 25, -1
	if a, b, c := place(&lat, &lng, &acc); a == nil || b == nil || c == nil {
		t.Error("a good location was dropped")
	}
	if _, _, c := place(&lat, &lng, &neg); c != nil {
		t.Error("a negative accuracy was kept")
	}
	bad := 91.0
	for _, p := range [][2]*float64{{&bad, &lng}, {&lat, nil}, {nil, &lng}} {
		if a, b, c := place(p[0], p[1], &acc); a != nil || b != nil || c != nil {
			t.Errorf("kept a bad location %v", p)
		}
	}
}

func first(s string, _ []any) string { return s }

func TestParseFilterStatus(t *testing.T) {
	f, msg := ParseFilter(url.Values{"status": {"attention"}, "q": {"x"}})
	if msg != "" {
		t.Fatal(msg)
	}
	// the status OR must stay bracketed beside the search OR
	if w := first(f.Where(7)); !strings.Contains(w, "(needs_review OR category_id IS NULL)") || !strings.Contains(w, "(raw_vendor ILIKE") {
		t.Errorf("both ORs expected: %s", w)
	}
	if f, _ := ParseFilter(url.Values{"status": {"uncategorised"}}); !strings.Contains(first(f.Where(7)), "category_id IS NULL") {
		t.Error("uncategorised must test for a missing category")
	}
	if _, msg := ParseFilter(url.Values{"status": {"new"}}); msg == "" {
		t.Error("unknown status accepted")
	}
}

func TestParseFilterVendorKeys(t *testing.T) {
	f, msg := ParseFilter(url.Values{"vendor_keys": {"transasia,-"}, "vendor_id": {"0123456789abcdef01234567"}})
	if msg != "" || len(f.VendorKeys) != 2 || f.VendorKeys[0] != "transasia" || f.VendorKeys[1] != "" || f.VendorID == nil {
		t.Fatalf("filter = %+v, %q; want the keys with - as the blank key", f, msg)
	}
	if where, _ := f.Where(1); !strings.Contains(where, "vendor_key(raw_vendor, upi_id) = ANY") || !strings.Contains(where, "vendor_id IS NULL") {
		t.Errorf("where = %s", where)
	}
	if _, msg := ParseFilter(url.Values{"vendor_keys": {strings.Repeat("a,", 50) + "a"}}); msg == "" {
		t.Error("51 keys were accepted")
	}
}
