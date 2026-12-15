// Package raw_transactions is the backend's view of messages written by ledger-api (ingest).
// It never inserts or edits message bodies; it only reads them and sets the status.
package raw_transactions

import (
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
)

const Collection = "raw_transactions"

const (
	StatusPending = "pending"
	StatusParsed  = "parsed"
	StatusIgnored = "ignored"
	StatusFailed  = "failed"
)

type RawTransaction struct {
	ID         bson.ObjectID `db:"id" json:"id"`
	User       string        `json:"user,omitempty" db:"-"` // who sent it; absent on messages from before users existed
	Message    string        `db:"message" json:"message"`
	ReceivedAt time.Time     `db:"received_at" json:"received_at"`
	Status     string        `db:"status" json:"status"`
	FailReason string        `db:"fail_reason" json:"fail_reason,omitempty"`
	// Where the phone was when it sent the message; nil when it did not say.
	Lat       *float64 `db:"lat" json:"lat,omitempty"`
	Lng       *float64 `db:"lng" json:"lng,omitempty"`
	AccuracyM *int     `db:"location_accuracy_m" json:"accuracy_m,omitempty"`
}
