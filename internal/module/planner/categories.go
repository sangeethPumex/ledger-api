package planner

import (
	"errors"
	"fmt"
	"net/http"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"ledger-backend/internal/httpx"
)

type Category struct {
	ID          bson.ObjectID `bson:"_id" json:"id"`
	Name        string        `bson:"name" json:"name"`
	BudgetPaise int64         `bson:"budgetPaise" json:"budgetPaise"`
	Order       int64         `bson:"order" json:"order"`
	Icon        string        `bson:"icon" json:"icon"`
}

var categoryFields = map[string]field{"name": name, "budgetPaise": paise, "order": integer, "icon": text}

var errNoCategory = problem{404, "category not found"}

func (s store) listCategories(w http.ResponseWriter, r *http.Request, _ Person) error {
	out := []Category{}
	if err := s.all(r.Context(), "categories", bson.M{}, bson.D{{Key: "order", Value: 1}, {Key: "name", Value: 1}}, &out); err != nil {
		return err
	}
	httpx.WriteJSON(w, 200, out)
	return nil
}

func (s store) category(w http.ResponseWriter, r *http.Request, status int, res *mongo.SingleResult) error {
	var out Category
	if err := res.Decode(&out); errors.Is(err, mongo.ErrNoDocuments) {
		return errNoCategory
	} else if err != nil {
		return err
	}
	httpx.WriteJSON(w, status, out)
	return nil
}

func (s store) getCategory(w http.ResponseWriter, r *http.Request, _ Person) error {
	id, ok := httpx.PathID(w, r)
	if !ok {
		return nil
	}
	return s.category(w, r, 200, s.db.Collection("categories").FindOne(r.Context(), bson.M{"_id": id}))
}

func (s store) createCategory(w http.ResponseWriter, r *http.Request, me Person) error {
	in, ok := body(w, r)
	if !ok {
		return nil
	}
	c := newChange()
	if err := c.add("", in, categoryFields); err != nil {
		return err
	}
	if c.set["name"] == nil {
		return invalid("name is required")
	}
	now := time.Now().UTC()
	doc := bson.M{"_id": bson.NewObjectID(), "budgetPaise": 0, "order": 0, "icon": "",
		"createdBy": me.ID, "updatedBy": me.ID, "createdAt": now, "updatedAt": now}
	for k, v := range c.set {
		doc[k] = v
	}
	if _, err := s.db.Collection("categories").InsertOne(r.Context(), doc); err != nil {
		return err
	}
	return s.category(w, r, 201, s.db.Collection("categories").FindOne(r.Context(), bson.M{"_id": doc["_id"]}))
}

func (s store) patchCategory(w http.ResponseWriter, r *http.Request, me Person) error {
	id, ok := httpx.PathID(w, r)
	if !ok {
		return nil
	}
	in, ok := body(w, r)
	if !ok {
		return nil
	}
	c := newChange()
	if err := c.add("", in, categoryFields); err != nil {
		return err
	}
	return s.category(w, r, 200, s.db.Collection("categories").FindOneAndUpdate(r.Context(), bson.M{"_id": id}, c.update(me),
		options.FindOneAndUpdate().SetReturnDocument(options.After)))
}

func (s store) deleteCategory(w http.ResponseWriter, r *http.Request, _ Person) error {
	id, ok := httpx.PathID(w, r)
	if !ok {
		return nil
	}
	var used [2]int64
	for i, coll := range []string{"expenses", "vendors"} {
		n, err := s.db.Collection(coll).CountDocuments(r.Context(), bson.M{"categoryId": id})
		if err != nil {
			return err
		}
		used[i] = n
	}
	if used[0]+used[1] > 0 {
		return problem{409, fmt.Sprintf("Category is in use by %d expense(s) and %d vendor(s). Reassign them first.", used[0], used[1])}
	}
	res, err := s.db.Collection("categories").DeleteOne(r.Context(), bson.M{"_id": id})
	if err != nil {
		return err
	}
	if res.DeletedCount == 0 {
		return errNoCategory
	}
	httpx.WriteJSON(w, 200, map[string]string{"id": id.Hex()})
	return nil
}
