package copilot

import (
	"context"
	"github.com/jackc/pgx/v5"
	"ledger-backend/internal/db"
	"log"
	"net/url"
	"strings"
	"sync"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"golang.org/x/sync/errgroup"
	"golang.org/x/sync/singleflight"

	"ledger-backend/internal/cwlog"
	"ledger-backend/internal/ist"
	"ledger-backend/internal/module/accounts"
	"ledger-backend/internal/module/brainjogger"
	"ledger-backend/internal/module/budgets"
	"ledger-backend/internal/module/cards"
	"ledger-backend/internal/module/categories"
	"ledger-backend/internal/module/emis"
	"ledger-backend/internal/module/funds"
	"ledger-backend/internal/module/insights"
	"ledger-backend/internal/module/mandates"
	"ledger-backend/internal/module/profile"
	"ledger-backend/internal/module/snapshots"
)

const (
	stateTTL     = 60 * time.Second // every reader shares one gathered State; a new transaction clears it
	recurringTTL = 6 * time.Hour    // the recurring scan reads a year of transactions, so it runs rarely
	nudgeKeep    = 180 * 24 * time.Hour
	historyDays  = 90
	maxWants     = 100
)

// Want is something parked on the cooling-off list. Status: parked, bought or dropped.
type Want struct {
	ID          bson.ObjectID `json:"id" db:"id"`
	Name        string        `json:"name" db:"name"`
	AmountPaise int64         `json:"amountPaise" db:"amount_paise"`
	Need        bool          `json:"need" db:"need"`
	Uses        int           `json:"uses" db:"uses"`
	Link        string        `json:"link,omitempty" db:"link"`
	RemindAt    *time.Time    `json:"remindAt,omitempty" db:"remind_at"`
	Status      string        `json:"status" db:"status"`
	BoughtAt    *time.Time    `json:"boughtAt,omitempty" db:"bought_at"`
	Glad        *bool         `json:"glad,omitempty" db:"glad"`
	CreatedAt   time.Time     `json:"createdAt" db:"created_at"`
}

const (
	wantColumns  = `id, name, amount_paise, need, uses, link, remind_at, status, bought_at, glad, created_at`
	nudgeColumns = `id, kind, title, body, tone, action_label, action_href, ref, stake_paise, state, snoozed_until, created_at`
)

type WantInput struct {
	Name        string `json:"name"`
	AmountPaise int64  `json:"amountPaise"`
	Need        bool   `json:"need"`
	Uses        int    `json:"uses"`
	Link        string `json:"link"`
	RemindOn    string `json:"remindOn"` // YYYY-MM-DD, optional
}

func (in *WantInput) Parse() (Want, string) {
	in.Name, in.Link = strings.TrimSpace(in.Name), strings.TrimSpace(in.Link)
	w := Want{Name: in.Name, AmountPaise: in.AmountPaise, Need: in.Need, Uses: in.Uses, Link: in.Link, Status: "parked"}
	switch {
	case in.Name == "" || len(in.Name) > 120:
		return w, "name required, at most 120 characters"
	case in.AmountPaise <= 0 || in.AmountPaise > maxAmount:
		return w, "amount must be above zero"
	case in.Uses < 0:
		return w, "uses cannot be negative"
	}
	if in.Link != "" {
		// The link is rendered as an href, so only web addresses may be stored (never javascript:).
		if u, err := url.Parse(in.Link); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || len(in.Link) > 500 {
			return w, "link must be a web address"
		}
	}
	if in.RemindOn != "" {
		d, err := time.ParseInLocation("2006-01-02", in.RemindOn, ist.Loc)
		if err != nil {
			return w, "remindOn must be YYYY-MM-DD"
		}
		d = d.Add(9 * time.Hour) // the morning of that day
		w.RemindAt = &d
	}
	return w, ""
}

type Service struct {
	db *db.DB

	accounts *accounts.Service
	cards    *cards.Service
	profile  *profile.Service
	emis     *emis.Service
	funds    *funds.Service
	mandates *mandates.Service
	budgets  *budgets.Service
	cats     *categories.Service
	insights *insights.Service
	snaps    *snapshots.Service
	push     *brainjogger.Service
	wedding  WeddingSpend

	flight singleflight.Group
	mu     sync.Mutex
	state  *State
	at     time.Time
	rec    []insights.Recurring
	recAt  time.Time

	poke chan struct{}
}

