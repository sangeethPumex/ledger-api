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
}

func Normalize(s string) string { return strings.ToLower(strings.Join(strings.Fields(s), " ")) }
