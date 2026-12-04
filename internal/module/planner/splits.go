package planner

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"ledger-backend/internal/httpx"
)

type SplitItem struct {
	Label       string `bson:"label" json:"label"`
	ForName     string `bson:"forName" json:"forName"`
	AmountPaise int64  `bson:"amountPaise" json:"amountPaise"`
	OwedBy      string `bson:"owedBy" json:"owedBy"` // blank: the payer absorbs it
}

type Repayment struct {
	ID                bson.ObjectID  `bson:"_id" json:"id"`
	FromName          string         `bson:"fromName" json:"fromName"`
	AmountPaise       int64          `bson:"amountPaise" json:"amountPaise"`
	WriteOffPaise     int64          `bson:"writeOffPaise" json:"writeOffPaise"` // shortfall the payer forgave
	Date              *time.Time     `bson:"date" json:"date"`
	Mode              string         `bson:"mode,omitempty" json:"mode"`
	IncomingExpenseID *bson.ObjectID `bson:"incomingExpenseId,omitempty" json:"incomingExpenseId"`
}

type Balance struct {
	Name             string `json:"name"`
	OwedPaise        int64  `json:"owedPaise"`
	RepaidPaise      int64  `json:"repaidPaise"`
	WriteOffPaise    int64  `json:"writeOffPaise"`
	OutstandingPaise int64  `json:"outstandingPaise"`
}

type Split struct {
	ID         bson.ObjectID  `bson:"_id" json:"id"`
	Title      string         `bson:"title" json:"title"`
	Event      string         `bson:"event" json:"event"`
	Date       *time.Time     `bson:"date" json:"date"`
	PaidBy     *bson.ObjectID `bson:"paidBy" json:"paidBy"`
	TotalPaise int64          `bson:"totalPaise" json:"totalPaise"`
	ExpenseID  *bson.ObjectID `bson:"expenseId" json:"expenseId"`
	Notes      string         `bson:"notes" json:"notes"`
	Items      []SplitItem    `bson:"items" json:"items"`
	Repayments []Repayment    `bson:"repayments" json:"repayments"`
	Balances   []Balance      `bson:"-" json:"balances"`
}

// balances is, per person (names compared without case), what they owe, paid back, were forgiven and still owe.
func balances(items []SplitItem, repayments []Repayment) []Balance {
	out := []Balance{}
	at := map[string]int{}
	key := func(s string) string { return strings.ToLower(strings.TrimSpace(s)) }
	for _, i := range items {
		k := key(i.OwedBy)
		if k == "" {
			continue
		}
		n, ok := at[k]
		if !ok {
			n, at[k] = len(out), len(out)
			out = append(out, Balance{Name: strings.TrimSpace(i.OwedBy)})
		}
		out[n].OwedPaise += i.AmountPaise
	}
	for _, r := range repayments {
		if n, ok := at[key(r.FromName)]; ok {
			out[n].RepaidPaise += r.AmountPaise
			out[n].WriteOffPaise += r.WriteOffPaise
		}
	}
	for i := range out {
		out[i].OutstandingPaise = max(0, out[i].OwedPaise-out[i].RepaidPaise-out[i].WriteOffPaise)
	}
	return out
}

func splitItems(raw json.RawMessage) (any, bool) {
	var v []SplitItem
	if isNull(raw) || json.Unmarshal(raw, &v) != nil {
		return nil, false
	}
	for i := range v {
		v[i].Label, v[i].ForName, v[i].OwedBy = strings.TrimSpace(v[i].Label), strings.TrimSpace(v[i].ForName), strings.TrimSpace(v[i].OwedBy)
		if v[i].Label == "" || v[i].AmountPaise < 0 {
			return nil, false
		}
	}
	return v, true
}

var splitFields = map[string]field{
	"title": name, "event": oneOf("wedding", "reception", "both"), "date": date, "paidBy": ref,
	"totalPaise": paise, "expenseId": ref, "items": splitItems, "notes": text,
}