func NewService(d *db.DB, a *accounts.Service, c *cards.Service, p *profile.Service, e *emis.Service, f *funds.Service, m *mandates.Service, b *budgets.Service, cat *categories.Service, in *insights.Service, sn *snapshots.Service, push *brainjogger.Service) *Service {
	return &Service{db: d, accounts: a, cards: c, profile: p, emis: e, funds: f, mandates: m, budgets: b, cats: cat, insights: in, snaps: sn, push: push, poke: make(chan struct{}, 1)}
}

// SetMode changes how hard the money has to last, for every number the app shows.
func (s *Service) SetMode(ctx context.Context, key string) error {
	_, err := s.db.Exec(ctx, `INSERT INTO ledger.copilot_settings (user_id, mode) VALUES ($1, $2) ON CONFLICT (user_id) DO UPDATE SET mode = excluded.mode`, s.db.UserID, key)
	s.Invalidate()
	return err
}

// Poke says a transaction just landed: the cached numbers are stale and the rules should run. Non-blocking.
func (s *Service) Poke() {
	s.Invalidate()
	select {
	case s.poke <- struct{}{}:
	default: // a run is already queued
	}
}

func (s *Service) Invalidate() {
	s.mu.Lock()
	s.state = nil
	s.mu.Unlock()
}

// State returns the shared numbers; concurrent callers wait on one gather instead of each running it.
func (s *Service) State(ctx context.Context, now time.Time) (*State, error) {
	s.mu.Lock()
	st, at := s.state, s.at
	s.mu.Unlock()
	if st != nil && now.Sub(at) < stateTTL && !now.Before(at) {
		c := *st
		c.Now = now
		return &c, nil
	}
	v, err, _ := s.flight.Do("state", func() (any, error) {
		// A caller leaving must not fail the gather the others are waiting for.
		gctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		st, err := s.gather(gctx, now)
		if err != nil {
			return nil, err
		}
		s.mu.Lock()
		s.state, s.at = st, now
		s.mu.Unlock()
		return st, nil
	})
	if err != nil {
		return nil, err
	}
	c := *v.(*State)
	c.Now = now
	return &c, nil
}

func toPaise(rupees float64) int64 { return int64(rupees*100 + 0.5) }

