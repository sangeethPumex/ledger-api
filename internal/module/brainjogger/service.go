package brainjogger

import (
	"ledger-backend/internal/activity"
	"context"
	"encoding/json"
	"fmt"
	"github.com/jackc/pgx/v5"
	"ledger-backend/internal/db"
	"log"
	"os"
	"time"

	webpush "github.com/SherClockHolmes/webpush-go"
	"go.mongodb.org/mongo-driver/v2/bson"

	"ledger-backend/internal/cwlog"
	"ledger-backend/internal/ist"
)

// staleAfter is how long past the due time a missed alert (server was down) is still worth sending.
const staleAfter = 10 * time.Minute

type Service struct {
	db        *db.DB
	pub, priv string // VAPID keys; push is off when either is empty
	subject   string
}

// listColumns is a List with its items, from ledger.jogger_lists aliased l.
const listColumns = `id, title, kind, note, remind_at, lead_mins, notified, created_at,
	coalesce((SELECT json_agg(json_build_object('id', i.id, 'name', i.name, 'est_paise', i.est_paise, 'bought', i.bought) ORDER BY i.position)
	   FROM ledger.jogger_items i WHERE i.user_id = l.user_id AND i.list_id = l.id), '[]') AS items`

func NewService(d *db.DB) *Service {
	s := &Service{db: d,
		pub: os.Getenv("VAPID_PUBLIC_KEY"), priv: os.Getenv("VAPID_PRIVATE_KEY"), subject: os.Getenv("VAPID_SUBJECT")}
	if s.subject == "" {
		s.subject = "mailto:admin@example.com"
	}
	if !s.PushEnabled() {
		log.Printf("brainjogger: VAPID_PUBLIC_KEY / VAPID_PRIVATE_KEY not set, push notifications are off")
	}
	return s
}

func (s *Service) PushEnabled() bool { return s.pub != "" && s.priv != "" }
func (s *Service) PublicKey() string { return s.pub }

// List returns every list, soonest first.
func (s *Service) List(ctx context.Context) ([]List, error) {
	return db.All[List](ctx, s.db, `SELECT `+listColumns+` FROM ledger.jogger_lists l WHERE user_id = $1 ORDER BY remind_at, id`, s.db.UserID)
}

func (s *Service) queueItems(b *pgx.Batch, id bson.ObjectID, items []Item) {
	for i, it := range items {
		b.Queue(`INSERT INTO ledger.jogger_items (user_id, list_id, id, position, name, est_paise, bought) VALUES ($1, $2, $3, $4, $5, $6, $7)`,
			s.db.UserID, id, it.ID, i, it.Name, it.EstPaise, it.Bought)
	}
}

func (s *Service) Create(ctx context.Context, l List) error {
	l.ID = bson.NewObjectID()
	b := &pgx.Batch{} // one round trip, all or nothing
	b.Queue(`INSERT INTO ledger.jogger_lists (user_id, id, title, kind, note, remind_at, lead_mins) VALUES ($1, $2, $3, $4, $5, $6, $7)`,
		s.db.UserID, l.ID, l.Title, l.Kind, l.Note, l.RemindAt, l.LeadMins)
	s.queueItems(b, l.ID, l.Items)
	return s.db.SendBatch(ctx, b).Close()
}

