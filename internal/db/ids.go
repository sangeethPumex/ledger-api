package db

import (
	"github.com/jackc/pgx/v5/pgtype"
	"go.mongodb.org/mongo-driver/v2/bson"
)

// Ids are stored as 24 hex characters. These wrappers let bson.ObjectID, which the app and its JSON already use, go to and from
// those columns without converting at every call.
//
// ponytail: this is the last thing the services need from the Mongo driver; swap in a local ObjectID type when the module goes.

type textID bson.ObjectID

func (t textID) TextValue() (pgtype.Text, error) {
	return pgtype.Text{String: bson.ObjectID(t).Hex(), Valid: true}, nil
}

type scanID bson.ObjectID

func (s *scanID) ScanText(v pgtype.Text) error {
	if !v.Valid {
		*s = scanID{}
		return nil
	}
	id, err := bson.ObjectIDFromHex(v.String)
	*s = scanID(id)
	return err
}

type encodeID struct{ next pgtype.EncodePlan }

func (p *encodeID) SetNext(n pgtype.EncodePlan) { p.next = n }
func (p *encodeID) Encode(v any, buf []byte) ([]byte, error) {
	return p.next.Encode(textID(v.(bson.ObjectID)), buf)
}

type scanPlan struct{ next pgtype.ScanPlan }

func (p *scanPlan) SetNext(n pgtype.ScanPlan) { p.next = n }
func (p *scanPlan) Scan(src []byte, dst any) error {
	return p.next.Scan(src, (*scanID)(dst.(*bson.ObjectID)))
}

func registerIDs(m *pgtype.Map) {
	encode := func(v any) (pgtype.WrappedEncodePlanNextSetter, any, bool) {
		if id, ok := v.(bson.ObjectID); ok {
			return &encodeID{}, textID(id), true
		}
		return nil, nil, false
	}
	scan := func(dst any) (pgtype.WrappedScanPlanNextSetter, any, bool) {
		if id, ok := dst.(*bson.ObjectID); ok {
			return &scanPlan{}, (*scanID)(id), true
		}
		return nil, nil, false
	}
	// First in line: pgx would otherwise treat the 12 bytes as an array.
	m.TryWrapEncodePlanFuncs = append([]pgtype.TryWrapEncodePlanFunc{encode}, m.TryWrapEncodePlanFuncs...)
	m.TryWrapScanPlanFuncs = append([]pgtype.TryWrapScanPlanFunc{scan}, m.TryWrapScanPlanFuncs...)
}
