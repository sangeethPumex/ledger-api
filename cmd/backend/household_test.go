package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestHousehold(t *testing.T) {
	ok := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/dashboard" {
			_, _ = w.Write([]byte(`{"position":{"cashPaise":5,"currentPaise":7},"secret":"x"}`))
			return
		}
		_, _ = w.Write([]byte(`[{"date":"a","paise":0},{"date":"b","paise":3}]`))
	})
	w := httptest.NewRecorder()
	household(func() []member { return []member{{"me", ok}, {"you", http.NotFoundHandler()}} })(w, httptest.NewRequest("GET", "/household", nil))
	want := `{"people":[{"name":"me","cashPaise":5,"investmentsPaise":7,"days":[{"date":"b","paise":3}]},{"name":"you","cashPaise":0,"investmentsPaise":0,"days":[],"failed":true}]}`
	if got := strings.TrimSpace(w.Body.String()); got != want {
		t.Error(got)
	}
}
