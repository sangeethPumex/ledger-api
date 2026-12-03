// parsepending is a one-off: for each user who can sign in, requeue transiently failed raw messages and parse everything pending.
// Run from ledger-backend (reads .env): go run ./cmd/parsepending
package main

import (
	"context"
	"github.com/jackc/pgx/v5"
	"ledger-backend/internal/db"
	"log"
	"os"
	"strings"
	"time"

	"github.com/joho/godotenv"

	"ledger-backend/internal/module/accounts"
	"ledger-backend/internal/module/cards"
	"ledger-backend/internal/module/categories"
	"ledger-backend/internal/module/raw_transactions"
	"ledger-backend/internal/module/transactions"
	"ledger-backend/internal/module/vendors"
	"ledger-backend/internal/nim"
)

func check(err error) {
	if err != nil {
		log.Fatal(err)
	}
}

func counts(ctx context.Context, d *db.DB) string {
	rows, err := d.Query(ctx, `SELECT format(' [%s/%s]=%s', status, coalesce(fail_reason, ''), count(*)) FROM ledger.raw_transactions
		WHERE user_id = $1 GROUP BY status, fail_reason ORDER BY 1`, d.UserID)
	check(err)
	out, err := pgx.CollectRows(rows, pgx.RowTo[string])
	check(err)
	return strings.Join(out, "")
}

func main() {
	_ = godotenv.Load(".env")
	model := os.Getenv("GEMINI_MODEL")
	llm := nim.New("https://generativelanguage.googleapis.com/v1beta/openai/chat/completions", os.Getenv("GEMINI_API_KEY"), model)
	llm.MinGap = nim.GapFromEnv("GEMINI_MIN_GAP_SECONDS")
	ctx := context.Background()
	pool, err := db.Open(ctx, os.Getenv("DATABASE_URL"))
	check(err)
	rows, err := pool.Query(ctx, `SELECT id, name, holder, parse_hint FROM ledger.users WHERE api_key_hash IS NOT NULL ORDER BY id`)
	check(err)
	type person struct {
		ID                      int64
		Name, Holder, ParseHint string
	}
	people, err := pgx.CollectRows(rows, pgx.RowToStructByPos[person])
	check(err)
	for _, p := range people {
		d := db.For(pool, p.ID)
		log.Printf("%s before:%s", p.Name, counts(ctx, d))

		raw := raw_transactions.NewService(d)
		if n, err := raw.RetryTransient(ctx); err != nil {
			log.Printf("%s retry transient: %v", p.Name, err)
		} else {
			log.Printf("%s requeued %d transient failures", p.Name, n)
		}
		cats, err := categories.NewService(ctx, d)
		check(err)
		acc, err := accounts.NewService(ctx, d)
		check(err)
		tx, err := transactions.NewService(ctx, d, raw, vendors.NewService(d), cats, acc, cards.NewService(d), llm, llm.Model)
		check(err)
		tx.Holder, tx.ParseHint = p.Holder, p.ParseHint

		pctx, cancel := context.WithTimeout(ctx, 40*time.Minute)
		tx.ParsePending(pctx)
		cancel()
		log.Printf("%s after:%s", p.Name, counts(ctx, d))
	}
}
