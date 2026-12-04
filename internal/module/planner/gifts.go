package planner

import "go.mongodb.org/mongo-driver/v2/bson"

type Gift struct {
	ID           bson.ObjectID  `bson:"_id" json:"id"`
	GuestID      *bson.ObjectID `bson:"guestId" json:"guestId"`
	GiverName    string         `bson:"giverName" json:"giverName"`
	Event        string         `bson:"event" json:"event"`
	Type         string         `bson:"type" json:"type"`
	AmountPaise  int64          `bson:"amountPaise" json:"amountPaise"`
	Description  string         `bson:"description" json:"description"`
	ReceivedBy   *bson.ObjectID `bson:"receivedBy" json:"receivedBy"`
	ThankYouSent bool           `bson:"thankYouSent" json:"thankYouSent"`
	Notes        string         `bson:"notes" json:"notes"`
}

var giftFields = map[string]field{
	"guestId": ref, "giverName": text, "event": oneOf("wedding", "reception"),
	"type":        oneOf("cash", "gold", "silver", "item", "voucher", "other"),
	"amountPaise": paise, "description": text, "receivedBy": ref, "thankYouSent": boolean, "notes": text,
}

func (s store) gifts() resource[Gift] {
	return resource[Gift]{
		store: s, coll: "gifts", noun: "gift", fields: giftFields,
		sort: bson.D{{Key: "createdAt", Value: -1}},
		defaults: bson.M{"giverName": "", "event": "wedding", "type": "cash", "amountPaise": 0, "description": "",
			"thankYouSent": false, "notes": ""},
	}
}
