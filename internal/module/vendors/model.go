package vendors

import (
	"strings"

	"go.mongodb.org/mongo-driver/v2/bson"
)

const Collection = "vendors"

type Vendor struct {
	ID         bson.ObjectID  `db:"id" json:"id"`
	Name       string         `db:"name" json:"name"`
	CategoryID *bson.ObjectID `db:"category_id" json:"category_id,omitempty"`
	// Aliases are lowercase UPI ids / merchant strings. A transaction matches
	// a vendor when any alias appears in its raw vendor, UPI id or SMS text.
	Aliases []string `db:"aliases" json:"aliases"`
	// Lat and Lng are the vendor's one fixed place, when it has one: both set or both nil.
	Lat *float64 `db:"lat" json:"lat,omitempty"`
	Lng *float64 `db:"lng" json:"lng,omitempty"`
}

// Location is a place to set on a vendor. Both nil clears it.
type Location struct {
	Lat *float64 `json:"lat"`
	Lng *float64 `json:"lng"`
}

func Normalize(s string) string { return strings.ToLower(strings.Join(strings.Fields(s), " ")) }
