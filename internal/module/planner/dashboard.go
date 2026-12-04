// Package planner is the shared wedding planner: one set of data for everyone who can sign in.
package planner

import (
	"context"
	_ "embed"
	"encoding/json"

	"ledger-backend/internal/db"
)

//go:embed dashboard.sql
var dashboardSQL string

func Dashboard(ctx context.Context, d *db.DB) (json.RawMessage, error) {
	var out json.RawMessage
	err := d.QueryRow(ctx, dashboardSQL).Scan(&out)
	return out, err
}
