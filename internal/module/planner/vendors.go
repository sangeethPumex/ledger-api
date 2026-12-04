package planner

import (
	"context"

	"go.mongodb.org/mongo-driver/v2/bson"
)

type Vendor struct {
	ID          bson.ObjectID  `bson:"_id" json:"id"`
	Name        string         `bson:"name" json:"name"`
	CategoryID  *bson.ObjectID `bson:"categoryId" json:"categoryId"`
	Events      []string       `bson:"events" json:"events"`
	ContactName string         `bson:"contactName" json:"contactName"`
	Phone       string         `bson:"phone" json:"phone"`
	Whatsapp    string         `bson:"whatsapp" json:"whatsapp"`
	Email       string         `bson:"email" json:"email"`
	Website     string         `bson:"website" json:"website"`
	Instagram   string         `bson:"instagram" json:"instagram"`
	Status      string         `bson:"status" json:"status"`
	Rating      int64          `bson:"rating" json:"rating"`
	Notes       string         `bson:"notes" json:"notes"`

	// Summed from the expenses that point at the vendor.
	TotalPaise   int64 `bson:"-" json:"totalPaise"`
	PaidPaise    int64 `bson:"-" json:"paidPaise"`
	BalancePaise int64 `bson:"-" json:"balancePaise"`
}

var vendorFields = map[string]field{
	"name": name, "categoryId": ref, "events": eventList,
	"contactName": text, "phone": text, "whatsapp": text, "website": text, "instagram": text, "notes": text,
	"email":  email,
	"status": oneOf("considering", "shortlisted", "booked", "rejected"),
	"rating": value(func(n int64) bool { return n >= 0 && n <= 5 }),
}

func (s store) vendors() resource[Vendor] {
	return resource[Vendor]{
		store: s, coll: "vendors", noun: "vendor", required: "name", fields: vendorFields,
		sort: bson.D{{Key: "name", Value: 1}},
		defaults: bson.M{"events": []string{}, "status": "considering", "rating": 0, "contactName": "", "phone": "",
			"whatsapp": "", "email": "", "website": "", "instagram": "", "notes": ""},
		finish: s.vendorTotals,
		beforeDelete: func(ctx context.Context, id bson.ObjectID) error {
			n, err := s.db.Collection("expenses").CountDocuments(ctx, bson.M{"vendorId": id})
			if err == nil && n > 0 {
				return problem{409, "This vendor has linked expenses. Unlink or delete them first."}
			}
			return err
		},
	}
}

func (s store) vendorTotals(ctx context.Context, rows []Vendor) error {
	ids := make([]bson.ObjectID, len(rows))
	at := map[bson.ObjectID]*Vendor{}
	for i := range rows {
		ids[i], at[rows[i].ID] = rows[i].ID, &rows[i]
		if rows[i].Events == nil {
			rows[i].Events = []string{}
		}
	}
	var expenses []Expense
	if err := s.all(ctx, "expenses", bson.M{"vendorId": bson.M{"$in": ids}}, bson.D{}, &expenses); err != nil {
		return err
	}
	for _, e := range expenses {
		v := at[*e.VendorID]
		v.TotalPaise += e.total()
		v.PaidPaise += e.PaidPaise
	}
	for _, v := range at {
		v.BalancePaise = max(0, v.TotalPaise-v.PaidPaise)
	}
	return nil
}
