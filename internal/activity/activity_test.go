package activity

import (
	"testing"
	"time"
)

func TestAllow(t *testing.T) {
	enabled = true
	t0 := time.Now()
	last, beatStart = t0, time.Time{}
	if !allow(t0.Add(time.Minute), false) {
		t.Fatal("a job must run while the app is in use")
	}
	idle := t0.Add(10 * time.Minute)
	if allow(idle, false) {
		t.Fatal("a plain job must wait while the app is closed")
	}
	if !allow(idle, true) || !allow(idle.Add(5*time.Minute), true) {
		t.Fatal("reminders run during the beat")
	}
	if allow(idle.Add(20*time.Minute), true) {
		t.Fatal("reminders wait between beats")
	}
	if !allow(idle.Add(61*time.Minute), true) {
		t.Fatal("the next beat opens an hour later")
	}
}
