package planner

import (
	"context"
	"fmt"

	"go.mongodb.org/mongo-driver/v2/bson"
)

type Category struct {
	ID          bson.ObjectID `bson:"_id" json:"id"`
	Name        string        `bson:"name" json:"name"`
	BudgetPaise int64         `bson:"budgetPaise" json:"budgetPaise"`
	Order       int64         `bson:"order" json:"order"`
	Icon        string        `bson:"icon" json:"icon"`
}

var categoryFields = map[string]field{"name": name, "budgetPaise": paise, "order": integer, "icon": text}

func (s store) categories() resource[Category] {
	return resource[Category]{
		store: s, coll: "categories", noun: "category", required: "name", fields: categoryFields,
		sort:         bson.D{{Key: "order", Value: 1}, {Key: "name", Value: 1}},
		defaults:     bson.M{"budgetPaise": 0, "order": 0, "icon": ""},
		beforeDelete: s.categoryInUse,
	}
}

func (s store) categoryInUse(ctx context.Context, id bson.ObjectID) error {
	var used [2]int64
	for i, coll := range []string{"expenses", "vendors"} {
		n, err := s.db.Collection(coll).CountDocuments(ctx, bson.M{"categoryId": id})
		if err != nil {
			return err
		}
		used[i] = n
	}
	if used[0]+used[1] > 0 {
		return problem{409, fmt.Sprintf("Category is in use by %d expense(s) and %d vendor(s). Reassign them first.", used[0], used[1])}
	}
	return nil
}
