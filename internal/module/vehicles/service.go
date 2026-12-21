package vehicles

import (
	"ledger-backend/internal/activity"
	"context"
	"errors"
	"fmt"
	"github.com/jackc/pgx/v5"
	"io"
	"ledger-backend/internal/db"
	"log"
	"regexp"
	"slices"
	"strings"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"ledger-backend/internal/cwlog"
	"ledger-backend/internal/ist"
	"ledger-backend/internal/module/brainjogger"
)

var ErrNoStore = errors.New("file storage is not set up")

type Service struct {
	db    *db.DB
	files *Store // nil when no bucket is configured
	push  *brainjogger.Service
}

func NewService(d *db.DB, files *Store, push *brainjogger.Service) *Service {
	return &Service{db: d, files: files, push: push}
}

const (
	vehicleColumns = `id, kind, name, make, model, year, plate, fuel, tank_litres, claimed_kmpl, odometer_km,
		json_build_object('type', insurance_type, 'insurer', insurer, 'policy_no', policy_no, 'expires', coalesce(insurance_expires::text, ''),
			'premium_paise', premium_paise, 'idv_paise', idv_paise) AS insurance,
		coalesce(puc_expires::text, '') AS puc_expires, service_km, service_months, coalesce(bought_on::text, '') AS bought_on,
		coalesce(service_planned::text, '') AS service_planned, photo, reminded, created_at`
	logColumns = `id, vehicle_id, kind, day::text AS day, odometer_km, amount_paise, litres, full_tank, place, from_place, trip_km, note, transaction_id, created_at`
)

// Overview is a vehicle with what its logs add up to; Detail adds the logs, newest first.
type Overview struct {
	Vehicle
	Stats Stats `json:"stats"`
}

type Detail struct {
	Overview
	Logs []Log `json:"logs"`
}

// load reads one vehicle, or all of them when id is empty, with their files and logs (newest first) in one round trip.
func (s *Service) load(ctx context.Context, id string) (vs []Vehicle, logs []Log, err error) {
	type owned struct {
		VehicleID bson.ObjectID `db:"vehicle_id"`
		Doc
	}
	var docs []owned
	b := &pgx.Batch{}
	b.Queue(`SELECT `+vehicleColumns+` FROM ledger.vehicles WHERE user_id = $1 AND ($2::text = '' OR id = $2::text) ORDER BY created_at, id`, s.db.UserID, id).
		Query(func(rows pgx.Rows) (err error) {
			vs, err = pgx.CollectRows(rows, pgx.RowToStructByNameLax[Vehicle])
			return
		})
	b.Queue(`SELECT vehicle_id, id, kind, name, object_key, content_type, size_bytes, uploaded_at FROM ledger.vehicle_docs
		WHERE user_id = $1 AND ($2::text = '' OR vehicle_id = $2::text) ORDER BY uploaded_at, id`, s.db.UserID, id).
		Query(func(rows pgx.Rows) (err error) {
			docs, err = pgx.CollectRows(rows, pgx.RowToStructByNameLax[owned])
			return
		})
	b.Queue(`SELECT `+logColumns+` FROM ledger.vehicle_logs l WHERE user_id = $1 AND ($2::text = '' OR vehicle_id = $2::text)
		ORDER BY l.day DESC, odometer_km DESC, id DESC`, s.db.UserID, id).
		Query(func(rows pgx.Rows) (err error) {
			logs, err = pgx.CollectRows(rows, pgx.RowToStructByNameLax[Log])
			return
		})
	if err := s.db.SendBatch(ctx, b).Close(); err != nil {
		return nil, nil, err
	}
	for i := range vs {
		vs[i].Docs = []Doc{}
		for _, d := range docs {
			if d.VehicleID == vs[i].ID {
				vs[i].Docs = append(vs[i].Docs, d.Doc)
			}
		}
	}
	return vs, logs, nil
}

func (s *Service) List(ctx context.Context, now time.Time) ([]Overview, error) {
	vs, logs, err := s.load(ctx, "")
	if err != nil {
		return nil, err
	}
	by := map[bson.ObjectID][]Log{}
	for _, l := range logs {
		by[l.VehicleID] = append(by[l.VehicleID], l)
	}
	out := make([]Overview, len(vs))
	for i, v := range vs {
		out[i] = Overview{v, Build(v, by[v.ID], now)}
	}
	return out, nil
}

func (s *Service) one(ctx context.Context, id bson.ObjectID) (Vehicle, error) {
	vs, _, err := s.load(ctx, id.Hex())
	if err == nil && len(vs) == 0 {
		err = db.ErrNotFound
	}
	if err != nil {
		return Vehicle{}, err
	}
	return vs[0], nil
}

