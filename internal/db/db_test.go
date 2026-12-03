package db_test

import (
	"context"
	"testing"

	"go.mongodb.org/mongo-driver/v2/bson"

	"ledger-backend/internal/db"
	"ledger-backend/internal/db/dbtest"
)

// Ids make the round trip, and one user's row can neither be seen as nor pointed at by another's.
func TestIDsAndOwnership(t *testing.T) {
	a, b := dbtest.New(t), dbtest.New(t)
	ctx := context.Background()
	cat, vendor := bson.NewObjectID(), bson.NewObjectID()
	if _, err := a.Exec(ctx, `INSERT INTO ledger.categories (user_id, id, name) VALUES ($1, $2, 'Food')`, a.UserID, cat); err != nil {
		t.Fatal(err)
	}
	_, err := b.Exec(ctx, `INSERT INTO ledger.vendors (user_id, id, name, category_id) VALUES ($1, $2, 'x', $3)`, b.UserID, vendor, &cat)
	if !db.IsMissingRef(err) {
		t.Fatalf("another user's category: got %v", err)
	}
	if _, err := a.Exec(ctx, `INSERT INTO ledger.vendors (user_id, id, name, category_id) VALUES ($1, $2, 'x', $3)`, a.UserID, vendor, (*bson.ObjectID)(nil)); err != nil {
		t.Fatal(err)
	}
	type row struct {
		ID         bson.ObjectID  `db:"id"`
		CategoryID *bson.ObjectID `db:"category_id"`
	}
	got, err := db.Get[row](ctx, a, `SELECT id, category_id FROM ledger.vendors WHERE user_id = $1 AND id = ANY($2)`, a.UserID, []bson.ObjectID{vendor})
	if err != nil || got.ID != vendor || got.CategoryID != nil {
		t.Fatalf("%v %+v", err, got)
	}
	if err := a.One(ctx, `UPDATE ledger.vendors SET category_id = $3 WHERE user_id = $1 AND id = $2`, a.UserID, vendor, cat); err != nil {
		t.Fatal(err)
	}
	got, err = db.Get[row](ctx, a, `SELECT id, category_id FROM ledger.vendors WHERE user_id = $1 AND id = $2`, a.UserID, vendor)
	if err != nil || got.CategoryID == nil || *got.CategoryID != cat {
		t.Fatalf("%v %+v", err, got)
	}
	if err := b.One(ctx, `DELETE FROM ledger.vendors WHERE user_id = $1 AND id = $2`, b.UserID, vendor); err != db.ErrNotFound {
		t.Fatalf("another user's delete: %v", err)
	}
}