// Update replaces the editable fields. Alerts are re-armed, so moving the time makes them fire again.
func (s *Service) Update(ctx context.Context, id bson.ObjectID, l List) error {
	return s.db.Tx(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE ledger.jogger_lists SET title = $3, kind = $4, note = $5, remind_at = $6, lead_mins = $7, notified = '{}'
			WHERE user_id = $1 AND id = $2`, s.db.UserID, id, l.Title, l.Kind, l.Note, l.RemindAt, l.LeadMins)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return db.ErrNotFound
		}
		b := &pgx.Batch{}
		b.Queue(`DELETE FROM ledger.jogger_items WHERE user_id = $1 AND list_id = $2`, s.db.UserID, id)
		s.queueItems(b, id, l.Items)
		return tx.SendBatch(ctx, b).Close()
	})
}

func (s *Service) Delete(ctx context.Context, id bson.ObjectID) error {
	return s.db.One(ctx, `DELETE FROM ledger.jogger_lists WHERE user_id = $1 AND id = $2`, s.db.UserID, id)
}

// SetBought ticks or unticks one item. Once nothing is left to buy the whole list is deleted and deleted is true.
func (s *Service) SetBought(ctx context.Context, id bson.ObjectID, itemID string, bought bool) (deleted bool, err error) {
	err = s.db.Tx(ctx, func(tx pgx.Tx) error {
		// The lock makes two ticks on one list take turns, so whichever is last sees that nothing is left.
		if err := tx.QueryRow(ctx, `SELECT id FROM ledger.jogger_lists WHERE user_id = $1 AND id = $2 FOR UPDATE`, s.db.UserID, id).Scan(new(string)); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `UPDATE ledger.jogger_items SET bought = $4 WHERE user_id = $1 AND list_id = $2 AND id = $3`, s.db.UserID, id, itemID, bought)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return db.ErrNotFound
		}
		tag, err = tx.Exec(ctx, `DELETE FROM ledger.jogger_lists WHERE user_id = $1 AND id = $2
			AND NOT EXISTS (SELECT 1 FROM ledger.jogger_items WHERE user_id = $1 AND list_id = $2 AND NOT bought)`, s.db.UserID, id)
		deleted = tag.RowsAffected() == 1
		return err
	})
	return deleted && err == nil, err
}

// Subscription is a browser push endpoint as the Push API reports it.
type Subscription struct {
	Endpoint string `json:"endpoint"`
	Keys     struct {
		P256dh string `json:"p256dh"`
		Auth   string `json:"auth"`
	} `json:"keys"`
}

func (s *Service) Subscribe(ctx context.Context, sub Subscription) error {
	_, err := s.db.Exec(ctx, `INSERT INTO ledger.jogger_push (user_id, endpoint, p256dh, auth) VALUES ($1, $2, $3, $4)
		ON CONFLICT (user_id, endpoint) DO UPDATE SET p256dh = excluded.p256dh, auth = excluded.auth, created_at = now()`,
		s.db.UserID, sub.Endpoint, sub.Keys.P256dh, sub.Keys.Auth)
	return err
}

func (s *Service) Unsubscribe(ctx context.Context, endpoint string) error {
	_, err := s.db.Exec(ctx, `DELETE FROM ledger.jogger_push WHERE user_id = $1 AND endpoint = $2`, s.db.UserID, endpoint)
	return err
}

type payload struct {
	Title string `json:"title"`
	Body  string `json:"body"`
	Tag   string `json:"tag"`
	URL   string `json:"url"`
}

// Notify pushes to every subscribed device and forgets the ones the push service says are gone. It returns how many were reached.
func (s *Service) Notify(ctx context.Context, p payload) int {
	if !s.PushEnabled() {
		return 0
	}
	type device struct{ Endpoint, P256dh, Auth string }
	subs, err := db.All[device](ctx, s.db, `SELECT endpoint, p256dh, auth FROM ledger.jogger_push WHERE user_id = $1`, s.db.UserID)
	if err != nil {
		log.Printf("brainjogger: list subscriptions: %v", err)
		return 0
	}
	body, _ := json.Marshal(p)
	sent := 0
	for _, sub := range subs {
		res, err := webpush.SendNotificationWithContext(ctx, body, &webpush.Subscription{Endpoint: sub.Endpoint, Keys: webpush.Keys{P256dh: sub.P256dh, Auth: sub.Auth}},
			&webpush.Options{Subscriber: s.subject, VAPIDPublicKey: s.pub, VAPIDPrivateKey: s.priv, TTL: 3600, Urgency: webpush.UrgencyHigh})
		if err != nil {
			log.Printf("brainjogger: push: %v", err)
			continue
		}
		res.Body.Close()
		switch {
		case res.StatusCode == 404 || res.StatusCode == 410:
			_ = s.Unsubscribe(ctx, sub.Endpoint)
		case res.StatusCode < 300:
			sent++
		default:
			log.Printf("brainjogger: push service replied %d", res.StatusCode)
		}
	}
	return sent
}

func (s *Service) Test(ctx context.Context) int {
	return s.Notify(ctx, payload{Title: "Brain Jogger", Body: "Notifications are working.", Tag: "jogger-test", URL: "/jogger"})
}

func message(l List, lead int) payload {
	when := l.RemindAt.In(ist.Loc).Format("3:04 pm")
	in := fmt.Sprintf("in %d min", lead)
	if lead == 0 {
		in = "now"
	}
	body := fmt.Sprintf("%s · %s", l.Title, when)
	if n, paise := l.Left(); l.Kind == "shopping" && n > 0 {
		body += fmt.Sprintf(" · %d left", n)
		if paise > 0 {
			body += fmt.Sprintf(", about ₹%d", (paise+50)/100)
		}
	} else if l.Note != "" {
		body += " · " + l.Note
	}
	head := "Reminder " + in
	if l.Kind == "shopping" {
		head = "Shopping " + in
	}
	return payload{Title: head, Body: body, Tag: "jogger-" + l.ID.Hex(), URL: "/jogger"}
}

// Tick sends every alert that has come due. An alert is recorded as sent before it goes out, so a crash never repeats one.
func (s *Service) Tick(ctx context.Context, now time.Time) {
	ls, err := db.All[List](ctx, s.db, `SELECT `+listColumns+` FROM ledger.jogger_lists l WHERE user_id = $1 AND remind_at BETWEEN $2 AND $3`,
		s.db.UserID, now.Add(-staleAfter), now.Add(maxLeadMins*time.Minute))
	if err != nil {
		log.Printf("brainjogger: tick: %v", err)
		return
	}
	for _, l := range ls {
		due := l.Due(now)
		if len(due) == 0 {
			continue
		}
		// No row when another run claimed one of these first.
		if err := s.db.One(ctx, `UPDATE ledger.jogger_lists SET notified = notified || $3::int[] WHERE user_id = $1 AND id = $2 AND NOT notified && $3::int[]`,
			s.db.UserID, l.ID, due); err != nil {
			continue
		}
		// Several can fall due together (a list made at 3:40 for 4:00); one message for the closest is enough.
		s.Notify(ctx, message(l, due[0]))
	}
}

// Run checks for due alerts until ctx ends.
func (s *Service) Run(ctx context.Context, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		if activity.Allow(true) { // reminders must fire with the app closed, so they ride the hourly beat
			done := cwlog.Job(ctx, "reminders")
			s.Tick(ctx, time.Now())
			done(nil)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Push sends one notification to every subscribed device, for other modules; it returns how many were reached.
func (s *Service) Push(ctx context.Context, title, body, tag, url string) int {
	return s.Notify(ctx, payload{Title: title, Body: body, Tag: tag, URL: url})
}