func (s *Service) Get(ctx context.Context, id bson.ObjectID, now time.Time) (Detail, error) {
	vs, logs, err := s.load(ctx, id.Hex())
	if err == nil && len(vs) == 0 {
		err = db.ErrNotFound
	}
	if err != nil {
		return Detail{}, err
	}
	return Detail{Overview{vs[0], Build(vs[0], logs, now)}, logs}, nil
}

// formArgs are the columns the form edits, in the order Create and Update name them, from $3.
func (s *Service) formArgs(id bson.ObjectID, v Vehicle) []any {
	i := v.Insurance
	return []any{s.db.UserID, id, v.Kind, v.Name, v.Make, v.Model, v.Year, v.Plate, v.Fuel, v.TankLitres, v.ClaimedKmpl, v.OdometerKm,
		i.Type, i.Insurer, i.PolicyNo, i.Expires, i.PremiumPaise, i.IDVPaise, v.PUCExpires, v.ServiceKm, v.ServiceMonths, v.BoughtOn, v.ServicePlanned}
}

const (
	formColumns = `kind, name, make, model, year, plate, fuel, tank_litres, claimed_kmpl, odometer_km,
		insurance_type, insurer, policy_no, insurance_expires, premium_paise, idv_paise, puc_expires, service_km, service_months, bought_on, service_planned`
	formValues = `$3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, nullif($16::text, '')::date, $17, $18,
		nullif($19::text, '')::date, $20, $21, nullif($22::text, '')::date, nullif($23::text, '')::date`
)

func (s *Service) Create(ctx context.Context, v Vehicle) (Vehicle, error) {
	v.ID, v.CreatedAt, v.Docs = bson.NewObjectID(), time.Now().UTC(), []Doc{}
	_, err := s.db.Exec(ctx, `INSERT INTO ledger.vehicles (user_id, id, `+formColumns+`) VALUES ($1, $2, `+formValues+`)`, s.formArgs(v.ID, v)...)
	return v, err
}

// Update replaces what the form edits; photo, files and sent reminders stay.
func (s *Service) Update(ctx context.Context, id bson.ObjectID, v Vehicle) error {
	return s.db.One(ctx, `UPDATE ledger.vehicles SET (`+formColumns+`) = (`+formValues+`) WHERE user_id = $1 AND id = $2`, s.formArgs(id, v)...)
}

// Delete removes the vehicle, its logs and its files in the bucket.
func (s *Service) Delete(ctx context.Context, id bson.ObjectID) error {
	v, err := s.one(ctx, id)
	if err != nil {
		return err
	}
	if s.files != nil {
		keys := []string{}
		if v.Photo != "" {
			keys = append(keys, v.Photo)
		}
		for _, d := range v.Docs {
			keys = append(keys, d.Key)
		}
		if err := s.files.Delete(ctx, keys...); err != nil {
			return err
		}
	}
	return s.db.One(ctx, `DELETE FROM ledger.vehicles WHERE user_id = $1 AND id = $2`, s.db.UserID, id) // logs and file rows go with it
}

func (s *Service) logArgs(vid, id bson.ObjectID, l Log) []any {
	return []any{s.db.UserID, id, vid, l.Kind, l.Date, l.OdometerKm, l.AmountPaise, l.Litres, l.FullTank, l.Place, l.From, l.TripKm, l.Note, l.TxnID}
}

func (s *Service) AddLog(ctx context.Context, vid bson.ObjectID, l Log) error {
	// No vehicle, no row; a transaction that does not exist breaks its foreign key instead.
	return s.db.One(ctx, `INSERT INTO ledger.vehicle_logs (user_id, id, vehicle_id, kind, day, odometer_km, amount_paise, litres, full_tank, place, from_place, trip_km, note, transaction_id)
		SELECT $1, $2, v.id, $4, $5::text::date, $6, $7, $8, $9, $10, $11, $12, $13, $14 FROM ledger.vehicles v WHERE v.user_id = $1 AND v.id = $3`,
		s.logArgs(vid, bson.NewObjectID(), l)...)
}

func (s *Service) UpdateLog(ctx context.Context, vid, id bson.ObjectID, l Log) error {
	return s.db.One(ctx, `UPDATE ledger.vehicle_logs SET kind = $4, day = $5::text::date, odometer_km = $6, amount_paise = $7, litres = $8, full_tank = $9,
		place = $10, from_place = $11, trip_km = $12, note = $13, transaction_id = $14 WHERE user_id = $1 AND id = $2 AND vehicle_id = $3`, s.logArgs(vid, id, l)...)
}

func (s *Service) DeleteLog(ctx context.Context, vid, id bson.ObjectID) error {
	return s.db.One(ctx, `DELETE FROM ledger.vehicle_logs WHERE user_id = $1 AND id = $2 AND vehicle_id = $3`, s.db.UserID, id, vid)
}

// ---- Bank SMS that look like vehicle spending ----

