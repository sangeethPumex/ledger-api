// Package profile stores the single "about me" record: salary, SIP/commitment totals, buffer, holdings typed by hand, goals.
package profile

import (
	"context"
	"errors"
	"ledger-backend/internal/db"
	"net/http"
	"strings"
	"time"

	"ledger-backend/internal/httpx"
	"ledger-backend/internal/ist"
)

// Amounts are rupees as typed by the user.
type Holding struct {
	Invested float64 `json:"invested" db:"invested"`
	Current  float64 `json:"current" db:"current"`
}

// Prior is spend and income from before tracking began, for one month ("YYYY-MM").
type Prior struct {
	YM     string  `json:"ym" db:"ym"`
	Spent  float64 `json:"spent" db:"spent"`
	Income float64 `json:"income" db:"income"`
}

type Profile struct {
	Salary       float64   `json:"salary" db:"salary"`
	SalaryDay    int       `json:"salaryDay" db:"salary_day"`
	SIP          float64   `json:"sip" db:"sip"` // used only while no funds are tracked
	FixedMonthly float64   `json:"fixedMonthly" db:"fixed_monthly"`
	BufferTarget float64   `json:"bufferTarget" db:"buffer_target"`
	MF           Holding   `json:"mf" db:"mf"` // used only while no funds are tracked
	Stocks       Holding   `json:"stocks" db:"stocks"`
	Other        Holding   `json:"other" db:"other"`
	Goals        string    `json:"goals" db:"goals"`
	Prior        Prior     `json:"prior" db:"prior"`
	Memory       []string  `json:"memory" db:"memory"` // goals and preferences the AI noted from chats; changed only by Remember/Forget
	UpdatedAt    time.Time `json:"updatedAt" db:"updated_at"`
}

func neg(v ...float64) bool {
	for _, x := range v {
		if x < 0 || x != x { // negative or NaN
			return true
		}
	}
	return false
}

func (p *Profile) Validate() string {
	switch {
	case p.SalaryDay < 1 || p.SalaryDay > 31:
		return "salaryDay must be 1-31"
	case neg(p.Salary, p.SIP, p.FixedMonthly, p.BufferTarget, p.MF.Invested, p.MF.Current, p.Stocks.Invested, p.Stocks.Current, p.Other.Invested, p.Other.Current, p.Prior.Spent, p.Prior.Income):
		return "amounts must not be negative"
	case len(p.Goals) > 5000:
		return "goals too long"
	}
	return ""
}

type Service struct{ db *db.DB }

func NewService(d *db.DB) *Service { return &Service{d} }

// Money is paise in Postgres and rupees here. A profile that was never saved has no update time, which reads as the zero time.
const selectSQL = `SELECT salary_paise / 100.0 AS salary, salary_day, sip_paise / 100.0 AS sip, fixed_monthly_paise / 100.0 AS fixed_monthly,
	buffer_target_paise / 100.0 AS buffer_target,
	json_build_object('invested', mf_invested_paise / 100.0, 'current', mf_current_paise / 100.0) AS mf,
	json_build_object('invested', stocks_invested_paise / 100.0, 'current', stocks_current_paise / 100.0) AS stocks,
	json_build_object('invested', other_invested_paise / 100.0, 'current', other_current_paise / 100.0) AS other,
	goals, json_build_object('ym', prior_month, 'spent', prior_spent_paise / 100.0, 'income', prior_income_paise / 100.0) AS prior,
	memory, coalesce(updated_at, '0001-01-01 00:00:00+00') AS updated_at
	FROM ledger.profiles WHERE user_id = $1`

// Get returns the saved profile, or a blank one (salary day 1, zero UpdatedAt) when none exists yet.
func (s *Service) Get(ctx context.Context) (*Profile, error) {
	p, err := db.Get[Profile](ctx, s.db, selectSQL, s.db.UserID)
	if errors.Is(err, db.ErrNotFound) {
		return &Profile{SalaryDay: 1}, nil
	}
	return &p, err
}

// stampPrior decides which month the before-Catalyst figures belong to: the client never sets it. Unchanged amounts keep their old
// month, so re-saving next month does not re-apply last month's spend.
func stampPrior(old, in Prior, now time.Time) Prior {
	if in.Spent == old.Spent && in.Income == old.Income && old.YM != "" {
		in.YM = old.YM
	} else {
		in.YM = now.In(ist.Loc).Format("2006-01")
	}
	return in
}

