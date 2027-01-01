package findings

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"ledger-backend/internal/activity"
	"ledger-backend/internal/cwlog"
	"ledger-backend/internal/db"
	"ledger-backend/internal/ist"
	"ledger-backend/internal/module/accounts"
	"ledger-backend/internal/module/categories"
	"ledger-backend/internal/module/copilot"
	"ledger-backend/internal/module/insights"
	"ledger-backend/internal/module/mandates"
	"ledger-backend/internal/module/vendors"
)

const (
	aiGap     = 12 * time.Hour // the model is asked about one finding at most this often
	aiBatch   = 8
	briefSize = 8
	outcomeOn = 14 * 24 * time.Hour // how long a checked prediction stays on show
	keep      = 400 * 24 * time.Hour
)

const columns = `id, kind, type, pages, title, body, tone, href, stake_paise, action, ai_note, outcome, created_at`

type Service struct {
	db         *db.DB
	copilot    *copilot.Service
	insights   *insights.Service
	vendors    *vendors.Service
	accounts   *accounts.Service
	categories *categories.Service
	mandates   *mandates.Service
	llm        Chatter // nil: findings carry no AI text

	mu   sync.Mutex // one refresh at a time
	poke chan struct{}
}

func NewService(d *db.DB, cop *copilot.Service, in *insights.Service, v *vendors.Service, acc *accounts.Service, cat *categories.Service, m *mandates.Service, llm Chatter) *Service {
	return &Service{db: d, copilot: cop, insights: in, vendors: v, accounts: acc, categories: cat, mandates: m, llm: llm, poke: make(chan struct{}, 1)}
}

// Poke asks for a refresh soon. Non-blocking.
func (s *Service) Poke() {
	select {
	case s.poke <- struct{}{}:
	default:
	}
}

// Run refreshes at start, every interval and shortly after a poke.
func (s *Service) Run(ctx context.Context, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		if activity.Allow(false) {
			rctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
			done := cwlog.Job(ctx, "findings")
			err := s.Refresh(rctx, time.Now())
			done(err)
			if err != nil {
				log.Printf("findings: %v", err)
			}
			cancel()
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-s.poke:
			// Messages often land in bursts; let them settle so they cost one refresh.
			select {
			case <-time.After(20 * time.Second):
			case <-ctx.Done():
				return
			}
		}
	}
}

// Refresh brings the stored findings up to date, then lets the model work on the new ones. A failing model never loses a finding.
func (s *Service) Refresh(ctx context.Context, now time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	in, err := s.gather(ctx, now)
	if err != nil {
		return err
	}
	if err := s.closeForecasts(ctx, now); err != nil {
		return err
	}
	if err := s.save(ctx, Detect(*in), now); err != nil {
		return err
	}
	if s.llm == nil {
		return nil
	}
	return errors.Join(s.guessCategories(ctx, now), s.explain(ctx, now), s.writeBrief(ctx, now))
}

