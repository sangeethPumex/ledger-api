package planner

import (
	"context"
	"errors"
	"net/http"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"ledger-backend/internal/httpx"
)

// resource is the list/get/create/update/delete set over one collection.
type resource[T any] struct {
	store
	coll, noun, required string
	fields               map[string]field
	sort                 bson.D
	defaults             bson.M
	prepare              func(c change, old bson.M) error           // derived values; old is empty on create
	finish               func(context.Context, []T) error           // computed values on the way out
	beforeDelete         func(context.Context, bson.ObjectID) error // refuses, or cleans up references
	saved                func(context.Context, T) error             // brings other collections in step after a write
}

func (r resource[T]) routes(m map[string]handler) {
	base := "/planner/" + r.coll
	m["GET "+base] = r.list
	m["GET "+base+"/{id}"] = r.get
	m["POST "+base] = r.create
	m["PATCH "+base+"/{id}"] = r.patch
	m["DELETE "+base+"/{id}"] = r.remove
}

func (r resource[T]) c() *mongo.Collection { return r.db.Collection(r.coll) }

func (r resource[T]) notFound() error { return problem{404, r.noun + " not found"} }

func (r resource[T]) done(ctx context.Context, rows []T) error {
	if r.finish == nil {
		return nil
	}
	return r.finish(ctx, rows)
}

func (r resource[T]) reply(w http.ResponseWriter, req *http.Request, status int, res *mongo.SingleResult) error {
	out := make([]T, 1)
	if err := res.Decode(&out[0]); errors.Is(err, mongo.ErrNoDocuments) {
		return r.notFound()
	} else if err != nil {
		return err
	}
	if r.saved != nil && req.Method != http.MethodGet {
		if err := r.saved(req.Context(), out[0]); err != nil {
			return err
		}
	}
	if err := r.done(req.Context(), out); err != nil {
		return err
	}
	httpx.WriteJSON(w, status, out[0])
	return nil
}

func (r resource[T]) list(w http.ResponseWriter, req *http.Request, _ Person) error {
	out := []T{}
	if err := r.all(req.Context(), r.coll, bson.M{}, r.sort, &out); err != nil {
		return err
	}
	if err := r.done(req.Context(), out); err != nil {
		return err
	}
	httpx.WriteJSON(w, 200, out)
	return nil
}

func (r resource[T]) get(w http.ResponseWriter, req *http.Request, _ Person) error {
	id, ok := httpx.PathID(w, req)
	if !ok {
		return nil
	}
	return r.reply(w, req, 200, r.c().FindOne(req.Context(), bson.M{"_id": id}))
}

// read is the checked body; false means stop and return the error, nil when a reply was already sent.
func (r resource[T]) read(w http.ResponseWriter, req *http.Request) (change, bool, error) {
	c := newChange()
	in, ok := body(w, req)
	if !ok {
		return c, false, nil
	}
	err := c.add("", in, r.fields)
	return c, err == nil, err
}

// insert is a new document: defaults, then set, then id and audit fields.
func (r resource[T]) insert(me Person, set bson.M) bson.M {
	now := time.Now().UTC()
	doc := bson.M{"_id": bson.NewObjectID(), "createdBy": me.ID, "updatedBy": me.ID, "createdAt": now, "updatedAt": now}
	for _, m := range []bson.M{r.defaults, set} {
		for k, v := range m {
			doc[k] = v
		}
	}
	return doc
}

func (r resource[T]) create(w http.ResponseWriter, req *http.Request, me Person) error {
	c, ok, err := r.read(w, req)
	if !ok {
		return err
	}
	if r.required != "" && c.set[r.required] == nil {
		return invalid(r.required + " is required")
	}
	if r.prepare != nil {
		if err := r.prepare(c, bson.M{}); err != nil {
			return err
		}
	}
	doc := r.insert(me, c.set)
	if _, err := r.c().InsertOne(req.Context(), doc); err != nil {
		return err
	}
	return r.reply(w, req, 201, r.c().FindOne(req.Context(), bson.M{"_id": doc["_id"]}))
}

func (r resource[T]) patch(w http.ResponseWriter, req *http.Request, me Person) error {
	id, ok := httpx.PathID(w, req)
	if !ok {
		return nil
	}
	c, ok, err := r.read(w, req)
	if !ok {
		return err
	}
	if r.prepare != nil {
		// ponytail: read then write, so two saves of one row at once can derive from stale values.
		old := bson.M{}
		if err := r.c().FindOne(req.Context(), bson.M{"_id": id}).Decode(&old); errors.Is(err, mongo.ErrNoDocuments) {
			return r.notFound()
		} else if err != nil {
			return err
		}
		if err := r.prepare(c, old); err != nil {
			return err
		}
	}
	return r.reply(w, req, 200, r.c().FindOneAndUpdate(req.Context(), bson.M{"_id": id}, c.update(me),
		options.FindOneAndUpdate().SetReturnDocument(options.After)))
}

func (r resource[T]) remove(w http.ResponseWriter, req *http.Request, _ Person) error {
	id, ok := httpx.PathID(w, req)
	if !ok {
		return nil
	}
	if r.beforeDelete != nil {
		if err := r.beforeDelete(req.Context(), id); err != nil {
			return err
		}
	}
	res, err := r.c().DeleteOne(req.Context(), bson.M{"_id": id})
	if err != nil {
		return err
	}
	if res.DeletedCount == 0 {
		return r.notFound()
	}
	httpx.WriteJSON(w, 200, map[string]string{"id": id.Hex()})
	return nil
}