var (
	fuelRe = regexp.MustCompile(`(?i)petrol|diesel|fuel|filling|hpcl|bpcl|iocl|indian ?oil|bharat ?petro|hindustan ?petro|nayara|shell|jio-?bp|reliance ?bp|\bcng\b|ev ?charg`)
	tollRe = regexp.MustCompile(`(?i)fastag|toll|nhai`)
	carRe  = regexp.MustCompile(`(?i)vehicle|motor|garage|service centre|car ?wash|tyre|automobile`)
)

type Suggestion struct {
	TxnID       string `json:"txn_id"`
	Date        string `json:"date"`
	Vendor      string `json:"vendor"`
	AmountPaise int64  `json:"amount_paise"`
	Kind        string `json:"kind"` // the log kind it most likely is
}

// Suggestions lists debits of the last 60 days whose payee or category looks like fuel, tolls or car upkeep and that no log has claimed yet.
func (s *Service) Suggestions(ctx context.Context, now time.Time) ([]Suggestion, error) {
	type category struct {
		ID   bson.ObjectID `db:"id"`
		Name string        `db:"name"`
	}
	cats, err := db.All[category](ctx, s.db, `SELECT id, name FROM ledger.categories WHERE user_id = $1`, s.db.UserID)
	if err != nil {
		return nil, err
	}
	catName := map[bson.ObjectID]string{}
	carCats := []bson.ObjectID{}
	for _, c := range cats {
		if fuelRe.MatchString(c.Name) || tollRe.MatchString(c.Name) || carRe.MatchString(c.Name) {
			catName[c.ID] = c.Name
			carCats = append(carCats, c.ID)
		}
	}
	pat := fuelRe.String() + "|" + tollRe.String()[4:] + "|" + carRe.String()[4:] // one (?i) prefix for the joined pattern
	pat = strings.ReplaceAll(pat, `\b`, `\y`)                                     // Postgres spells a word boundary \y
	type txn struct {
		ID         bson.ObjectID  `db:"id"`
		RawVendor  string         `db:"raw_vendor"`
		UPIID      string         `db:"upi_id"`
		Paise      int64          `db:"amount_paise"`
		At         time.Time      `db:"occurred_at"`
		CategoryID *bson.ObjectID `db:"category_id"`
	}
	txs, err := db.All[txn](ctx, s.db, `SELECT id, raw_vendor, upi_id, amount_paise, occurred_at, category_id FROM ledger.transactions t
		WHERE user_id = $1 AND type = 'expense' AND direction <> 'credit' AND occurred_at >= $2
			AND (category_id = ANY($3) OR raw_vendor ~ $4 OR upi_id ~ $4)
			AND NOT EXISTS (SELECT 1 FROM ledger.vehicle_logs l WHERE l.user_id = t.user_id AND l.transaction_id = t.id)
		ORDER BY occurred_at DESC LIMIT 100`, s.db.UserID, now.AddDate(0, 0, -60), carCats, pat)
	if err != nil {
		return nil, err
	}
	out := []Suggestion{}
	for _, t := range txs {
		label := t.RawVendor
		if label == "" {
			label = t.UPIID
		}
		what := label + " " + t.UPIID
		if t.CategoryID != nil {
			what += " " + catName[*t.CategoryID]
		}
		kind := "other"
		switch {
		case tollRe.MatchString(what):
			kind = "toll"
		case fuelRe.MatchString(what):
			kind = "fuel"
		case strings.Contains(strings.ToLower(what), "wash"):
			kind = "wash"
		case carRe.MatchString(what):
			kind = "service"
		}
		out = append(out, Suggestion{t.ID.Hex(), t.At.In(ist.Loc).Format(day), label, t.Paise, kind})
	}
	return out, nil
}

// ---- Files ----

// folder is where a file goes in the bucket: vehicles/{id}/{kind}/...
func fileKey(id bson.ObjectID, kind, name string, now time.Time) string {
	clean := strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '.' || r == '-' || r == '_' {
			return r
		}
		return '-'
	}, name)
	if len(clean) > 80 {
		clean = clean[len(clean)-80:]
	}
	return fmt.Sprintf("vehicles/%s/%s/%d-%s", id.Hex(), kind, now.UnixMilli(), clean)
}