// gather reads every input once, side by side. Daily history comes from the snapshot table by primary key, not from re-aggregating transactions;
// only today's and this fortnight's transactions are touched, on the occurred_at index.
func (s *Service) gather(ctx context.Context, now time.Time) (*State, error) {
	st := &State{Now: now}
	today := ist.Midnight(now)
	var (
		accs  []accounts.View
		prof  *profile.Profile
		emi   *emis.Summary
		fund  *funds.Summary
		plan  mandates.Plan
		stats []budgets.Status
		cats  []categories.Category
		rows  []snapshots.Snapshot
	)
	g, c := errgroup.WithContext(ctx)
	g.Go(func() (err error) { accs, err = s.accounts.List(c); return })
	g.Go(func() (err error) { prof, err = s.profile.Get(c); return })
	g.Go(func() (err error) { emi, err = s.emis.Summary(c, now); return })
	g.Go(func() (err error) { fund, err = s.funds.Summary(c, now); return })
	g.Go(func() (err error) { plan, err = s.mandates.Plan(c, now); return })
	g.Go(func() (err error) { st.Cards, err = s.cards.Views(c, now); return })
	g.Go(func() (err error) { stats, err = s.budgets.Statuses(c, now); return })
	g.Go(func() (err error) { cats, err = s.cats.List(c); return })
	g.Go(func() (err error) {
		rows, err = s.snaps.Range(c, today.AddDate(0, 0, -historyDays).Format("2006-01-02"), today.AddDate(0, 0, -1).Format("2006-01-02"))
		return
	})
	g.Go(func() error { return s.activity(c, today, st) })
	if err := g.Wait(); err != nil {
		return nil, err
	}
	st.AccountsTotal = len(accs)
	for _, a := range accs {
		st.Cash += a.BalancePaise
	}
	st.Salary, st.SalaryDay, st.Buffer, st.Fixed = toPaise(prof.Salary), prof.SalaryDay, toPaise(prof.BufferTarget), toPaise(prof.FixedMonthly)
	st.EmiMonthly, st.SipMonthly = toPaise(emi.Monthly), toPaise(prof.SIP)
	if fund.Count > 0 {
		st.SipMonthly = toPaise(fund.SipMonthly)
	}
	for _, e := range emi.Active {
		st.Emis = append(st.Emis, Dated{e.Name, e.DueDay, toPaise(e.Amount)})
	}
	for _, f := range fund.Sips {
		st.Sips = append(st.Sips, Dated{f.Name, f.Day, toPaise(f.Amount)})
	}
	st.Mandates = plan.Calendar
	names := map[bson.ObjectID]string{}
	for _, c := range cats {
		names[c.ID] = c.Name
	}
	for _, b := range stats {
		st.Budgets = append(st.Budgets, BudgetRow{b, names[b.CategoryID]})
	}
	seenMoved := map[bson.ObjectID]bool{}
	first := map[bson.ObjectID]int64{}
	from30 := today.AddDate(0, 0, -30).Format("2006-01-02")
	for _, r := range rows {
		st.Days = append(st.Days, DayRow{r.Date, r.Spent, r.Income})
		if r.Date < from30 {
			continue
		}
		for _, a := range r.Accounts {
			if p, ok := first[a.ID]; !ok {
				first[a.ID] = a.Paise
			} else if p != a.Paise {
				seenMoved[a.ID] = true
			}
		}
	}
	st.AccountsMoved = len(seenMoved)
	s.excludeWedding(ctx, st)

	// The vendor scan is optional: without it there are no subscription insights, but safe-to-spend still works.
	st.Recurring = s.recurring(ctx, now)
	for _, r := range st.Recurring {
		if r.Status != "active" || (r.Cadence != "yearly" && r.Cadence != "quarterly") || r.DaysUntil < 0 {
			continue
		}
		tracked := false
		for _, m := range plan.Items {
			a, b := strings.ToLower(m.Name), strings.ToLower(r.Name)
			tracked = tracked || strings.Contains(a, b) || strings.Contains(b, a)
		}
		if !tracked {
			st.Renewals = append(st.Renewals, Renewal{r.Name, r.AmountPaise, r.DaysUntil})
		}
	}
	return st, nil
}

func (s *Service) recurring(ctx context.Context, now time.Time) []insights.Recurring {
	s.mu.Lock()
	rec, at := s.rec, s.recAt
	s.mu.Unlock()
	if !at.IsZero() && now.Sub(at) < recurringTTL {
		return rec
	}
	fresh, err := s.insights.Recurring(ctx, now)
	if err != nil {
		log.Printf("copilot: recurring: %v", err)
		return rec // the last good scan beats none
	}
	s.mu.Lock()
	s.rec, s.recAt = fresh, now
	s.mu.Unlock()
	return fresh
}

