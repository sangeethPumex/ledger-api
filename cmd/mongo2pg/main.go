// Command mongo2pg copies every person's MongoDB data into Postgres: first as documents into ledger.mongo_docs, then from there into
// the typed tables, and checks that counts and money totals match. It only reads MongoDB, and it is one transaction: a failure or a
// mismatch leaves Postgres as it was.
//
//	DATABASE_URL=postgres://... go run ./cmd/mongo2pg     (from ledger-backend, reads .env)
//
// Once the typed tables hold rows it refuses to run without -replace, which throws away everything written to Postgres since.
// -from-docs skips MongoDB and rebuilds the typed tables from the documents already copied.
package main

import (
	"bufio"
	"context"
	_ "embed"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"ledger-backend/internal/db"
)

//go:embed move.sql
var moveSQL string

//go:embed check.sql
var checkSQL string

// typed is every table move.sql fills, children before the rows they point at.
var typed = []string{"vehicles", "jogger_lists", "jogger_push", "alerts", "saved_views", "ai_chats", "copilot_settings", "nudges", "nudge_mutes",
	"wants", "daily_snapshots", "networth_months", "profiles", "income", "portfolio_targets", "stocks", "genius_sips", "funds", "budgets",
	"debts", "mandates", "emis", "card_payments", "transactions", "credit_cards", "vendors", "categories", "accounts"}

const schema = `
CREATE TABLE IF NOT EXISTS ledger.mongo_docs (
    user_id    bigint NOT NULL REFERENCES ledger.users (id),
    collection text   NOT NULL,
    id         text   NOT NULL,   -- _id as Extended JSON
    doc        jsonb  NOT NULL,   -- relaxed Extended JSON: ids are {"$oid":..}, dates {"$date":..}
    PRIMARY KEY (user_id, collection, id)
)`

// The status columns follow MongoDB, which stays the live copy until cutover.
const rawUpsert = `
INSERT INTO ledger.raw_transactions (id, user_id, message, received_at, status, fail_reason)
SELECT doc->'_id'->>'$oid', user_id, doc->>'message', (doc->'received_at'->>'$date')::timestamptz,
       doc->>'status', doc->>'fail_reason'
FROM ledger.mongo_docs WHERE collection = 'raw_transactions'
ON CONFLICT (id) DO UPDATE SET status = EXCLUDED.status, fail_reason = EXCLUDED.fail_reason`

func main() {
	replace := flag.Bool("replace", false, "overwrite typed tables that already hold rows")
	fromDocs := flag.Bool("from-docs", false, "do not read MongoDB; rebuild from ledger.mongo_docs")
	flag.Parse()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()

	pool, err := db.Open(ctx, os.Getenv("DATABASE_URL"))
	if err != nil {
		log.Fatal("postgres: ", err)
	}
	defer pool.Close()
	if err := db.Migrate(ctx, pool); err != nil {
		log.Fatal("migrate: ", err)
	}
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error { return run(ctx, tx, *replace, *fromDocs) }); err != nil {
		log.Fatal(err)
	}
	fmt.Println("committed")
}