func (s *Service) gather(ctx context.Context, now time.Time) (*Input, error) {
	s.copilot.Invalidate()
	st, err := s.copilot.State(ctx, now)
	if err != nil {
		return nil, err
	}
	in := &Input{State: st}
	un, err := s.vendors.Unmatched(ctx)
	if err != nil {
		return nil, err
	}
	in.Unknown = un.Clusters
	over, err := s.insights.Overview(ctx, now)
	if err != nil {
		return nil, err
	}
	in.Anomalies = over.Anomalies
	accs, err := s.accounts.List(ctx)
	if err != nil {
		return nil, err
	}
	for _, a := range accs {
		in.Accounts = append(in.Accounts, Account{ID: a.ID.Hex(), Name: a.Name, Paise: a.BalancePaise})
	}
	if in.Recent, err = db.All[Pay](ctx, s.db, `SELECT s.id::text AS id, coalesce(s.vendor_id::text, lower(coalesce(nullif(s.raw_vendor, ''), s.upi_id))) AS key,
			coalesce(v.name, nullif(s.raw_vendor, ''), nullif(s.upi_id, ''), 'a payee') AS name, s.paise, s.occurred_at AS at
		FROM ledger.spend s LEFT JOIN ledger.vendors v ON v.user_id = s.user_id AND v.id = s.vendor_id
		WHERE s.user_id = $1 AND s.occurred_at >= $2 ORDER BY s.occurred_at, s.id`, s.db.UserID, now.AddDate(0, 0, -14).UTC()); err != nil {
		return nil, err
	}
	month := ist.Midnight(now).AddDate(0, 0, 1-now.In(ist.Loc).Day())
	if in.Budgets, err = db.All[CategoryMonth](ctx, s.db, `SELECT b.category_id::text AS categoryid, c.name, b.limit_paise AS limit,
			coalesce(sum(p.paise), 0)::bigint AS spent, count(p.id)::int AS payments
		FROM ledger.budgets b
		JOIN ledger.categories c ON c.user_id = b.user_id AND c.id = b.category_id
		LEFT JOIN ledger.spend_parts p ON p.user_id = b.user_id AND p.category_id = b.category_id AND p.occurred_at >= $2 AND p.occurred_at < $3
		WHERE b.user_id = $1 GROUP BY b.category_id, c.name, b.limit_paise`, s.db.UserID, month.UTC(), month.AddDate(0, 1, 0).UTC()); err != nil {
		return nil, err
	}
	if in.Owed, err = db.All[Owed](ctx, s.db, `SELECT person, sum(paise)::bigint AS paise, min(at) AS since FROM (
			SELECT owed_from AS person, owed_paise - repaid_paise AS paise, occurred_at AS at
			FROM ledger.transactions WHERE user_id = $1 AND owed_paise > repaid_paise
			UNION ALL
			SELECT person, amount_paise, created_at FROM ledger.debts WHERE user_id = $1 AND paid_at IS NULL
		) o GROUP BY person`, s.db.UserID); err != nil {
		return nil, err
	}
	names, err := db.All[struct{ Name string }](ctx, s.db, `SELECT name FROM ledger.mandates WHERE user_id = $1
		UNION SELECT name FROM ledger.emis WHERE user_id = $1`, s.db.UserID)
	if err != nil {
		return nil, err
	}
	for _, n := range names {
		in.Tracked = append(in.Tracked, n.Name)
	}
	loans, err := db.All[struct {
		Name string
		Rate float64
	}](ctx, s.db, `SELECT name, rate::float8 AS rate FROM ledger.emis WHERE user_id = $1 AND rate IS NOT NULL
		AND CASE WHEN balance_paise IS NOT NULL THEN balance_paise > 0 ELSE paid < total END ORDER BY rate DESC LIMIT 1`, s.db.UserID)
	if err != nil {
		return nil, err
	}
	if len(loans) > 0 {
		in.LoanName, in.LoanRate = loans[0].Name, loans[0].Rate
	}
	return in, nil
}

// save writes what holds now and resolves what no longer does. The user's answers are never overwritten.
func (s *Service) save(ctx context.Context, fs []Finding, now time.Time) error {
	ids := make([]string, len(fs))
	for i, f := range fs {
		ids[i] = f.ID
		// A category already guessed is kept, and so is the note while the facts read the same.
		if _, err := s.db.Exec(ctx, `INSERT INTO ledger.findings AS f (user_id, id, kind, type, pages, title, body, tone, href, stake_paise, action, created_at, updated_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $12)
			ON CONFLICT (user_id, id) DO UPDATE SET pages = excluded.pages, title = excluded.title, tone = excluded.tone, href = excluded.href,
				stake_paise = excluded.stake_paise, body = excluded.body, state = 'open', updated_at = excluded.updated_at,
				action = CASE WHEN f.action ? 'category_id' AND NOT excluded.action ? 'vendor_id'
					THEN excluded.action || jsonb_build_object('category_id', f.action->'category_id') ELSE excluded.action END,
				ai_note = CASE WHEN f.body = excluded.body OR f.kind = 'unknown_payee' THEN f.ai_note ELSE '' END
			WHERE f.state IN ('open', 'resolved')`,
			s.db.UserID, f.ID, f.Kind, f.Type, f.Pages, f.Title, f.Body, f.Tone, f.Href, f.StakePaise, f.Action, now); err != nil {
			return err
		}
	}
	if _, err := s.db.Exec(ctx, `UPDATE ledger.findings SET state = 'resolved', updated_at = $3
		WHERE user_id = $1 AND state = 'open' AND type <> 'brief' AND NOT (id = ANY($2))`, s.db.UserID, ids, now); err != nil {
		return err
	}
	_, err := s.db.Exec(ctx, `DELETE FROM ledger.findings WHERE user_id = $1 AND updated_at < $2`, s.db.UserID, now.Add(-keep))
	return err
}