// activity reads today's spending, what friends owe, the repeat vendors, the mode and the wants in one round trip.
func (s *Service) activity(ctx context.Context, today time.Time, st *State) error {
	monday := today.AddDate(0, 0, -(int(today.Weekday())+6)%7)
	tomorrow := today.AddDate(0, 0, 1)
	st.Mode = DefaultMode
	b := &pgx.Batch{}
	b.Queue(`SELECT s.id, coalesce(v.name, nullif(s.raw_vendor, ''), nullif(s.upi_id, ''), 'a payee'), s.paise,
			(sum(s.paise) OVER ())::bigint, coalesce(sum(s.paise) FILTER (WHERE s.card_id IS NOT NULL) OVER (), 0)::bigint
		FROM ledger.spend s LEFT JOIN ledger.vendors v ON v.user_id = s.user_id AND v.id = s.vendor_id
		WHERE s.user_id = $1 AND s.occurred_at >= $2 AND s.occurred_at < $3
		ORDER BY s.paise DESC, s.id LIMIT 1`, s.db.UserID, today, tomorrow).Query(func(rows pgx.Rows) error {
		var top TopTxn
		_, err := pgx.ForEachRow(rows, []any{&top.ID, &top.Vendor, &top.Paise, &st.TodaySpent, &st.TodayCard}, func() error {
			st.TopToday = &top
			return nil
		})
		return err
	})
	b.Queue(`SELECT coalesce(sum(owed_paise - repaid_paise), 0)::bigint FROM ledger.transactions WHERE user_id = $1 AND owed_paise > 0`,
		s.db.UserID).QueryRow(func(row pgx.Row) error { return row.Scan(&st.Owed) })
	// Payments per saved vendor this week (from Monday) and last week.
	b.Queue(`SELECT v.name, count(*) FILTER (WHERE s.occurred_at >= $3), count(*) FILTER (WHERE s.occurred_at < $3),
			coalesce(sum(s.paise) FILTER (WHERE s.occurred_at >= $3), 0)::bigint
		FROM ledger.spend s JOIN ledger.vendors v ON v.user_id = s.user_id AND v.id = s.vendor_id
		WHERE s.user_id = $1 AND s.occurred_at >= $2 AND s.occurred_at < $4
		GROUP BY v.user_id, v.id
		HAVING count(*) FILTER (WHERE s.occurred_at >= $3) >= 3
		ORDER BY 4 DESC, 1`, s.db.UserID, monday.AddDate(0, 0, -7), monday, tomorrow).Query(func(rows pgx.Rows) (err error) {
		st.Vendors, err = pgx.CollectRows(rows, pgx.RowToStructByPos[VendorWeek])
		return
	})
	b.Queue(`SELECT mode FROM ledger.copilot_settings WHERE user_id = $1`, s.db.UserID).Query(func(rows pgx.Rows) error {
		_, err := pgx.ForEachRow(rows, []any{&st.Mode}, func() error { return nil })
		return err
	})
	b.Queue(`SELECT `+wantColumns+` FROM ledger.wants WHERE user_id = $1 ORDER BY created_at DESC LIMIT $2`, s.db.UserID, maxWants).Query(func(rows pgx.Rows) (err error) {
		st.Wants, err = pgx.CollectRows(rows, pgx.RowToStructByNameLax[Want])
		return
	})
	return s.db.SendBatch(ctx, b).Close()
}

// Overview is everything the app shows from the engine, in one response. The numbers are computed from the shared State, so no reader costs a query of its own.
type Overview struct {
	Safe          Safe           `json:"safe"`
	Runway        Runway         `json:"runway"`
	Week          Week           `json:"week"`
	Habits        Habits         `json:"habits"`
	Confidence    Confidence     `json:"confidence"`
	CardAdvice    []Advice       `json:"cardAdvice"`
	Subscriptions []Subscription `json:"subscriptions"`
	Top           *Nudge         `json:"top,omitempty"` // the one current nudge
	OwedPaise     int64          `json:"owedPaise"`
}

func (s *Service) Overview(ctx context.Context, now time.Time) (*Overview, error) {
	st, err := s.State(ctx, now)
	if err != nil {
		return nil, err
	}
	o := &Overview{Safe: st.SafeNow(), Runway: st.Runway(), Week: st.WeekAhead(7), Habits: st.Habits(), Confidence: st.Confidence(), CardAdvice: st.CardAdvice(), Subscriptions: st.Subscriptions(), OwedPaise: st.Owed}
	active, err := s.active(ctx, now, 1)
	if err != nil {
		return nil, err
	}
	if len(active) > 0 {
		o.Top = &active[0]
	}
	return o, nil
}

// active is what still waits for the user: of the 50 newest, the biggest money first.
func (s *Service) active(ctx context.Context, now time.Time, limit int) ([]Nudge, error) {
	return db.All[Nudge](ctx, s.db, `SELECT * FROM (SELECT `+nudgeColumns+` FROM ledger.nudges
			WHERE user_id = $1 AND state = 'new' AND (snoozed_until IS NULL OR snoozed_until <= $2) ORDER BY created_at DESC LIMIT 50) n
		ORDER BY stake_paise DESC, created_at DESC LIMIT $3`, s.db.UserID, now, limit)
}

// Inbox is the nudge history with what is muted. Active ones come first.
type Inbox struct {
	Active  []Nudge    `json:"active"`
	History []Nudge    `json:"history"`
	Muted   []MuteView `json:"muted"`
}

type MuteView struct {
	Kind  string `json:"kind"`
	Label string `json:"label"`
	Auto  bool   `json:"auto,omitempty"` // muted because they kept being ignored
}

