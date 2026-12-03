package db

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
)

// Like is a pattern for ILIKE that finds s anywhere, taking % and _ in it literally.
func Like(s string) string {
	return "%" + strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s) + "%"
}

// Page reads one page of `SELECT cols FROM from ORDER BY order` and the number of rows matching, in one round trip.
// order must come from the code (see httpx.SortBy), never from the client.
func Page[T any](ctx context.Context, d *DB, cols, from, order string, skip, limit int64, args ...any) ([]T, int64, error) {
	b := &pgx.Batch{}
	b.Queue(`SELECT count(*) FROM `+from, args...)
	b.Queue(fmt.Sprintf(`SELECT %s FROM %s ORDER BY %s OFFSET %d LIMIT %d`, cols, from, order, skip, limit), args...)
	res := d.SendBatch(ctx, b)
	defer res.Close()
	var total int64
	if err := res.QueryRow().Scan(&total); err != nil {
		return nil, 0, err
	}
	rows, err := res.Query()
	if err != nil {
		return nil, 0, err
	}
	out, err := pgx.CollectRows(rows, pgx.RowToStructByNameLax[T])
	return out, total, err
}