// billTotal keeps the bill at least the sum of its items: left empty it becomes the sum, set too small it is refused.
func billTotal(c change, old bson.M) error {
	var before Split
	if len(old) > 0 {
		raw, err := bson.Marshal(old)
		if err != nil {
			return err
		}
		if err := bson.Unmarshal(raw, &before); err != nil {
			return err
		}
	}
	items, ok := c.set["items"].([]SplitItem)
	if !ok {
		items = before.Items
	}
	var sum int64
	for _, i := range items {
		sum += i.AmountPaise
	}
	total, sent := c.set["totalPaise"].(int64)
	if !sent {
		total = before.TotalPaise
	}
	if total < sum {
		if sent && total > 0 {
			return invalid("Items add up to more than the bill total")
		}
		c.set["totalPaise"] = sum
	}
	return nil
}

type splitBook struct{ resource[Split] }

func (s store) splits() splitBook {
	return splitBook{resource[Split]{
		store: s, coll: "splits", noun: "split", required: "title", fields: splitFields,
		sort:     bson.D{{Key: "date", Value: -1}, {Key: "createdAt", Value: -1}},
		defaults: bson.M{"event": "wedding", "totalPaise": 0, "notes": "", "items": bson.A{}, "repayments": bson.A{}},
		prepare:  billTotal,
		finish: func(_ context.Context, rows []Split) error {
			for i := range rows {
				if rows[i].Items == nil {
					rows[i].Items = []SplitItem{}
				}
				if rows[i].Repayments == nil {
					rows[i].Repayments = []Repayment{}
				}
				rows[i].Balances = balances(rows[i].Items, rows[i].Repayments)
			}
			return nil
		},
		// Paybacks exist only because of the split.
		beforeDelete: func(ctx context.Context, id bson.ObjectID) error {
			_, err := s.db.Collection("expenses").DeleteMany(ctx, bson.M{"splitId": id})
			return err
		},
	}}
}

func (s splitBook) repay(w http.ResponseWriter, r *http.Request, me Person) error {
	id, ok := httpx.PathID(w, r)
	if !ok {
		return nil
	}
	in, ok := body(w, r)
	if !ok {
		return nil
	}
	c := newChange()
	if err := c.add("", in, map[string]field{"fromName": name, "amountPaise": paise, "settle": boolean, "date": date,
		"mode": nullable(paymentMode)}); err != nil {
		return err
	}
	from, _ := c.set["fromName"].(string)
	amount, sent := c.set["amountPaise"].(int64)
	if from == "" || !sent {
		return invalid("fromName and amountPaise are required")
	}

	ctx := r.Context()
	raw, err := s.c().FindOne(ctx, bson.M{"_id": id}).Raw()
	if errors.Is(err, mongo.ErrNoDocuments) {
		return s.notFound()
	} else if err != nil {
		return err
	}
	var split Split
	var stamp struct {
		UpdatedAt any `bson:"updatedAt"`
	}
	if err := errors.Join(bson.Unmarshal(raw, &split), bson.Unmarshal(raw, &stamp)); err != nil {
		return err
	}
	var owing *Balance
	for _, b := range balances(split.Items, split.Repayments) {
		if strings.EqualFold(b.Name, from) {
			owing = &b
			break
		}
	}
	if owing == nil {
		return invalid(from + " owes nothing on this split")
	}
	if amount > owing.OutstandingPaise {
		return invalid("That is more than they still owe")
	}
	var writeOff int64
	if c.set["settle"] == true {
		writeOff = owing.OutstandingPaise - amount
	}
	if amount == 0 && writeOff == 0 {
		return invalid("Nothing to record")
	}

	at, ok := c.set["date"].(time.Time)
	if !ok {
		at = time.Now().UTC()
	}
	mode, _ := c.set["mode"].(string)
	repayment := Repayment{ID: bson.NewObjectID(), FromName: owing.Name, AmountPaise: amount, WriteOffPaise: writeOff, Date: &at, Mode: mode}
	if amount > 0 {
		incoming := bson.NewObjectID()
		repayment.IncomingExpenseID = &incoming
	}
	// Only if the split has not changed since it was read, so a double click cannot pay it back twice.
	res, err := s.c().UpdateOne(ctx, bson.M{"_id": id, "updatedAt": stamp.UpdatedAt},
		bson.M{"$push": bson.M{"repayments": repayment}, "$set": bson.M{"updatedBy": me.ID, "updatedAt": time.Now().UTC()}})
	if err != nil {
		return err
	}
	if res.MatchedCount == 0 {
		return problem{409, "This split just changed. Check it and try again."}
	}
	if repayment.IncomingExpenseID != nil {
		if err := s.incoming(ctx, me, split, repayment); err != nil {
			if _, undo := s.c().UpdateByID(context.WithoutCancel(ctx), id,
				bson.M{"$pull": bson.M{"repayments": bson.M{"_id": repayment.ID}}}); undo != nil {
				return errors.Join(err, undo)
			}
			return err
		}
	}
	return s.reply(w, r, 201, s.c().FindOne(ctx, bson.M{"_id": id}))
}