func (s *Service) Inbox(ctx context.Context, now time.Time) (*Inbox, error) {
	active, err := s.active(ctx, now, 50)
	if err != nil {
		return nil, err
	}
	history, err := db.All[Nudge](ctx, s.db, `SELECT `+nudgeColumns+` FROM ledger.nudges WHERE user_id = $1 AND state <> 'new' ORDER BY created_at DESC LIMIT 30`, s.db.UserID)
	if err != nil {
		return nil, err
	}
	muted, auto, err := s.muted(ctx, now)
	if err != nil {
		return nil, err
	}
	in := &Inbox{Active: active, History: history, Muted: []MuteView{}}
	for k, m := range kinds {
		if muted[k] {
			in.Muted = append(in.Muted, MuteView{Kind: k, Label: m.label, Auto: auto[k]})
		}
	}
	return in, nil
}

// muted is what the user switched off, plus the kinds they keep dismissing without acting: five or more in 30 days, four in five dismissed, none acted on.
func (s *Service) muted(ctx context.Context, now time.Time) (all, auto map[string]bool, err error) {
	all, auto = map[string]bool{}, map[string]bool{}
	keep := map[string]bool{}
	var kind string
	var enabled bool // set by un-muting a kind that was auto-muted, so it stays on
	var n, gone, acted int
	b := &pgx.Batch{}
	b.Queue(`SELECT kind, enabled FROM ledger.nudge_mutes WHERE user_id = $1`, s.db.UserID).Query(func(rows pgx.Rows) error {
		_, err := pgx.ForEachRow(rows, []any{&kind, &enabled}, func() error {
			if enabled {
				keep[kind] = true
			} else {
				all[kind] = true
			}
			return nil
		})
		return err
	})
	b.Queue(`SELECT kind, count(*), count(*) FILTER (WHERE state = 'dismissed'), count(*) FILTER (WHERE state = 'acted')
		FROM ledger.nudges WHERE user_id = $1 AND created_at >= $2 GROUP BY kind`, s.db.UserID, now.AddDate(0, 0, -30)).Query(func(rows pgx.Rows) error {
		_, err := pgx.ForEachRow(rows, []any{&kind, &n, &gone, &acted}, func() error {
			if ignored(n, gone, acted) && !keep[kind] && !all[kind] && !kinds[kind].urgent {
				all[kind], auto[kind] = true, true
			}
			return nil
		})
		return err
	})
	if err := s.db.SendBatch(ctx, b).Close(); err != nil {
		return nil, nil, err
	}
	return all, auto, nil
}

func ignored(n, gone, acted int) bool { return n >= 5 && acted == 0 && gone*5 >= n*4 }

// SetNudge records what the user did: dismiss, acted (also "log as planned"), or snooze for a day.
func (s *Service) SetNudge(ctx context.Context, id, action string, now time.Time) error {
	var state string
	var until *time.Time
	switch action {
	case "dismiss":
		state = "dismissed"
	case "acted":
		state = "acted"
	case "snooze":
		t := now.Add(24 * time.Hour)
		until = &t
	}
	return s.db.One(ctx, `UPDATE ledger.nudges SET state = coalesce(nullif($3::text, ''), state), snoozed_until = coalesce($4, snoozed_until)
		WHERE user_id = $1 AND id = $2`, s.db.UserID, id, state, until)
}

// SetMute turns a kind off, or back on. Turning one on is remembered, so an ignored kind the user asked for is not auto-muted again.
func (s *Service) SetMute(ctx context.Context, kind string, muted bool) error {
	_, err := s.db.Exec(ctx, `INSERT INTO ledger.nudge_mutes (user_id, kind, enabled) VALUES ($1, $2, $3)
		ON CONFLICT (user_id, kind) DO UPDATE SET enabled = excluded.enabled`, s.db.UserID, kind, !muted)
	return err
}

