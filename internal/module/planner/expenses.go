package planner

import (
	"context"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
)

type Expense struct {
	ID             bson.ObjectID  `bson:"_id" json:"id"`
	Item           string         `bson:"item" json:"item"`
	CategoryID     *bson.ObjectID `bson:"categoryId" json:"categoryId"`
	Event          string         `bson:"event" json:"event"`
	VendorID       *bson.ObjectID `bson:"vendorId" json:"vendorId"`
	Kind           string         `bson:"kind" json:"kind"`
	ReceivedPaise  int64          `bson:"receivedPaise" json:"receivedPaise"`
	EstimatedPaise int64          `bson:"estimatedPaise" json:"estimatedPaise"`
	ActualPaise    int64          `bson:"actualPaise" json:"actualPaise"`
	AdvancePaise   int64          `bson:"advancePaise" json:"advancePaise"`
	PaidPaise      int64          `bson:"paidPaise" json:"paidPaise"` // advance included
	BalancePaise   int64          `bson:"-" json:"balancePaise"`
	Status         string         `bson:"status" json:"status"`
	PaidBy         *bson.ObjectID `bson:"paidBy" json:"paidBy"`
	PaymentMode    string         `bson:"paymentMode" json:"paymentMode"`
	Date           *time.Time     `bson:"date" json:"date"`
	DueDate        *time.Time     `bson:"dueDate" json:"dueDate"`
	Notes          string         `bson:"notes" json:"notes"`
}

// total is what the expense costs: the actual amount, or the estimate while there is no actual.
func (e Expense) total() int64 {
	if e.ActualPaise > 0 {
		return e.ActualPaise
	}
	return e.EstimatedPaise
}

func (e Expense) balance() int64 { return max(0, e.total()-e.PaidPaise) }

var expenseFields = map[string]field{
	"item": name, "categoryId": ref, "vendorId": ref, "paidBy": ref,
	"event":          oneOf("wedding", "reception", "both"),
	"status":         oneOf("planned", "booked", "partially_paid", "paid"),
	"paymentMode":    nullable(paymentMode),
	"estimatedPaise": paise, "actualPaise": paise, "advancePaise": paise, "paidPaise": paise,
	"date": date, "dueDate": date, "notes": text,
}

// number reads a stored or incoming amount; the Node app stored numbers as doubles or int32.
func number(v any) int64 {
	switch n := v.(type) {
	case int64:
		return n
	case int32:
		return int64(n)
	case float64:
		return int64(n)
	}
	return 0
}

// derive keeps paid at least the advance, and the status in step with the money unless the caller sets it.
func derive(c change, old bson.M) error {
	merged := func(k string) int64 {
		if v, sent := c.set[k]; sent {
			return number(v)
		}
		return number(old[k])
	}
	has := func(keys ...string) bool {
		for _, k := range keys {
			if _, ok := c.set[k]; ok {
				return true
			}
		}
		return false
	}
	if has("advancePaise", "paidPaise") {
		c.set["paidPaise"] = max(merged("paidPaise"), merged("advancePaise"))
	}
	if has("status") || !has("paidPaise", "actualPaise", "estimatedPaise") {
		return nil
	}
	status, _ := old["status"].(string)
	total, paid := merged("actualPaise"), merged("paidPaise")
	if total == 0 {
		total = merged("estimatedPaise")
	}
	switch {
	case total > 0 && paid >= total:
		status = "paid"
	case paid > 0:
		status = "partially_paid"
	case status == "paid" || status == "partially_paid":
		status = "booked"
	case status == "":
		status = "planned"
	}
	c.set["status"] = status
	return nil
}

func (s store) expenses() resource[Expense] {
	return resource[Expense]{
		store: s, coll: "expenses", noun: "expense", required: "item", fields: expenseFields,
		sort: bson.D{{Key: "date", Value: -1}, {Key: "createdAt", Value: -1}},
		defaults: bson.M{"event": "wedding", "status": "planned", "kind": "expense", "notes": "",
			"estimatedPaise": 0, "actualPaise": 0, "advancePaise": 0, "paidPaise": 0, "receivedPaise": 0},
		prepare: derive,
		// Receipts outlive the expense; they go back to the unlinked list.
		beforeDelete: func(ctx context.Context, id bson.ObjectID) error {
			_, err := s.db.Collection("receipts").UpdateMany(ctx, bson.M{"expenseId": id}, bson.M{"$unset": bson.M{"expenseId": 1}})
			return err
		},
		finish: func(_ context.Context, rows []Expense) error {
			for i := range rows {
				rows[i].BalancePaise = rows[i].balance()
			}
			return nil
		},
	}
}
