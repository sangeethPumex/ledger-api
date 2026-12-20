package cardrsvp

import (
	"slices"
	"strings"
	"testing"
)

func TestReply(t *testing.T) {
	ok, err := input{ID: "a", Name: " Asha ", Attending: "yes", Guests: 3, GuestNames: []string{" Ravi ", "", "Meera"}}.reply()
	if err != nil || ok.Name != "Asha" || ok.Guests != 3 || !slices.Equal(ok.GuestNames, []string{"Ravi", "Meera"}) {
		t.Fatal(ok, err)
	}
	no, err := input{ID: "a", Name: "Asha", Attending: "no", Guests: 4, GuestNames: []string{"Ravi"}}.reply()
	if err != nil || no.Attending || no.Guests != 0 || len(no.GuestNames) != 0 {
		t.Fatal("a decline brings nobody", no, err)
	}
	rec, err := input{ID: "a", Event: "reception", Name: "Asha", Attending: "no"}.reply()
	if err != nil || rec.Event != "reception" || ok.Event != "wedding" {
		t.Fatal("event must be kept, and default to the wedding", rec, ok, err)
	}
	for name, bad := range map[string]input{
		"unknown event":  {ID: "a", Event: "party", Name: "A", Attending: "no"},
		"no id":          {Name: "A", Attending: "no"},
		"blank name":     {ID: "a", Name: "  ", Attending: "no"},
		"long name":      {ID: "a", Name: strings.Repeat("a", 101), Attending: "no"},
		"no answer":      {ID: "a", Name: "A"},
		"nobody":         {ID: "a", Name: "A", Attending: "yes"},
		"too many":       {ID: "a", Name: "A", Attending: "yes", Guests: 11},
		"too many names": {ID: "a", Name: "A", Attending: "yes", Guests: 1, GuestNames: []string{"B"}},
		"long guest":     {ID: "a", Name: "A", Attending: "yes", Guests: 2, GuestNames: []string{strings.Repeat("a", 101)}},
	} {
		if _, err := bad.reply(); err == nil {
			t.Error("accepted:", name)
		}
	}
}