// Tick runs the rules and delivers what passes the cap. Inserting first means a crash never repeats a message.
func (s *Service) Tick(ctx context.Context, now time.Time) error {
	// Old nudges are dropped, so the table stays small however long the app runs.
	if _, err := s.db.Exec(ctx, `DELETE FROM ledger.nudges WHERE user_id = $1 AND created_at < $2`, s.db.UserID, now.Add(-nudgeKeep)); err != nil {
		return err
	}
	if h := now.In(ist.Loc).Hour(); h < 8 || h >= 22 {
		return nil // silence is a feature
	}
	st, err := s.State(ctx, now)
	if err != nil {
		return err
	}
	all := st.Rules()
	if len(all) == 0 {
		return nil
	}
	ids := make([]string, len(all))
	for i, n := range all {
		ids[i] = n.ID
	}
	seen := map[string]bool{}
	var sent int
	var id string
	b := &pgx.Batch{}
	b.Queue(`SELECT id FROM ledger.nudges WHERE user_id = $1 AND id = ANY($2)`, s.db.UserID, ids).Query(func(rows pgx.Rows) error {
		_, err := pgx.ForEachRow(rows, []any{&id}, func() error { seen[id] = true; return nil })
		return err
	})
	b.Queue(`SELECT count(*) FROM ledger.nudges WHERE user_id = $1 AND created_at >= $2 AND kind <> $3`, s.db.UserID, ist.Midnight(now), kindWeek).
		QueryRow(func(row pgx.Row) error { return row.Scan(&sent) })
	if err := s.db.SendBatch(ctx, b).Close(); err != nil {
		return err
	}
	muted, _, err := s.muted(ctx, now)
	if err != nil {
		return err
	}
	for _, n := range pick(all, seen, muted, maxPerDay-sent) {
		tag, err := s.db.Exec(ctx, `INSERT INTO ledger.nudges (user_id, `+nudgeColumns+`) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)
			ON CONFLICT (user_id, id) DO NOTHING`,
			s.db.UserID, n.ID, n.Kind, n.Title, n.Body, n.Tone, n.ActionLabel, n.ActionHref, n.Ref, n.StakePaise, n.State, n.SnoozedUntil, now)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 1 && (kinds[n.Kind].urgent || n.Kind == kindWeek) {
			s.push.Push(ctx, n.Title, n.Body, "nudge-"+n.Kind, "/copilot")
		}
	}
	return nil
}

// Run ticks every interval, and straight away when a transaction lands.
func (s *Service) Run(ctx context.Context, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		tctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
		done := cwlog.Job(ctx, "copilot")
		err := s.Tick(tctx, time.Now())
		done(err)
		if err != nil {
			log.Printf("copilot: %v", err)
		}
		cancel()
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-s.poke:
		}
	}
}

// WantView is a parked want with today's answer for it.
type WantView struct {
	Want
	Check *CheckResult `json:"check,omitempty"`
}

func (s *Service) Wants(ctx context.Context, now time.Time) ([]WantView, error) {
	st, err := s.State(ctx, now)
	if err != nil {
		return nil, err
	}
	out := make([]WantView, 0, len(st.Wants))
	for _, w := range st.Wants {
		v := WantView{Want: w}
		if w.Status == "parked" {
			c := st.Check(CheckInput{Name: w.Name, AmountPaise: w.AmountPaise, Need: w.Need, Uses: w.Uses})
			v.Check = &c
		}
		out = append(out, v)
	}
	return out, nil
}

func (s *Service) CreateWant(ctx context.Context, w Want, now time.Time) error {
	tag, err := s.db.Exec(ctx, `INSERT INTO ledger.wants (user_id, `+wantColumns+`)
		SELECT $1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12
		WHERE (SELECT count(*) FROM ledger.wants WHERE user_id = $1) < $13`,
		s.db.UserID, bson.NewObjectID(), w.Name, w.AmountPaise, w.Need, w.Uses, w.Link, w.RemindAt, w.Status, w.BoughtAt, w.Glad, now, maxWants)
	if err == nil && tag.RowsAffected() == 0 {
		return errTooMany
	}
	s.Invalidate()
	return err
}

// SetWant moves a want: bought, dropped or parked again, or records whether the user is glad they bought it.
func (s *Service) SetWant(ctx context.Context, id bson.ObjectID, status string, glad *bool, now time.Time) error {
	err := s.db.One(ctx, `UPDATE ledger.wants SET status = coalesce(nullif($3::text, ''), status),
			bought_at = CASE WHEN $3::text = 'bought' THEN $4 ELSE bought_at END, glad = coalesce($5, glad)
		WHERE user_id = $1 AND id = $2`, s.db.UserID, id, status, now, glad)
	s.Invalidate()
	return err
}

func (s *Service) DeleteWant(ctx context.Context, id bson.ObjectID) error {
	err := s.db.One(ctx, `DELETE FROM ledger.wants WHERE user_id = $1 AND id = $2`, s.db.UserID, id)
	s.Invalidate()
	return err
}
