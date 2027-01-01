package raw_transactions

import (
	"crypto/sha256"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"ledger-backend/internal/db/dbtest"
)

const goodBody = `{"id":"0123456789abcdef01234567","message":"Rs 5 spent at X","received_at":"2026-12-01T10:00:00Z","lat":12.9,"lng":77.6,"accuracy_m":20}`

func post(h http.Handler, token, key, body string) int {
	r := httptest.NewRequest("POST", "/internal/raw-messages", strings.NewReader(body))
	r.Header.Set("X-Ingest-Token", token)
	r.Header.Set("X-API-Key", key)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w.Code
}

func TestIngestRefusals(t *testing.T) {
	off := &Ingest{}
	if c := post(off, "x", "k", goodBody); c != 503 {
		t.Errorf("no token set: %d", c)
	}
	g := &Ingest{Token: "secret"}
	for name, c := range map[string]int{
		"wrong token": post(g, "nope", "k", goodBody),
		"no token":    post(g, "", "k", goodBody),
		"no key":      post(g, "secret", "", goodBody),
		"bad id":      post(g, "secret", "k", strings.Replace(goodBody, "0123456789abcdef01234567", "zz", 1)),
		"empty":       post(g, "secret", "k", strings.Replace(goodBody, "Rs 5 spent at X", "  ", 1)),
		"half a spot": post(g, "secret", "k", strings.Replace(goodBody, `"lng":77.6,`, "", 1)),
		"off the map": post(g, "secret", "k", strings.Replace(goodBody, "12.9", "91", 1)),
	} {
		if want := map[string]int{"wrong token": 401, "no token": 401, "no key": 401}[name]; want != 0 && c != want || want == 0 && c != 400 {
			t.Errorf("%s: %d", name, c)
		}
	}
}

func TestIngestStoresOnceAndParses(t *testing.T) {
	d := dbtest.New(t)
	ctx := t.Context()
	hash := sha256.Sum256([]byte("phone-key"))
	if _, err := d.Exec(ctx, `UPDATE ledger.users SET ingest_key_hash = $2 WHERE id = $1`, d.UserID, hash[:]); err != nil {
		t.Fatal(err)
	}
	parsed := 0
	g := &Ingest{Token: "secret", Pool: d.Pool}
	g.Register(d.UserID, Target{Svc: NewService(d), Parse: func() { parsed++ }})

	if c := post(g, "secret", "wrong-key", goodBody); c != 401 {
		t.Fatalf("unknown key: %d", c)
	}
	if c := post(g, "secret", "phone-key", goodBody); c != 201 {
		t.Fatalf("first send: %d", c)
	}
	if c := post(g, "secret", "phone-key", goodBody); c != 200 {
		t.Fatalf("repeat send: %d", c)
	}
	var n int
	var lat float64
	if err := d.QueryRow(ctx, `SELECT count(*), max(lat) FROM ledger.raw_transactions WHERE user_id = $1 AND status = 'pending'`, d.UserID).Scan(&n, &lat); err != nil || n != 1 || lat != 12.9 {
		t.Fatalf("stored %d rows, lat %v, %v", n, lat, err)
	}
	if parsed != 1 {
		t.Errorf("parsing was started %d times, want once (the repeat adds nothing)", parsed)
	}
}

func TestDirectFromPhone(t *testing.T) {
	d := dbtest.New(t)
	hash := sha256.Sum256([]byte("phone-key-direct"))
	if _, err := d.Exec(t.Context(), `UPDATE ledger.users SET ingest_key_hash = $2 WHERE id = $1`, d.UserID, hash[:]); err != nil {
		t.Fatal(err)
	}
	parsed := 0
	g := &Ingest{Pool: d.Pool}
	g.Register(d.UserID, Target{Svc: NewService(d), Parse: func() { parsed++ }})
	send := func(key, body string) int { return post(http.HandlerFunc(g.ServeDirect), "", key, body) }

	for _, c := range []struct {
		name, key, body string
		want            int
	}{
		{"unknown key", "nope", `{"message":"a"}`, 401},
		{"empty message", "phone-key-direct", `{"message":" "}`, 400},
		{"numbers", "phone-key-direct", `{"message":"a","lat":12.9,"lng":77.6}`, 201},
		{"sent again", "phone-key-direct", `{"message":"a","lat":12.9,"lng":77.6}`, 200},
		{"texts", "phone-key-direct", `{"message":"b","lat":"12.9","lng":"77.6"}`, 201},
		{"no fix", "phone-key-direct", `{"message":"c","lat":"","lng":""}`, 201},
	} {
		if got := send(c.key, c.body); got != c.want {
			t.Errorf("%s: %d, want %d", c.name, got, c.want)
		}
	}
	var n, placed int
	if err := d.QueryRow(t.Context(), `SELECT count(*), count(lat) FROM ledger.raw_transactions WHERE user_id = $1`, d.UserID).Scan(&n, &placed); err != nil || n != 3 || placed != 2 || parsed != 3 {
		t.Errorf("stored %d, placed %d, parsed %d, %v", n, placed, parsed, err)
	}
}