// closeForecasts checks last month's budget predictions against what was spent.
func (s *Service) closeForecasts(ctx context.Context, now time.Time) error {
	month := ist.Midnight(now).AddDate(0, 0, 1-now.In(ist.Loc).Day())
	old, err := db.All[struct {
		ID        string
		Action    Action
		CreatedAt time.Time
	}](ctx, s.db, `SELECT id, action, created_at FROM ledger.findings WHERE user_id = $1 AND kind = 'budget_forecast'
		AND outcome = '' AND created_at < $2`, s.db.UserID, month.UTC())
	if err != nil {
		return err
	}
	for _, f := range old {
		start := ist.Midnight(f.CreatedAt).AddDate(0, 0, 1-f.CreatedAt.In(ist.Loc).Day())
		var spent int64
		if err := s.db.QueryRow(ctx, `SELECT coalesce(sum(paise), 0)::bigint FROM ledger.spend_parts
			WHERE user_id = $1 AND category_id = $2 AND occurred_at >= $3 AND occurred_at < $4`,
			s.db.UserID, f.Action.CategoryID, start.UTC(), start.AddDate(0, 1, 0).UTC()).Scan(&spent); err != nil {
			return err
		}
		if _, err := s.db.Exec(ctx, `UPDATE ledger.findings SET state = 'resolved', updated_at = $3, outcome = $4 WHERE user_id = $1 AND id = $2`,
			s.db.UserID, f.ID, now, fmt.Sprintf("Predicted %s for %s; the month ended at %s.",
				copilot.Rs(f.Action.AmountPaise), start.Format("January"), copilot.Rs(spent))); err != nil {
			return err
		}
	}
	return nil
}

// due are the open findings the model has not been asked about lately. They are stamped first, so a failing model is not
// asked again and again.
func (s *Service) due(ctx context.Context, now time.Time, where string) ([]Finding, error) {
	fs, err := db.All[Finding](ctx, s.db, `SELECT `+columns+` FROM ledger.findings WHERE user_id = $1 AND state = 'open'
		AND (ai_at IS NULL OR ai_at < $2) AND `+where+` ORDER BY stake_paise DESC, id LIMIT $3`, s.db.UserID, now.Add(-aiGap), aiBatch)
	if err != nil || len(fs) == 0 {
		return nil, err
	}
	ids := make([]string, len(fs))
	for i, f := range fs {
		ids[i] = f.ID
	}
	_, err = s.db.Exec(ctx, `UPDATE ledger.findings SET ai_at = $3 WHERE user_id = $1 AND id = ANY($2)`, s.db.UserID, ids, now)
	return fs, err
}