// SaveFile stores a file: kind "photo" replaces the vehicle's picture, any doc kind adds to its papers.
func (s *Service) SaveFile(ctx context.Context, id bson.ObjectID, kind, name, ctype string, data []byte) (Doc, error) {
	if s.files == nil {
		return Doc{}, ErrNoStore
	}
	v, err := s.one(ctx, id)
	if err != nil {
		return Doc{}, err
	}
	d := Doc{ID: bson.NewObjectID(), Kind: kind, Name: name, Key: fileKey(id, kind, name, time.Now()), Type: ctype, Size: int64(len(data)), At: time.Now().UTC()}
	if err := s.files.Put(ctx, d.Key, ctype, data); err != nil {
		return Doc{}, err
	}
	if kind == "photo" {
		if err := s.db.One(ctx, `UPDATE ledger.vehicles SET photo = $3 WHERE user_id = $1 AND id = $2`, s.db.UserID, id, d.Key); err != nil {
			return Doc{}, err
		}
		if v.Photo != "" {
			if err := s.files.Delete(ctx, v.Photo); err != nil {
				log.Printf("vehicles: old photo %s left in the bucket: %v", v.Photo, err)
			}
		}
		return d, nil
	}
	_, err = s.db.Exec(ctx, `INSERT INTO ledger.vehicle_docs (user_id, vehicle_id, id, kind, name, object_key, content_type, size_bytes, uploaded_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)`, s.db.UserID, id, d.ID, d.Kind, d.Name, d.Key, d.Type, d.Size, d.At)
	return d, err
}

// file finds a stored file: "photo" or a doc id.
func (v Vehicle) file(ref string) (key, ctype string, ok bool) {
	if ref == "photo" {
		return v.Photo, "", v.Photo != ""
	}
	i := slices.IndexFunc(v.Docs, func(d Doc) bool { return d.ID.Hex() == ref })
	if i < 0 {
		return "", "", false
	}
	return v.Docs[i].Key, v.Docs[i].Type, true
}

// File opens a stored file; the caller closes it. ctype is empty for the photo (the browser sniffs images).
func (s *Service) File(ctx context.Context, id bson.ObjectID, ref string) (io.ReadCloser, string, error) {
	if s.files == nil {
		return nil, "", ErrNoStore
	}
	v, err := s.one(ctx, id)
	if err != nil {
		return nil, "", err
	}
	key, ctype, ok := v.file(ref)
	if !ok {
		return nil, "", db.ErrNotFound
	}
	body, err := s.files.Get(ctx, key)
	return body, ctype, err
}

func (s *Service) DeleteFile(ctx context.Context, id bson.ObjectID, ref string) error {
	if s.files == nil {
		return ErrNoStore
	}
	v, err := s.one(ctx, id)
	if err != nil {
		return err
	}
	key, _, ok := v.file(ref)
	if !ok {
		return db.ErrNotFound
	}
	if err := s.files.Delete(ctx, key); err != nil {
		return err
	}
	if ref == "photo" {
		return s.db.One(ctx, `UPDATE ledger.vehicles SET photo = '' WHERE user_id = $1 AND id = $2`, s.db.UserID, id)
	}
	return s.db.One(ctx, `DELETE FROM ledger.vehicle_docs WHERE user_id = $1 AND vehicle_id = $2 AND object_key = $3`, s.db.UserID, id, key)
}

// ---- Reminder pushes ----

// Remind pushes each insurance, PUC and service date 30, 7 and 1 day before and on the day, once each, between 9 am and 9 pm.
func (s *Service) Remind(ctx context.Context, now time.Time) error {
	if h := now.In(ist.Loc).Hour(); h < 9 || h >= 21 {
		return nil
	}
	all, err := s.List(ctx, now)
	if err != nil {
		return err
	}
	for _, o := range all {
		for _, r := range o.Stats.Reminders {
			t, ok := stage(r.Days)
			if !ok {
				continue
			}
			// A service date predicted from km drifts each day, so its key is the last service instead; a booked date is fixed.
			anchor := r.Date
			if ns := o.Stats.NextService; r.Kind == "service" && ns.Planned == "" {
				anchor = "last:" + ns.Last
			}
			key := fmt.Sprintf("%s|%s|%d", r.Kind, anchor, t)
			if slices.Contains(o.Reminded, key) {
				continue
			}
			// Mark first: a crash after this never sends the same push twice.
			err := s.db.One(ctx, `UPDATE ledger.vehicles SET reminded = array_append(reminded, $3::text) WHERE user_id = $1 AND id = $2 AND NOT $3::text = ANY(reminded)`,
				s.db.UserID, o.ID, key)
			if errors.Is(err, db.ErrNotFound) {
				continue // another run claimed it
			}
			if err != nil {
				return err
			}
			s.push.Push(ctx, o.Name+": "+r.Title, o.Plate, "vehicle-"+r.Kind+"-"+o.ID.Hex(), "/vehicles/"+o.ID.Hex())
		}
	}
	return nil
}

func (s *Service) Run(ctx context.Context, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		if activity.Allow(false) {
			rctx, cancel := context.WithTimeout(ctx, time.Minute)
			done := cwlog.Job(ctx, "vehicle-reminders")
			err := s.Remind(rctx, time.Now())
			done(err)
			if err != nil {
				log.Printf("vehicles: reminders: %v", err)
			}
			cancel()
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
