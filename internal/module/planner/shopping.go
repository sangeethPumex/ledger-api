package planner

import (
	"context"
	"errors"
	"net/http"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"

	"ledger-backend/internal/httpx"
)

type ShoppingItem struct {
	ID             bson.ObjectID  `bson:"_id" json:"id"`
	Name           string         `bson:"name" json:"name"`
	Category       string         `bson:"category" json:"category"`
	ForWhom        string         `bson:"forWhom" json:"forWhom"`
	Event          string         `bson:"event" json:"event"`
	EstimatedPaise int64          `bson:"estimatedPaise" json:"estimatedPaise"`
	ActualPaise    int64          `bson:"actualPaise" json:"actualPaise"`
	Store          string         `bson:"store" json:"store"`
	Link           string         `bson:"link" json:"link"`
	ImageURL       string         `bson:"imageUrl" json:"imageUrl"`
	Status         string         `bson:"status" json:"status"`
	Notes          string         `bson:"notes" json:"notes"`
	ExpenseID      *bson.ObjectID `bson:"expenseId" json:"expenseId"`
}

// shoppingCategories maps a shopping category to the expense category it is filed under.
var shoppingCategories = map[string]string{
	"attire": "Attire", "jewellery": "Jewellery", "return_gifts": "Return Gifts",
	"decor": "Decor", "beauty": "Makeup & Beauty", "other": "Miscellaneous",
}

var shoppingFields = map[string]field{
	"name": name, "category": value(func(v string) bool { return shoppingCategories[v] != "" }),
	"forWhom": text, "event": oneOf("wedding", "reception", "both"), "estimatedPaise": paise, "actualPaise": paise,
	"store": text, "link": text, "imageUrl": text, "status": oneOf("to_buy", "ordered", "bought"), "notes": text,
}

type shoppingList struct{ resource[ShoppingItem] }

func (s store) shopping() shoppingList {
	return shoppingList{resource[ShoppingItem]{
		store: s, coll: "shopping", noun: "shopping item", required: "name", fields: shoppingFields,
		sort: bson.D{{Key: "status", Value: 1}, {Key: "name", Value: 1}},
		defaults: bson.M{"category": "other", "forWhom": "", "event": "wedding", "estimatedPaise": 0, "actualPaise": 0,
			"store": "", "link": "", "imageUrl": "", "status": "to_buy", "notes": ""},
	}}
}

// convert turns an item into a linked, fully paid expense and marks it bought.
func (s shoppingList) convert(w http.ResponseWriter, r *http.Request, me Person) error {
	id, ok := httpx.PathID(w, r)
	if !ok {
		return nil
	}
	in, ok := body(w, r)
	if !ok {
		return nil
	}
	c := newChange()
	if err := c.add("", in, map[string]field{"categoryId": ref}); err != nil {
		return err
	}
	ctx := r.Context()
	// Claim the item first, so two clicks cannot make two expenses.
	expenseID := bson.NewObjectID()
	var item ShoppingItem
	err := s.c().FindOneAndUpdate(ctx, bson.M{"_id": id, "expenseId": nil},
		bson.M{"$set": bson.M{"expenseId": expenseID, "status": "bought", "updatedBy": me.ID, "updatedAt": time.Now().UTC()}}).Decode(&item)
	if errors.Is(err, mongo.ErrNoDocuments) {
		if n, err := s.c().CountDocuments(ctx, bson.M{"_id": id}); err != nil {
			return err
		} else if n == 0 {
			return s.notFound()
		}
		return problem{409, "This item is already linked to an expense"}
	} else if err != nil {
		return err
	}
	expense, err := s.expense(ctx, me, item, expenseID, c.set["categoryId"])
	if err != nil {
		if _, undo := s.c().UpdateByID(context.WithoutCancel(ctx), id,
			bson.M{"$set": bson.M{"status": item.Status}, "$unset": bson.M{"expenseId": 1}}); undo != nil {
			return errors.Join(err, undo)
		}
		return err
	}
	item.Status, item.ExpenseID = "bought", &expenseID
	writeJSON(w, 201, map[string]any{"item": item, "expense": expense})
	return nil
}

func (s shoppingList) expense(ctx context.Context, me Person, item ShoppingItem, id bson.ObjectID, categoryID any) (Expense, error) {
	var out Expense
	if categoryID == nil {
		var cat Category
		wanted, ok := shoppingCategories[item.Category]
		if !ok {
			wanted = shoppingCategories["other"]
		}
		switch err := s.db.Collection("categories").FindOne(ctx, bson.M{"name": wanted}).Decode(&cat); {
		case err == nil:
			categoryID = cat.ID
		case !errors.Is(err, mongo.ErrNoDocuments):
			return out, err
		}
	}
	amount := item.ActualPaise
	if amount == 0 {
		amount = item.EstimatedPaise
	}
	status := "planned"
	if amount > 0 {
		status = "paid"
	}
	event := item.Event
	if event == "" {
		event = "wedding"
	}
	set := bson.M{"item": item.Name, "event": event, "estimatedPaise": item.EstimatedPaise, "actualPaise": amount,
		"paidPaise": amount, "status": status, "paidBy": me.ID, "date": time.Now().UTC(), "notes": item.Notes, "shoppingItemId": item.ID}
	if categoryID != nil {
		set["categoryId"] = categoryID
	}
	expenses := s.store.expenses()
	doc := expenses.insert(me, set)
	doc["_id"] = id
	if _, err := expenses.c().InsertOne(ctx, doc); err != nil {
		return out, err
	}
	err := expenses.c().FindOne(ctx, bson.M{"_id": id}).Decode(&out)
	out.BalancePaise = out.balance()
	return out, err
}