func (s *Service) guessCategories(ctx context.Context, now time.Time) error {
	fs, err := s.due(ctx, now, `kind = 'unknown_payee' AND NOT action ? 'category_id' AND NOT action ? 'vendor_id'`)
	if err != nil || len(fs) == 0 {
		return err
	}
	cats, err := s.categories.List(ctx)
	if err != nil {
		return err
	}
	names := make([]string, len(cats))
	byName := map[string]string{}
	for i, c := range cats {
		names[i], byName[c.Name] = c.Name, c.ID.Hex()
	}
	examples, err := db.All[Known](ctx, s.db, `SELECT v.name AS vendor, c.name AS category FROM ledger.vendors v
		JOIN ledger.categories c ON c.user_id = v.user_id AND c.id = v.category_id
		LEFT JOIN ledger.transactions t ON t.user_id = v.user_id AND t.vendor_id = v.id
		WHERE v.user_id = $1 GROUP BY v.name, c.name ORDER BY count(t.id) DESC LIMIT 40`, s.db.UserID)
	if err != nil {
		return err
	}
	payees := make([]map[string]any, len(fs))
	for i, f := range fs {
		payees[i] = map[string]any{"i": i, "name": f.Action.Name, "keys": f.Action.Keys, "facts": f.Body}
	}
	guesses, err := categorise(ctx, s.llm, names, examples, payees)
	if err != nil {
		return fmt.Errorf("categorise: %w", err)
	}
	for i, g := range guesses {
		note := "Looks like " + g.Category + "."
		if g.Why != "" {
			note = "Looks like " + g.Category + ": " + g.Why
		}
		if _, err := s.db.Exec(ctx, `UPDATE ledger.findings SET ai_note = $3, action = action || jsonb_build_object('category_id', $4::text)
			WHERE user_id = $1 AND id = $2`, s.db.UserID, fs[i].ID, note, byName[g.Category]); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) explain(ctx context.Context, now time.Time) error {
	fs, err := s.due(ctx, now, `type IN ('issue', 'prediction', 'recommendation') AND ai_note = ''`)
	if err != nil || len(fs) == 0 {
		return err
	}
	notes, err := advise(ctx, s.llm, fs)
	if err != nil {
		return fmt.Errorf("advise: %w", err)
	}
	for i, note := range notes {
		if _, err := s.db.Exec(ctx, `UPDATE ledger.findings SET ai_note = $3 WHERE user_id = $1 AND id = $2`, s.db.UserID, fs[i].ID, note); err != nil {
			return err
		}
	}
	return nil
}

// writeBrief writes one briefing a day.
func (s *Service) writeBrief(ctx context.Context, now time.Time) error {
	bid := id("brief", now.In(ist.Loc).Format("2006-01-02"))
	var have bool
	if err := s.db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM ledger.findings WHERE user_id = $1 AND id = $2)`, s.db.UserID, bid).Scan(&have); err != nil || have {
		return err
	}
	open, err := s.Open(ctx, briefSize)
	if err != nil || len(open) == 0 {
		return err
	}
	text, err := brief(ctx, s.llm, open)
	if err != nil {
		return fmt.Errorf("brief: %w", err)
	}
	if text == "" {
		return nil
	}
	if _, err := s.db.Exec(ctx, `DELETE FROM ledger.findings WHERE user_id = $1 AND type = 'brief'`, s.db.UserID); err != nil {
		return err
	}
	_, err = s.db.Exec(ctx, `INSERT INTO ledger.findings (user_id, id, kind, type, title, body, tone, ai_note, created_at, updated_at)
		VALUES ($1, $2, 'brief', 'brief', 'Today', '', 'info', $3, $4, $4) ON CONFLICT (user_id, id) DO NOTHING`, s.db.UserID, bid, text, now)
	return err
}

// Open is what waits for the user, biggest money first.
func (s *Service) Open(ctx context.Context, limit int) ([]Finding, error) {
	return db.All[Finding](ctx, s.db, `SELECT `+columns+` FROM ledger.findings WHERE user_id = $1 AND state = 'open' AND type <> 'brief'
		ORDER BY stake_paise DESC, created_at DESC, id LIMIT $2`, s.db.UserID, limit)
}

// Overview is everything the pages show.
type Overview struct {
	Items   []Finding `json:"items"`
	Checked []Finding `json:"checked"` // predictions that have since been compared with what happened
	Brief   string    `json:"brief"`
	BriefAt time.Time `json:"brief_at,omitzero"`
}

func (s *Service) Overview(ctx context.Context, now time.Time) (*Overview, error) {
	items, err := s.Open(ctx, 60)
	if err != nil {
		return nil, err
	}
	checked, err := db.All[Finding](ctx, s.db, `SELECT `+columns+` FROM ledger.findings WHERE user_id = $1 AND outcome <> '' AND updated_at > $2
		ORDER BY updated_at DESC LIMIT 10`, s.db.UserID, now.Add(-outcomeOn))
	if err != nil {
		return nil, err
	}
	o := &Overview{Items: list(items), Checked: list(checked)}
	briefs, err := db.All[Finding](ctx, s.db, `SELECT `+columns+` FROM ledger.findings WHERE user_id = $1 AND type = 'brief' AND created_at >= $2
		ORDER BY created_at DESC LIMIT 1`, s.db.UserID, ist.Midnight(now).UTC())
	if err != nil {
		return nil, err
	}
	if len(briefs) > 0 {
		o.Brief, o.BriefAt = briefs[0].AINote, briefs[0].CreatedAt
	}
	return o, nil
}

// list keeps an empty result [] in JSON, not null: the pages filter it.
func list(fs []Finding) []Finding { return append([]Finding{}, fs...) }

// ErrAnswer is a message safe to show for a 400.
type ErrAnswer string

func (e ErrAnswer) Error() string { return string(e) }

// Answer is what the user did. Action: accept, done or dismiss. CategoryID and Name override the suggestion on accept.
type Answer struct {
	Action     string `json:"action"`
	CategoryID string `json:"category_id"`
	Name       string `json:"name"`
}

func (s *Service) Answer(ctx context.Context, fid string, a Answer, now time.Time) error {
	f, err := db.Get[Finding](ctx, s.db, `SELECT `+columns+` FROM ledger.findings WHERE user_id = $1 AND id = $2 AND state = 'open'`, s.db.UserID, fid)
	if err != nil {
		return err
	}
	state := "done"
	switch a.Action {
	case "done":
	case "dismiss":
		state = "dismissed"
	case "accept":
		if err := s.accept(ctx, f.Action, a); err != nil {
			return err
		}
		s.copilot.Invalidate()
	default:
		return ErrAnswer("action must be accept, done or dismiss")
	}
	if err := s.db.One(ctx, `UPDATE ledger.findings SET state = $3, updated_at = $4 WHERE user_id = $1 AND id = $2`, s.db.UserID, fid, state, now); err != nil {
		return err
	}
	// Today's briefing may speak of what was just settled, so it is written again.
	if _, err := s.db.Exec(ctx, `DELETE FROM ledger.findings WHERE user_id = $1 AND type = 'brief'`, s.db.UserID); err != nil {
		return err
	}
	s.Poke()
	return nil
}

func (s *Service) accept(ctx context.Context, act Action, a Answer) error {
	name := strings.TrimSpace(a.Name)
	if name == "" {
		name = act.Name
	}
	var cat *bson.ObjectID
	if hex := a.CategoryID; hex != "" || act.CategoryID != "" {
		if hex == "" {
			hex = act.CategoryID
		}
		id, err := bson.ObjectIDFromHex(hex)
		if err != nil {
			return ErrAnswer("unknown category")
		}
		cat = &id
	}
	switch act.Kind {
	case "link_payee":
		var vendor *bson.ObjectID
		if act.VendorID != "" {
			id, err := bson.ObjectIDFromHex(act.VendorID)
			if err != nil {
				return ErrAnswer("unknown vendor")
			}
			vendor, name, cat = &id, "", nil
		} else if cat == nil {
			return ErrAnswer("pick a category")
		}
		_, err := s.vendors.Link(ctx, act.Keys, vendor, name, cat)
		if errors.Is(err, vendors.ErrInvalid) {
			return ErrAnswer("that name or category cannot be used")
		}
		return err
	case "create_mandate":
		in := mandates.Input{Name: name, AmountPaise: act.AmountPaise, Frequency: act.Frequency, NextDue: act.NextDue}
		if cat != nil {
			in.CategoryID = cat.Hex()
		}
		m, msg := in.Parse()
		if msg != "" {
			return ErrAnswer(msg)
		}
		return s.mandates.Create(ctx, m)
	}
	return ErrAnswer("there is nothing to accept here")
}
