// Package activity lets background jobs run only while someone is using the app, so Neon can scale to zero in between.
package activity

import (
	"os"
	"sync"
	"time"
)

const (
	// Window is how long after the last signed-in request the app counts as in use; Neon itself suspends after about 5 idle minutes.
	Window = 5 * time.Minute
	// Beat is the gap between idle wake-ups for jobs that must fire with the app closed (reminders, price alerts).
	Beat = time.Hour
	// BeatWindow is how long one beat stays open, so jobs on different tickers (up to 5 minutes apart) share one wake-up.
	BeatWindow = 6 * time.Minute
)

// The gate only matters on a database that bills by awake time (Neon). On one you run yourself it stays open, so everything
// runs on its own schedule; set SLEEP_WHEN_IDLE=1 to close it.
var enabled = os.Getenv("SLEEP_WHEN_IDLE") == "1"

var (
	mu        sync.Mutex
	last      = time.Now() // starting up counts as use, so the first pass of every job still runs
	beatStart time.Time
)

// Touch records a signed-in request.
func Touch() {
	mu.Lock()
	last = time.Now()
	mu.Unlock()
}

// Allow reports whether a job may touch the database now: always while the app is in use, and, for a job that must still
// fire with it closed (reminder), during the shared hourly beat. Everything else waits until the next visit.
func Allow(reminder bool) bool { return allow(time.Now(), reminder) }

func allow(now time.Time, reminder bool) bool {
	mu.Lock()
	defer mu.Unlock()
	if !enabled || now.Sub(last) < Window {
		return true
	}
	if !reminder {
		return false
	}
	if now.Sub(beatStart) >= Beat {
		beatStart = now
	}
	return now.Sub(beatStart) < BeatWindow
}
