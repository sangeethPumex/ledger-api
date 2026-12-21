// Package db is the Postgres side of the app: the pool, the numbered migrations and the per-user handle every service works through.
package db

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"github.com/jackc/pgx/v5/pgtype"
	"io/fs"
	"log"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed migrations/*.sql
var migrations embed.FS

// DB is the shared pool seen as one user. Every query a service runs must filter on UserID; nothing else keeps people apart.
type DB struct {
	*pgxpool.Pool
	UserID int64
}

// For returns the pool as userID.
func For(pool *pgxpool.Pool, userID int64) *DB { return &DB{pool, userID} }

// Open connects and teaches pgx to read and write bson.ObjectID as text. trace, when given and not nil, sees every query.
func Open(ctx context.Context, url string, trace ...pgx.QueryTracer) (*pgxpool.Pool, error) {
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		return nil, ErrBadURL
	}
	cfg.MaxConns, cfg.MinConns = 10, 1
	cfg.MaxConnLifetime, cfg.MaxConnIdleTime, cfg.HealthCheckPeriod = 30*time.Minute, 5*time.Minute, time.Minute
	if len(trace) > 0 {
		cfg.ConnConfig.Tracer = trace[0]
	}
	cfg.AfterConnect = func(_ context.Context, c *pgx.Conn) error {
		registerIDs(c.TypeMap())
		// Times come back in UTC whatever the machine's zone, as the Mongo driver gave them.
		c.TypeMap().RegisterType(&pgtype.Type{Name: "timestamptz", OID: pgtype.TimestamptzOID, Codec: &pgtype.TimestamptzCodec{ScanLocation: time.UTC}})
		return nil
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, err
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, err
	}
	return pool, nil
}

// ErrBadURL is a connection string that does not parse. The parse error itself can echo the password, so it is not kept.
var ErrBadURL = errors.New("the database URL is not a valid connection string")

// OpenWait is Open that waits out a database that is down, trying again with a growing pause (1s up to 30s), so an outage is
// not a restart loop. A URL that cannot be parsed fails at once; ctx ends the wait.
func OpenWait(ctx context.Context, url string, trace ...pgx.QueryTracer) (*pgxpool.Pool, error) {
	for wait := time.Second; ; wait = min(wait*2, 30*time.Second) {
		pool, err := Open(ctx, url, trace...)
		if err == nil || errors.Is(err, ErrBadURL) {
			return pool, err
		}
		log.Printf("database not reachable, trying again in %s: %v", wait, err)
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(wait):
		}
	}
}

// ForName is the pool as the user with this name, for the command-line tools.
func ForName(ctx context.Context, pool *pgxpool.Pool, name string) (*DB, error) {
	var id int64
	if err := pool.QueryRow(ctx, `SELECT id FROM ledger.users WHERE name = $1`, strings.ToLower(name)).Scan(&id); err != nil {
		return nil, fmt.Errorf("user %q: %w", strings.ToLower(name), err)
	}
	return For(pool, id), nil
}

// Migrate applies every migration not yet recorded, all in one transaction. A lock makes two starting servers take turns.
func Migrate(ctx context.Context, pool *pgxpool.Pool) error {
	return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('ledger.migrations'));
			CREATE SCHEMA IF NOT EXISTS ledger;
			CREATE TABLE IF NOT EXISTS ledger.schema_migrations (name text PRIMARY KEY, applied_at timestamptz NOT NULL DEFAULT now())`); err != nil {
			return err
		}
		names, err := fs.Glob(migrations, "migrations/*.sql") // sorted, so numbers give the order
		if err != nil {
			return err
		}
		for _, name := range names {
			tag, err := tx.Exec(ctx, `INSERT INTO ledger.schema_migrations (name) VALUES ($1) ON CONFLICT DO NOTHING`, name)
			if err != nil {
				return err
			}
			if tag.RowsAffected() == 0 {
				continue
			}
			sql, err := migrations.ReadFile(name)
			if err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, string(sql)); err != nil {
				return fmt.Errorf("%s: %w", name, err)
			}
		}
		return nil
	})
}

// IsDuplicate reports a broken unique rule.
func IsDuplicate(err error) bool { return code(err) == "23505" }

// IsMissingRef reports a foreign key that points at nothing of this user's.
func IsMissingRef(err error) bool { return code(err) == "23503" }

func code(err error) string {
	var pg *pgconn.PgError
	if errors.As(err, &pg) {
		return pg.Code
	}
	return ""
}

// ErrNotFound is what a lookup or change of a row that is not there returns.
var ErrNotFound = pgx.ErrNoRows

// One runs a statement that must touch a row; ErrNotFound when it touched none.
func (d *DB) One(ctx context.Context, sql string, args ...any) error {
	tag, err := d.Exec(ctx, sql, args...)
	if err == nil && tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return err
}

// Tx runs fn in a transaction.
func (d *DB) Tx(ctx context.Context, fn func(pgx.Tx) error) error {
	return pgx.BeginFunc(ctx, d.Pool, fn)
}

// All reads every row into a T, matching columns to `db` tags (or field names). The result is empty, never nil.
func All[T any](ctx context.Context, d *DB, sql string, args ...any) ([]T, error) {
	rows, err := d.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByNameLax[T])
}

// Get reads exactly one row; ErrNotFound when there is none.
func Get[T any](ctx context.Context, d *DB, sql string, args ...any) (T, error) {
	rows, err := d.Query(ctx, sql, args...)
	if err != nil {
		var zero T
		return zero, err
	}
	return pgx.CollectOneRow(rows, pgx.RowToStructByNameLax[T])
}