func run(ctx context.Context, tx pgx.Tx, replace, fromDocs bool) error {
	if _, err := tx.Exec(ctx, schema); err != nil {
		return err
	}
	if !fromDocs {
		env := readEnv(".env")
		for key, uri := range env {
			prefix, ok := strings.CutSuffix(key, "_MONGODB_URI")
			if !ok {
				continue
			}
			if err := copyPerson(ctx, tx, env, prefix, uri); err != nil {
				return fmt.Errorf("%s: %s", prefix, strings.ReplaceAll(err.Error(), uri, "<uri>"))
			}
		}
	}
	for _, t := range typed {
		if !replace {
			var has bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM ledger.`+t+`)`).Scan(&has); err != nil {
				return err
			}
			if has {
				return fmt.Errorf("ledger.%s already has rows; pass -replace to overwrite them with the MongoDB copy", t)
			}
		}
		if _, err := tx.Exec(ctx, `DELETE FROM ledger.`+t+` WHERE user_id IN (SELECT user_id FROM ledger.mongo_docs)`); err != nil {
			return fmt.Errorf("clear %s: %w", t, err)
		}
	}
	if _, err := tx.Exec(ctx, moveSQL); err != nil {
		var pg *pgconn.PgError
		if errors.As(err, &pg) {
			return fmt.Errorf("move: %s (%s) on %s", pg.Message, pg.Detail, pg.TableName)
		}
		return fmt.Errorf("move: %w", err)
	}
	if _, err := tx.Exec(ctx, rawUpsert); err != nil {
		return err
	}
	rows, err := tx.Query(ctx, checkSQL)
	if err != nil {
		return fmt.Errorf("check: %w", err)
	}
	type diff struct {
		Name            string
		UserID          int64
		Mongo, Postgres string
	}
	diffs, err := pgx.CollectRows(rows, pgx.RowToStructByPos[diff])
	if err != nil {
		return fmt.Errorf("check: %w", err)
	}
	for _, d := range diffs {
		fmt.Printf("MISMATCH user %d, %s: mongo %s, postgres %s\n", d.UserID, d.Name, d.Mongo, d.Postgres)
	}
	if len(diffs) > 0 {
		return fmt.Errorf("%d figures differ; nothing was changed", len(diffs))
	}
	fmt.Println("counts and totals match")
	return nil
}

func copyPerson(ctx context.Context, tx pgx.Tx, env map[string]string, prefix, uri string) error {
	client, err := mongo.Connect(options.Client().ApplyURI(uri))
	if err != nil {
		return err
	}
	defer client.Disconnect(ctx)
	db := client.Database(env[prefix+"_MONGODB_DB"])

	var userID int64
	// DO UPDATE (to the same value) so that an existing row still returns its id.
	// The web app and the phone shortcut already send <NAME>_SECRET, so it becomes both keys; only its hash is stored.
	// A key already on the row for the phone is kept.
	err = tx.QueryRow(ctx, `INSERT INTO ledger.users (name, holder, parse_hint, api_key_hash, ingest_key_hash)
		VALUES ($1, $2, $3, sha256(convert_to(nullif($4, ''), 'UTF8')), sha256(convert_to(nullif($4, ''), 'UTF8')))
		ON CONFLICT (name) DO UPDATE SET api_key_hash = coalesce(EXCLUDED.api_key_hash, ledger.users.api_key_hash),
			ingest_key_hash = coalesce(ledger.users.ingest_key_hash, EXCLUDED.ingest_key_hash) RETURNING id`,
		strings.ToLower(prefix), env[prefix+"_HOLDER"], env[prefix+"_PARSE_HINT"], env[prefix+"_SECRET"]).Scan(&userID)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM ledger.mongo_docs WHERE user_id = $1`, userID); err != nil {
		return err
	}

	names, err := db.ListCollectionNames(ctx, bson.M{})
	if err != nil {
		return err
	}
	for _, name := range names {
		cur, err := db.Collection(name).Find(ctx, bson.M{})
		if err != nil {
			return err
		}
		var docs []bson.Raw
		if err := cur.All(ctx, &docs); err != nil {
			return err
		}
		batch := &pgx.Batch{} // one round trip per collection; the database is far away
		for _, d := range docs {
			doc, err := bson.MarshalExtJSON(d, false, false)
			if err != nil {
				return err
			}
			id, err := bson.MarshalExtJSON(bson.D{{Key: "_id", Value: d.Lookup("_id")}}, false, false)
			if err != nil {
				return err
			}
			batch.Queue(`INSERT INTO ledger.mongo_docs VALUES ($1, $2, $3, $4)`, userID, name, string(id), string(doc))
		}
		if err := tx.SendBatch(ctx, batch).Close(); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		var got int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM ledger.mongo_docs WHERE user_id = $1 AND collection = $2`, userID, name).Scan(&got); err != nil {
			return err
		}
		if got != len(docs) {
			return fmt.Errorf("%s: read %d, stored %d", name, len(docs), got)
		}
		fmt.Println(prefix, name, got)
	}
	return nil
}

func readEnv(path string) map[string]string {
	f, err := os.Open(path)
	if err != nil {
		log.Fatal(err)
	}
	defer f.Close()
	env := map[string]string{}
	s := bufio.NewScanner(f)
	for s.Scan() {
		if k, v, ok := strings.Cut(s.Text(), "="); ok && !strings.HasPrefix(strings.TrimSpace(k), "#") {
			env[strings.TrimSpace(k)] = strings.Trim(strings.TrimSpace(v), `"'`)
		}
	}
	if err := s.Err(); err != nil {
		log.Fatal(err)
	}
	return env
}
