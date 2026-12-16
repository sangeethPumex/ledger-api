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
	// Description is free text for the vendor page. HasPhoto says GET /vendors/{id}/photo has an image to serve.
	Description string `db:"description" json:"description,omitempty"`
	HasPhoto    bool   `db:"has_photo" json:"has_photo,omitempty"`
}

// Location is a place to set on a vendor. Both nil clears it.
type Location struct {
	Lat *float64 `json:"lat"`
	Lng *float64 `json:"lng"`
}

func Normalize(s string) string { return strings.ToLower(strings.Join(strings.Fields(s), " ")) }
