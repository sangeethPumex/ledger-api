// Package dbtest gives a test its own user in a throwaway Postgres.
package dbtest

import (
	"context"
	"os"
	"testing"

	"go.mongodb.org/mongo-driver/v2/bson"

	"ledger-backend/internal/db"
)

// New migrates the database at DATABASE_TEST_URL (never point it at live data) and returns it as a fresh user, removed afterwards.
// The test is skipped when the variable is unset.
func New(t *testing.T) *db.DB {
	t.Helper()
	url := os.Getenv("DATABASE_TEST_URL")
	if url == "" {
		t.Skip("DATABASE_TEST_URL not set")
	}
	ctx := context.Background()
	pool, err := db.Open(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	var id int64
	if err := pool.QueryRow(ctx, `INSERT INTO ledger.users (name, holder) VALUES ($1, 'TEST') RETURNING id`, "it-"+bson.NewObjectID().Hex()).Scan(&id); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		// raw_transactions has no cascade: ledger-api's schema owns it.
		for _, q := range []string{`DELETE FROM ledger.raw_transactions WHERE user_id = $1`, `DELETE FROM ledger.users WHERE id = $1`} {
			if _, err := pool.Exec(ctx, q, id); err != nil {
				t.Error(err)
			}
		}
	})
	return db.For(pool, id)
}
