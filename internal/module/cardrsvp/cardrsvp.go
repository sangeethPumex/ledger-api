// Package cardrsvp takes replies to the invitation cards: the public wedding and reception sites send them, signed-in people read them.
package cardrsvp

import (
	"context"
	"errors"
	"log"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"ledger-backend/internal/httpx"
)

const (
	maxGuests = 10
	maxName   = 100
	// Submitting needs no sign-in, so the table is capped: far above any guest list, far below what would hurt the database.
	maxReplies = 2000
)

type Service struct{ pool *pgxpool.Pool }

func NewService(pool *pgxpool.Pool) *Service { return &Service{pool} }

// Reply is one card. Guests counts everyone coming, the signer included; GuestNames are the others.
type Reply struct {
	ID         string    `json:"id" db:"id"`
	Event      string    `json:"event" db:"event"` // "wedding" or "reception"
	Name       string    `json:"name" db:"name"`
	Attending  bool      `json:"attending" db:"attending"`
	Guests     int       `json:"guests" db:"guests"`
	GuestNames []string  `json:"guestNames" db:"guest_names"`
	CreatedAt  time.Time `json:"createdAt" db:"created_at"`
	UpdatedAt  time.Time `json:"updatedAt" db:"updated_at"`
}

type input struct {
	ID         string   `json:"id"`
	Event      string   `json:"event"` // "wedding" or "reception"; the wedding site may leave it out
	Name       string   `json:"name"`
	Attending  string   `json:"attending"` // "yes" or "no"
	Guests     int      `json:"guests"`
	GuestNames []string `json:"guestNames"`
}

func goodName(s string) bool { return s != "" && utf8.RuneCountInString(s) <= maxName }

func (in input) reply() (Reply, error) {
	if in.Event == "" {
		in.Event = "wedding"
	}
	out := Reply{ID: in.ID, Event: in.Event, Name: strings.TrimSpace(in.Name), Attending: in.Attending == "yes", GuestNames: []string{}}
	switch {
	case in.ID == "" || len(in.ID) > 64:
		return out, errors.New("id is not valid")
	case in.Event != "wedding" && in.Event != "reception":
		return out, errors.New(`event must be "wedding" or "reception"`)
	case !goodName(out.Name):
		return out, errors.New("a name of up to 100 characters is required")
	case in.Attending != "yes" && in.Attending != "no":
		return out, errors.New(`attending must be "yes" or "no"`)
	case !out.Attending:
		return out, nil
	case in.Guests < 1 || in.Guests > maxGuests:
		return out, errors.New("number attending must be from 1 to 10")
	}
	out.Guests = in.Guests
	for _, n := range in.GuestNames {
		if n = strings.TrimSpace(n); n != "" {
			if !goodName(n) {
				return out, errors.New("each name may be up to 100 characters")
			}
			out.GuestNames = append(out.GuestNames, n)
		}
	}
	// Fewer names than people is allowed (a child not yet named, an older form); more is a mistake.
	if len(out.GuestNames) > out.Guests-1 {
		return out, errors.New("more names than people attending")
	}
	return out, nil
}

var errFull = errors.New("no room for more replies")

// save adds a reply, or changes the one with the same id.
func (s *Service) save(ctx context.Context, r Reply) error {
	tag, err := s.pool.Exec(ctx, `INSERT INTO planner.card_rsvps (id, name, attending, guests, guest_names, event)
		SELECT $1::text, $2::text, $3::boolean, $4::integer, $5::text[], $7::text
		WHERE (SELECT count(*) FROM planner.card_rsvps) < $6 OR EXISTS (SELECT 1 FROM planner.card_rsvps WHERE id = $1)
		ON CONFLICT (id) DO UPDATE SET name = excluded.name, attending = excluded.attending, guests = excluded.guests,
			guest_names = excluded.guest_names, updated_at = now()`, r.ID, r.Name, r.Attending, r.Guests, r.GuestNames, maxReplies, r.Event)
	if err == nil && tag.RowsAffected() == 0 {
		return errFull
	}
	return err
}

func (s *Service) list(ctx context.Context) ([]Reply, error) {
	rows, err := s.pool.Query(ctx, `SELECT id, event, name, attending, guests, guest_names, created_at, updated_at
		FROM planner.card_rsvps ORDER BY updated_at DESC, id`)
	if err != nil {
		return nil, err
	}
	out, err := pgx.CollectRows(rows, pgx.RowToStructByName[Reply])
	if out == nil {
		out = []Reply{}
	}
	return out, err
}

// Submit is the one route that needs no sign-in: the invitation sites post a guest's reply to it. It never reads anything back.
func (s *Service) Submit(w http.ResponseWriter, r *http.Request) {
	var in input
	if !httpx.Decode(w, r, &in) {
		return
	}
	reply, err := in.reply()
	if err != nil {
		httpx.Err(w, 400, err.Error())
		return
	}
	switch err := s.save(r.Context(), reply); {
	case errors.Is(err, errFull):
		log.Printf("card rsvp: %v", err)
		httpx.Err(w, 503, "replies are closed")
	case err != nil:
		log.Printf("card rsvp: %v", err)
		httpx.Err(w, 500, "could not save the reply")
	default:
		httpx.WriteJSON(w, 200, map[string]bool{"ok": true})
	}
}

// RegisterRoutes serves the replies to signed-in people.
func RegisterRoutes(mux *http.ServeMux, s *Service, auth func(http.Handler) http.Handler) {
	fail := func(w http.ResponseWriter, err error) {
		log.Printf("card rsvp: %v", err)
		httpx.Err(w, 500, "could not do that with the replies")
	}
	handle := func(pattern string, h http.HandlerFunc) { mux.Handle(pattern, auth(h)) }
	handle("GET /card-rsvps", func(w http.ResponseWriter, r *http.Request) {
		out, err := s.list(r.Context())
		if err != nil {
			fail(w, err)
			return
		}
		httpx.WriteJSON(w, 200, out)
	})
	handle("DELETE /card-rsvps/{id}", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		if _, err := s.pool.Exec(r.Context(), `DELETE FROM planner.card_rsvps WHERE id = $1`, id); err != nil {
			fail(w, err)
			return
		}
		httpx.WriteJSON(w, 200, map[string]string{"id": id})
	})
}