// Put saves everything but memory, so a save from About Me cannot undo a fact the AI noted meanwhile.
func (s *Service) Put(ctx context.Context, p Profile) error {
	old, err := s.Get(ctx)
	if err != nil {
		return err
	}
	p.UpdatedAt = time.Now().UTC()
	p.Prior = stampPrior(old.Prior, p.Prior, p.UpdatedAt)
	_, err = s.db.Exec(ctx, `INSERT INTO ledger.profiles (user_id, salary_paise, salary_day, sip_paise, fixed_monthly_paise, buffer_target_paise,
			mf_invested_paise, mf_current_paise, stocks_invested_paise, stocks_current_paise, other_invested_paise, other_current_paise,
			goals, prior_month, prior_spent_paise, prior_income_paise, updated_at)
		VALUES ($1, round($2::numeric * 100), $3, round($4::numeric * 100), round($5::numeric * 100), round($6::numeric * 100),
			round($7::numeric * 100), round($8::numeric * 100), round($9::numeric * 100), round($10::numeric * 100), round($11::numeric * 100), round($12::numeric * 100),
			$13, $14, round($15::numeric * 100), round($16::numeric * 100), $17)
		ON CONFLICT (user_id) DO UPDATE SET (salary_paise, salary_day, sip_paise, fixed_monthly_paise, buffer_target_paise,
				mf_invested_paise, mf_current_paise, stocks_invested_paise, stocks_current_paise, other_invested_paise, other_current_paise,
				goals, prior_month, prior_spent_paise, prior_income_paise, updated_at)
			= (EXCLUDED.salary_paise, EXCLUDED.salary_day, EXCLUDED.sip_paise, EXCLUDED.fixed_monthly_paise, EXCLUDED.buffer_target_paise,
				EXCLUDED.mf_invested_paise, EXCLUDED.mf_current_paise, EXCLUDED.stocks_invested_paise, EXCLUDED.stocks_current_paise,
				EXCLUDED.other_invested_paise, EXCLUDED.other_current_paise, EXCLUDED.goals, EXCLUDED.prior_month, EXCLUDED.prior_spent_paise,
				EXCLUDED.prior_income_paise, EXCLUDED.updated_at)`,
		s.db.UserID, p.Salary, p.SalaryDay, p.SIP, p.FixedMonthly, p.BufferTarget, p.MF.Invested, p.MF.Current, p.Stocks.Invested, p.Stocks.Current,
		p.Other.Invested, p.Other.Current, p.Goals, p.Prior.YM, p.Prior.Spent, p.Prior.Income, p.UpdatedAt)
	return err
}

const maxMemory, maxFactLen = 30, 200

// Remember appends one fact once, keeping the newest maxMemory. It is a single atomic statement, safe beside concurrent saves.
func (s *Service) Remember(ctx context.Context, fact string) error {
	fact = strings.TrimSpace(fact)
	if fact == "" || len(fact) > maxFactLen {
		return errors.New("fact must be 1-200 characters")
	}
	_, err := s.db.Exec(ctx, `INSERT INTO ledger.profiles AS p (user_id, memory) VALUES ($1, ARRAY[$2::text])
		ON CONFLICT (user_id) DO UPDATE SET memory = (p.memory || $2::text)[greatest(1, cardinality(p.memory) + 2 - $3::int):]
		WHERE NOT $2::text = ANY(p.memory)`, s.db.UserID, fact, maxMemory)
	return err
}

func (s *Service) Forget(ctx context.Context, fact string) error {
	_, err := s.db.Exec(ctx, `UPDATE ledger.profiles SET memory = array_remove(memory, $2) WHERE user_id = $1`, s.db.UserID, fact)
	return err
}

type Controller struct{ svc *Service }

func NewController(svc *Service) *Controller { return &Controller{svc} }

func (c *Controller) Get(w http.ResponseWriter, r *http.Request) {
	p, err := c.svc.Get(r.Context())
	if err != nil {
		httpx.Err(w, 500, "could not load profile")
		return
	}
	httpx.WriteJSON(w, 200, p)
}

func (c *Controller) Put(w http.ResponseWriter, r *http.Request) {
	var p Profile
	if !httpx.Decode(w, r, &p) {
		return
	}
	if msg := p.Validate(); msg != "" {
		httpx.Err(w, 400, msg)
		return
	}
	if err := c.svc.Put(r.Context(), p); err != nil {
		httpx.Err(w, 500, "could not save profile")
		return
	}
	w.WriteHeader(204)
}

func (c *Controller) Forget(w http.ResponseWriter, r *http.Request) {
	fact := r.URL.Query().Get("fact")
	if fact == "" {
		httpx.Err(w, 400, "fact required")
		return
	}
	if err := c.svc.Forget(r.Context(), fact); err != nil {
		httpx.Err(w, 500, "could not forget")
		return
	}
	w.WriteHeader(204)
}

func RegisterRoutes(mux *http.ServeMux, c *Controller, auth func(http.Handler) http.Handler) {
	mux.Handle("GET /profile", auth(http.HandlerFunc(c.Get)))
	mux.Handle("PUT /profile", auth(http.HandlerFunc(c.Put)))
	mux.Handle("DELETE /profile/memory", auth(http.HandlerFunc(c.Forget)))
}
