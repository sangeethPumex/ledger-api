package insights

import (
	"context"
	"ledger-backend/internal/db"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
)

type point struct {
	ID     bson.ObjectID `json:"id"`
	At     time.Time     `json:"at"`
	Paise  int64         `json:"paise"`
	Review bool          `json:"review"`
}

// vendorSeries is every spend at one vendor, oldest first. Saved vendors group by id; unknown ones by their raw payee or UPI id.
type vendorSeries struct {
	Key        string         `db:"key"`
	VendorID   *bson.ObjectID `db:"vendor_id"`
	CategoryID *bson.ObjectID `db:"cat"` // of the latest payment, as is the name when no vendor is saved
	Name       string         `db:"name"`
	Txns       []point        `db:"txns"`
}

const seriesDays = 400 // a year of history plus slack, so a yearly charge shows up twice

// series groups the last seriesDays of spending per vendor in one query, each vendor's points in time order.
func (s *Service) series(ctx context.Context, now time.Time) ([]vendorSeries, error) {
	return db.All[vendorSeries](ctx, s.db, `SELECT coalesce(s.vendor_id, lower(coalesce(nullif(s.raw_vendor, ''), s.upi_id))) AS key,
			min(s.vendor_id) AS vendor_id,
			(array_agg(s.category_id ORDER BY s.occurred_at DESC, s.id DESC))[1] AS cat,
			coalesce(min(v.name), nullif((array_agg(s.raw_vendor ORDER BY s.occurred_at DESC, s.id DESC))[1], ''),
				nullif((array_agg(s.upi_id ORDER BY s.occurred_at DESC, s.id DESC))[1], ''), 'Unknown') AS name,
			json_agg(json_build_object('id', s.id, 'at', s.occurred_at, 'paise', s.paise, 'review', t.needs_review) ORDER BY s.occurred_at, s.id) AS txns
		FROM ledger.spend s
		JOIN ledger.transactions t ON t.user_id = s.user_id AND t.id = s.id
		LEFT JOIN ledger.vendors v ON v.user_id = s.user_id AND v.id = s.vendor_id
		WHERE s.user_id = $1 AND s.occurred_at >= $2 AND s.occurred_at < $3
		GROUP BY 1 ORDER BY 1`, s.db.UserID, now.AddDate(0, 0, -seriesDays).UTC(), now.Add(time.Hour).UTC())
}
