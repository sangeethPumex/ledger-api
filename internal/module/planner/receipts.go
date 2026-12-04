package planner

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"

	"ledger-backend/internal/httpx"
)

// Files is the private bucket receipts live in; the browser uploads and views through short-lived signed URLs.
type Files interface {
	UploadURL(ctx context.Context, key, mime string, size int64) (string, error)
	ViewURL(ctx context.Context, key string) (string, error)
	// Head reports an uploaded object; found is false when there is none.
	Head(ctx context.Context, key string) (size int64, mime string, found bool, err error)
	Delete(ctx context.Context, keys ...string) error
}

type Receipt struct {
	ID        bson.ObjectID  `bson:"_id" json:"id"`
	S3Key     string         `bson:"s3Key" json:"-"`
	FileName  string         `bson:"fileName" json:"fileName"`
	MimeType  string         `bson:"mimeType" json:"mimeType"`
	SizeBytes int64          `bson:"sizeBytes" json:"sizeBytes"`
	ExpenseID *bson.ObjectID `bson:"expenseId" json:"expenseId"`
	CreatedAt time.Time      `bson:"createdAt" json:"createdAt"`
}

const maxReceipt = 15 << 20

var receiptTypes = []string{"image/jpeg", "image/png", "image/webp", "image/heic", "image/heif", "application/pdf"}

var unsafeName = regexp.MustCompile(`[^a-zA-Z0-9._-]+`)

type receiptBox struct {
	resource[Receipt]
	files Files
}

func (s store) receipts(files Files) receiptBox {
	return receiptBox{resource[Receipt]{
		store: s, coll: "receipts", noun: "receipt", fields: map[string]field{"expenseId": ref},
		sort:     bson.D{{Key: "createdAt", Value: -1}},
		defaults: bson.M{"aiStatus": "none"},
		prepare: func(c change, _ bson.M) error {
			id, ok := c.set["expenseId"].(bson.ObjectID)
			if !ok {
				return nil
			}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			n, err := s.db.Collection("expenses").CountDocuments(ctx, bson.M{"_id": id})
			if err == nil && n == 0 {
				return problem{404, "expense not found"}
			}
			return err
		},
		saved: s.linkReceipt,
	}, files}
}

// linkReceipt keeps expenses.receiptIds matching the receipt's own expenseId.
func (s store) linkReceipt(ctx context.Context, r Receipt) error {
	expenses := s.db.Collection("expenses")
	if _, err := expenses.UpdateMany(ctx, bson.M{"receiptIds": r.ID, "_id": bson.M{"$ne": r.ExpenseID}},
		bson.M{"$pull": bson.M{"receiptIds": r.ID}}); err != nil {
		return err
	}
	if r.ExpenseID == nil {
		return nil
	}
	_, err := expenses.UpdateByID(ctx, *r.ExpenseID, bson.M{"$addToSet": bson.M{"receiptIds": r.ID}})
	return err
}

func (b receiptBox) ready() error {
	if b.files == nil {
		return problem{503, "file storage is not set up: S3_BUCKET_WEDDING is missing"}
	}
	return nil
}

func (b receiptBox) uploadURL(w http.ResponseWriter, r *http.Request, _ Person) error {
	var in struct {
		FileName  string `json:"fileName"`
		MimeType  string `json:"mimeType"`
		SizeBytes int64  `json:"sizeBytes"`
	}
	if !httpx.Decode(w, r, &in) {
		return nil
	}
	switch {
	case strings.TrimSpace(in.FileName) == "":
		return invalid("fileName is required")
	case !slices.Contains(receiptTypes, in.MimeType):
		return invalid("Unsupported file type")
	case in.SizeBytes < 1 || in.SizeBytes > maxReceipt:
		return invalid("File is empty or larger than 15 MB")
	}
	if err := b.ready(); err != nil {
		return err
	}
	safe := unsafeName.ReplaceAllString(strings.TrimSpace(in.FileName), "_")
	key := fmt.Sprintf("receipts/%d/%s-%s", time.Now().Year(), bson.NewObjectID().Hex(), safe[max(0, len(safe)-80):])
	url, err := b.files.UploadURL(r.Context(), key, in.MimeType, in.SizeBytes)
	if err != nil {
		return err
	}
	writeJSON(w, 200, map[string]string{"uploadUrl": url, "s3Key": key})
	return nil
}

// record saves a finished upload. Size and type come from the bucket, not from the caller.
func (b receiptBox) record(w http.ResponseWriter, r *http.Request, me Person) error {
	in, ok := body(w, r)
	if !ok {
		return nil
	}
	c := newChange()
	if err := c.add("", in, map[string]field{"s3Key": name, "fileName": name, "expenseId": ref}); err != nil {
		return err
	}
	key, _ := c.set["s3Key"].(string)
	if !strings.HasPrefix(key, "receipts/") || c.set["fileName"] == nil {
		return invalid("s3Key and fileName are required")
	}
	if err := b.ready(); err != nil {
		return err
	}
	ctx := r.Context()
	if err := b.prepare(c, nil); err != nil {
		return err
	}
	// One record per object, or deleting one would take the file from the other.
	if n, err := b.c().CountDocuments(ctx, bson.M{"s3Key": key}); err != nil {
		return err
	} else if n > 0 {
		return problem{409, "This upload is already recorded"}
	}
	size, mime, found, err := b.files.Head(ctx, key)
	if err != nil {
		return err
	}
	if !found {
		return invalid("Upload not found. Please try again.")
	}
	if size > maxReceipt || !slices.Contains(receiptTypes, mime) {
		return invalid("That file is too large or not a supported type")
	}
	c.set["sizeBytes"], c.set["mimeType"], c.set["uploadedBy"] = size, mime, me.ID
	doc := b.insert(me, c.set)
	if _, err := b.c().InsertOne(ctx, doc); err != nil {
		return err
	}
	return b.reply(w, r, 201, b.c().FindOne(ctx, bson.M{"_id": doc["_id"]}))
}

func (b receiptBox) find(w http.ResponseWriter, r *http.Request) (Receipt, bool, error) {
	var out Receipt
	id, ok := httpx.PathID(w, r)
	if !ok {
		return out, false, nil
	}
	if err := b.ready(); err != nil {
		return out, false, err
	}
	err := b.c().FindOne(r.Context(), bson.M{"_id": id}).Decode(&out)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return out, false, b.notFound()
	}
	return out, err == nil, err
}

func (b receiptBox) viewURL(w http.ResponseWriter, r *http.Request, _ Person) error {
	rec, ok, err := b.find(w, r)
	if !ok {
		return err
	}
	url, err := b.files.ViewURL(r.Context(), rec.S3Key)
	if err != nil {
		return err
	}
	writeJSON(w, 200, map[string]string{"url": url, "mimeType": rec.MimeType})
	return nil
}

// delete removes the file first: if that fails the record stays and deleting again finishes the job.
func (b receiptBox) delete(w http.ResponseWriter, r *http.Request, _ Person) error {
	rec, ok, err := b.find(w, r)
	if !ok {
		return err
	}
	if err := b.files.Delete(r.Context(), rec.S3Key); err != nil {
		return err
	}
	rec.ExpenseID = nil
	if err := b.linkReceipt(r.Context(), rec); err != nil {
		return err
	}
	if _, err := b.c().DeleteOne(r.Context(), bson.M{"_id": rec.ID}); err != nil {
		return err
	}
	writeJSON(w, 200, map[string]string{"id": rec.ID.Hex()})
	return nil
}