// incoming records the money received as an expense row that offsets what was spent.
func (s splitBook) incoming(ctx context.Context, me Person, split Split, r Repayment) error {
	set := bson.M{"item": r.FromName + " paid back: " + split.Title, "kind": "incoming", "receivedPaise": r.AmountPaise,
		"status": "paid", "date": *r.Date, "splitId": split.ID}
	if split.Event != "" {
		set["event"] = split.Event
	}
	if split.PaidBy != nil {
		set["paidBy"] = *split.PaidBy
	}
	if r.Mode != "" {
		set["paymentMode"] = r.Mode
	}
	if split.ExpenseID != nil { // the payback takes the category of the bill's expense
		var linked Expense
		switch err := s.db.Collection("expenses").FindOne(ctx, bson.M{"_id": *split.ExpenseID}).Decode(&linked); {
		case err == nil && linked.CategoryID != nil:
			set["categoryId"] = *linked.CategoryID
		case err != nil && !errors.Is(err, mongo.ErrNoDocuments):
			return err
		}
	}
	expenses := s.store.expenses()
	doc := expenses.insert(me, set)
	doc["_id"] = *r.IncomingExpenseID
	_, err := expenses.c().InsertOne(ctx, doc)
	return err
}

func (s splitBook) unrepay(w http.ResponseWriter, r *http.Request, me Person) error {
	id, ok := httpx.PathID(w, r)
	if !ok {
		return nil
	}
	rid, err := bson.ObjectIDFromHex(r.PathValue("repaymentId"))
	if err != nil {
		return invalid("invalid id")
	}
	ctx := r.Context()
	var split Split
	err = s.c().FindOne(ctx, bson.M{"_id": id, "repayments._id": rid}).Decode(&split)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return problem{404, "repayment not found"}
	} else if err != nil {
		return err
	}
	// The money row goes first: if the second step fails, undoing again finishes the job.
	for _, p := range split.Repayments {
		if p.ID == rid && p.IncomingExpenseID != nil {
			if _, err := s.db.Collection("expenses").DeleteOne(ctx, bson.M{"_id": *p.IncomingExpenseID}); err != nil {
				return err
			}
		}
	}
	return s.reply(w, r, 200, s.c().FindOneAndUpdate(ctx, bson.M{"_id": id},
		bson.M{"$pull": bson.M{"repayments": bson.M{"_id": rid}}, "$set": bson.M{"updatedBy": me.ID, "updatedAt": time.Now().UTC()}},
		options.FindOneAndUpdate().SetReturnDocument(options.After)))
}
