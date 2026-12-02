package statements

import (
	"context"
	"os"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"ledger-backend/internal/module/accounts"
	"ledger-backend/internal/module/categories"
	"ledger-backend/internal/module/transactions"
	"ledger-backend/internal/module/vendors"
)

// Needs a real MongoDB replica set (for the transaction), e.g. MONGODB_TEST_URI=mongodb://localhost:27017/?replicaSet=rs0. Skipped otherwise.
func TestImportTwice(t *testing.T) {
	uri := os.Getenv("MONGODB_TEST_URI")
	if uri == "" {
		t.Skip("MONGODB_TEST_URI not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	client, err := mongo.Connect(options.Client().ApplyURI(uri))
	if err != nil {
		t.Fatal(err)
	}
	db := client.Database("catalyst_statements_test")
	defer db.Drop(context.Background())
	must := func(err error) {
		if err != nil {
			t.Fatal(err)
		}
	}
	// the unique index that stops a row going in twice
	txs := db.Collection(transactions.Collection)
	_, err = txs.Indexes().CreateOne(ctx, mongo.IndexModel{Keys: bson.D{{Key: "raw_id", Value: 1}}, Options: options.Index().SetUnique(true)})
	must(err)
	acc, err := accounts.NewService(ctx, db)
	must(err)
	ven, err := vendors.NewService(ctx, db)
	must(err)
	cat, err := categories.NewService(ctx, db)
	must(err)
	a, err := acc.Create(ctx, accounts.Account{Name: "k", Bank: "Kotak Bank", Last4: "9959"})
	must(err)
	s := NewService(db, acc, ven, cat, "Jane Doe")
	files := []File{{"k.txt", []byte(kotakText)}}
	count := func() int64 {
		n, err := txs.CountDocuments(ctx, bson.M{})
		must(err)
		return n
	}

	rep, err := s.Import(ctx, a.ID, files, "", false, nil)
	must(err)
	if len(rep.Add) != 2 || rep.Applied || count() != 0 {
		t.Fatalf("preview: add %d, applied %v, stored %d", len(rep.Add), rep.Applied, count())
	}
	rep, err = s.Import(ctx, a.ID, files, "", true, nil)
	must(err)
	if !rep.Applied || count() != 2 {
		t.Fatalf("import: applied %v, stored %d", rep.Applied, count())
	}
	rep, err = s.Import(ctx, a.ID, files, "", true, nil)
	must(err)
	if rep.AlreadyThere != 2 || len(rep.Add) != 0 || count() != 2 {
		t.Fatalf("again: there %d, add %d, stored %d", rep.AlreadyThere, len(rep.Add), count())
	}
	// A deleted transaction comes back, over the raw message it left behind.
	_, err = txs.DeleteOne(ctx, bson.M{})
	must(err)
	rep, err = s.Import(ctx, a.ID, files, "", true, nil)
	must(err)
	if len(rep.Add) != 1 || count() != 2 {
		t.Fatalf("after delete: add %d, stored %d", len(rep.Add), count())
	}
}
