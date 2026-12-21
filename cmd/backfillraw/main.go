// Command backfillraw copies the SMS that ledger-api stored in the old Neon database after the move, and are still waiting
// to be parsed, into the new one. Safe to run again: a message already there (same id) is left alone.
//
//	OLD_NEON_URL=postgres://... DATABASE_URL=postgres://... go run ./cmd/backfillraw           (shows what it would copy)
//	OLD_NEON_URL=postgres://... DATABASE_URL=postgres://... go run ./cmd/backfillraw -apply
//
// People are matched by ledger.users.name, not by id, so a different numbering on the two sides cannot mix messages up.
// Only pending messages are copied: a parsed one's transaction lives in the database that parsed it. The backend picks the
// copied rows up by itself (its watcher runs on start and every 10 minutes).
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"time"

	"ledger-backend/internal/db"
)

type row struct {
	ID, Name, Message string
	ReceivedAt        time.Time
	Lat, Lng          *float64
	AccuracyM         *int32
}

func main() {
	apply := flag.Bool("apply", false, "write the rows; without it nothing changes")
	flag.Parse()
	oldURL, newURL := os.Getenv("OLD_NEON_URL"), os.Getenv("DATABASE_URL")
	if oldURL == "" || newURL == "" {
		log.Fatal("need OLD_NEON_URL and DATABASE_URL")
	}
	ctx := context.Background()
	src, err := db.Open(ctx, oldURL)
	if err != nil {
		log.Fatalf("old database: %v", err)
	}
	defer src.Close()
	dst, err := db.Open(ctx, newURL)
	if err != nil {
		log.Fatalf("new database: %v", err)
	}
	defer dst.Close()

	rs, err := src.Query(ctx, `SELECT r.id, u.name, r.message, r.received_at, r.lat, r.lng, r.location_accuracy_m
		FROM ledger.raw_transactions r JOIN ledger.users u ON u.id = r.user_id WHERE r.status = 'pending' ORDER BY r.received_at`)
	if err != nil {
		log.Fatal(err)
	}
	var rows []row
	for rs.Next() {
		var r row
		if err := rs.Scan(&r.ID, &r.Name, &r.Message, &r.ReceivedAt, &r.Lat, &r.Lng, &r.AccuracyM); err != nil {
			log.Fatal(err)
		}
		rows = append(rows, r)
	}
	if err := rs.Err(); err != nil {
		log.Fatal(err)
	}

	var added, there, unknown int
	for _, r := range rows {
		var uid int64
		if err := dst.QueryRow(ctx, `SELECT id FROM ledger.users WHERE name = $1`, r.Name).Scan(&uid); err != nil {
			unknown++
			continue
		}
		var exists bool
		if err := dst.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM ledger.raw_transactions WHERE id = $1)`, r.ID).Scan(&exists); err != nil {
			log.Fatal(err)
		}
		if exists {
			there++
			continue
		}
		added++
		if !*apply {
			continue
		}
		if _, err := dst.Exec(ctx, `INSERT INTO ledger.raw_transactions (id, user_id, message, received_at, status, lat, lng, location_accuracy_m)
			VALUES ($1, $2, $3, $4, 'pending', $5, $6, $7) ON CONFLICT (id) DO NOTHING`, r.ID, uid, r.Message, r.ReceivedAt, r.Lat, r.Lng, r.AccuracyM); err != nil {
			log.Fatalf("copying %s: %v", r.ID, err) // never the message
		}
	}
	verb := "would copy"
	if *apply {
		verb = "copied"
	}
	fmt.Printf("%d pending in the old database: %s %d, %d already in the new one, %d for people the new one does not know\n", len(rows), verb, added, there, unknown)
}
