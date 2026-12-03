// Command mongo2pg copies every person's MongoDB data into Postgres. It only reads MongoDB.
// Safe to re-run: each run replaces that person's rows in ledger.mongo_docs and rebuilds the
// per-collection tables it generated.
//
//	DATABASE_URL=postgres://... go run ./cmd/mongo2pg     (from ledger-backend, reads .env)
//
// ponytail: column types are inferred from the data, with no foreign keys between collections;
// each module's port replaces its generated table with a designed one.
package main

import (
	"bufio"
	"context"
	_ "embed"
	"fmt"
	"log"
	"maps"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

//go:embed tables.sql
var buildTable string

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
FROM ledger.mongo_docs WHERE user_id = $1 AND collection = 'raw_transactions'
ON CONFLICT (id) DO UPDATE SET status = EXCLUDED.status, fail_reason = EXCLUDED.fail_reason`

func main() {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	env := readEnv(".env")

	pg, err := pgx.Connect(ctx, os.Getenv("DATABASE_URL"))
	if err != nil {
		log.Fatal("postgres: ", err)
	}
	defer pg.Close(ctx)
	// One transaction: a failure anywhere leaves Postgres as it was.
	tx, err := pg.Begin(ctx)
	if err != nil {
		log.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, schema); err != nil {
		log.Fatal(err)
	}

	collections := map[string]bool{} // includes empty ones, which leave no rows in mongo_docs
	for key, uri := range env {
		prefix, ok := strings.CutSuffix(key, "_MONGODB_URI")
		if !ok {
			continue
		}
		if err := copyPerson(ctx, tx, env, prefix, uri, collections); err != nil {
			log.Fatalf("%s: %s", prefix, strings.ReplaceAll(err.Error(), uri, "<uri>"))
		}
	}
	if _, err := tx.Exec(ctx, buildTable); err != nil {
		log.Fatal(err)
	}
	for _, name := range slices.Sorted(maps.Keys(collections)) {
		var result string
		if err := tx.QueryRow(ctx, `SELECT pg_temp.build_table($1)`, name).Scan(&result); err != nil {
			log.Fatalf("table %s: %s", name, err)
		}
		fmt.Println("ledger."+name+":", result)
	}
	if err := tx.Commit(ctx); err != nil {
		log.Fatal(err)
	}
	fmt.Println("committed")
}

func copyPerson(ctx context.Context, tx pgx.Tx, env map[string]string, prefix, uri string, collections map[string]bool) error {
	client, err := mongo.Connect(options.Client().ApplyURI(uri))
	if err != nil {
		return err
	}
	defer client.Disconnect(ctx)
	db := client.Database(env[prefix+"_MONGODB_DB"])

	var userID int64
	// DO UPDATE (to the same value) so that an existing row still returns its id.
	err = tx.QueryRow(ctx, `INSERT INTO ledger.users (name, holder, parse_hint) VALUES ($1, $2, $3)
		ON CONFLICT (name) DO UPDATE SET name = EXCLUDED.name RETURNING id`,
		strings.ToLower(prefix), env[prefix+"_HOLDER"], env[prefix+"_PARSE_HINT"]).Scan(&userID)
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
		collections[name] = true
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
	_, err = tx.Exec(ctx, rawUpsert, userID)
	return err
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
