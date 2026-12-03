package dashboard

import (
	"context"
	"errors"
	"ledger-backend/internal/db"
	"log"
	"time"

	"golang.org/x/sync/errgroup"

	"ledger-backend/internal/ist"
	"ledger-backend/internal/module/copilot"
	"ledger-backend/internal/module/snapshots"
)

// monthDoc is one row of networth_months: an IST month ("2026-09"). The current month's row is rewritten on every dashboard load, so once
// the month rolls over it holds the last value seen: the month-end. Net worth is cash + investments; money owed is kept beside it, never
// subtracted. Cash and investments are absent on rows entered by hand; their owed comes from the loan statement.
type monthDoc struct {
	ID          string `db:"id"`
	Date        string `db:"date"`
	NetWorth    int64  `db:"net_worth"`
	Owed        *int64 `db:"owed"`
	Cash        *int64 `db:"cash"`
	Investments *int64 `db:"investments"`
}

const monthSQL = `SELECT to_char(month, 'YYYY-MM') AS id, recorded_on::text AS date, net_worth_paise AS net_worth, owed_paise AS owed,
	cash_paise AS cash, investments_paise AS investments FROM ledger.networth_months WHERE user_id = $1 AND month >= $2::text::date`

// NWPoint is one plotted point. Optional fields are absent when the figure was never recorded. Change is against the previous point
// in the same series (history, then each scenario).
type NWPoint struct {
	Date        string `json:"date"`
	NetWorth    int64  `json:"netWorthPaise"`
	Owed        *int64 `json:"owedPaise,omitempty"`
	Cash        *int64 `json:"cashPaise,omitempty"`
	Investments *int64 `json:"investmentsPaise,omitempty"`
	Change      int64  `json:"changePaise"`
}

type Scenario struct {
	Name        string    `json:"name"`
	Assumptions string    `json:"assumptions"`
	Points      []NWPoint `json:"points"`
}

type NetWorthResponse struct {
	History   []NWPoint  `json:"history"`
	Scenarios []Scenario `json:"scenarios"`
	Method    string     `json:"method"`
}

const projectionMethod = "Rule-based projection from your salary, recent average spending, SIPs and EMIs with fixed return assumptions. " +
	"It is not a statistical forecast and has not been validated against past data."

func (s *Service) record(ctx context.Context, now time.Time, p Position) error {
	t := now.In(ist.Loc)
	_, err := s.db.Exec(ctx, `INSERT INTO ledger.networth_months (user_id, month, recorded_on, net_worth_paise, owed_paise, cash_paise, investments_paise)
		VALUES ($1, $2::text::date, $3::text::date, $4, $5, $6, $7)
		ON CONFLICT (user_id, month) DO UPDATE SET recorded_on = EXCLUDED.recorded_on, net_worth_paise = EXCLUDED.net_worth_paise,
			owed_paise = EXCLUDED.owed_paise, cash_paise = EXCLUDED.cash_paise, investments_paise = EXCLUDED.investments_paise`,
		s.db.UserID, t.Format("2006-01")+"-01", t.Format("2006-01-02"), p.NetWorth, p.Liabilities, p.Cash, p.Current)
	return err
}

// lastMonthChange is net worth now against the last recorded month-end, if there is one.
func (s *Service) lastMonthChange(ctx context.Context, now time.Time, current int64) (change int64, since string, ok bool, err error) {
	t := now.In(ist.Loc)
	prev := time.Date(t.Year(), t.Month()-1, 1, 0, 0, 0, 0, ist.Loc).Format("2006-01-02")
	m, err := db.Get[monthDoc](ctx, s.db, monthSQL+` AND month = $2::text::date`, s.db.UserID, prev)
	if errors.Is(err, db.ErrNotFound) {
		return 0, "", false, nil
	}
	return current - m.NetWorth, m.Date, err == nil, err
}

// UseSnapshots makes net-worth history read the daily snapshot rows.
func (s *Service) UseSnapshots(sn *snapshots.Service) { s.snaps = sn }

// dailyPoints is one point per day from the snapshot table; nil when there is none (or no table yet), so the month rows alone are used.
func (s *Service) dailyPoints(ctx context.Context, from, to string) []NWPoint {
	if s.snaps == nil {
		return nil
	}
	rows, err := s.snaps.Range(ctx, from, to)
	if err != nil {
		log.Printf("dashboard: snapshots: %v", err)
		return nil
	}
	out := make([]NWPoint, 0, len(rows))
	for _, r := range rows {
		out = append(out, NWPoint{Date: r.Date, NetWorth: r.NetWorth, Owed: r.Owed, Cash: ptr(r.Cash), Investments: ptr(r.Investments)})
	}
	return out
}

func ptr(v int64) *int64 { return &v }

func newPoint(date string, cash, inv, owed int64) NWPoint {
	return NWPoint{Date: date, NetWorth: cash + inv, Owed: ptr(owed), Cash: ptr(cash), Investments: ptr(inv)}
}

func setChanges(pts []NWPoint, prev int64) {
	for i := range pts {
		pts[i].Change, prev = pts[i].NetWorth-prev, pts[i].NetWorth
	}
}

var scenarios = []struct {
	name        string
	annualRet   float64
	spendFactor float64
	note        string
}{
	{"Expected", 0.08, 1, "8% a year on investments; spending at your recent average"},
	{"Conservative", 0, 1.15, "No investment growth; spending 15% above your recent average"},
	{"Optimistic", 0.12, 0.9, "12% a year on investments; spending 10% below your recent average"},
}

// project rolls `from` forward `months` months under each scenario. u.MonthlyNet already has salary, spending, fixed costs, SIPs and EMIs
// taken out of cash, so scenarios only adjust discretionary spend, add the SIP to investments and grow them. EMI payments reduce
// cash (and so net worth) and the amount owed.
// ponytail: an EMI cuts what is owed by its full amount (interest ignored) and runs forever; refine with the amortisation schedule.
func project(from NWPoint, u Upcoming, now time.Time, months int) []Scenario {
	spend := u.AvgDailySpend * 30
	out := make([]Scenario, 0, len(scenarios))
	for _, sc := range scenarios {
		cash, inv, owed := *from.Cash, *from.Investments, *from.Owed
		pts := make([]NWPoint, 0, months)
		for i := 1; i <= months; i++ {
			cash += u.MonthlyNet + int64(float64(spend)*(1-sc.spendFactor))
			inv = int64(float64(inv)*(1+sc.annualRet/12)) + u.SipMonthly
			owed -= min(owed, u.EmiMonthly)
			pts = append(pts, newPoint(ist.Midnight(now).AddDate(0, i, 0).Format("2006-01-02"), cash, inv, owed))
		}
		setChanges(pts, from.NetWorth)
		out = append(out, Scenario{Name: sc.name, Assumptions: sc.note, Points: pts})
	}
	return out
}

// NetWorth is the recorded month-end history over the last `months` months plus three projection scenarios for the next three.
// The dashboard, the month rows and the daily snapshots are independent reads, so they run together.
func (s *Service) NetWorth(ctx context.Context, months int, now time.Time) (*NetWorthResponse, error) {
	r, err := ParsePeriod("month", "", "", now)
	if err != nil {
		return nil, err
	}
	t := now.In(ist.Loc)
	start := time.Date(t.Year(), t.Month()-time.Month(months), 1, 0, 0, 0, 0, ist.Loc).Format("2006-01")
	var (
		d       *Response
		docs    []monthDoc
		daily   []NWPoint
		g, gctx = errgroup.WithContext(ctx)
	)
	g.Go(func() (err error) { d, err = s.Get(gctx, r, "month", now); return }) // also records this month's row
	g.Go(func() (err error) {
		docs, err = db.All[monthDoc](gctx, s.db, monthSQL+` ORDER BY month`, s.db.UserID, start+"-01")
		return err
	})
	g.Go(func() error { daily = s.dailyPoints(gctx, start+"-01", t.Format("2006-01-02")); return nil })
	if err := g.Wait(); err != nil {
		return nil, err
	}
	// The month row was read while Get was still writing it, so put in memory what Get wrote (see record).
	cur := monthDoc{ID: t.Format("2006-01"), Date: t.Format("2006-01-02"), NetWorth: d.Position.NetWorth, Owed: ptr(d.Position.Liabilities), Cash: ptr(d.Position.Cash), Investments: ptr(d.Position.Current)}
	if n := len(docs); n > 0 && docs[n-1].ID == cur.ID {
		docs[n-1] = cur
	} else {
		docs = append(docs, cur)
	}
	hist := make([]NWPoint, 0, len(docs))
	for _, m := range docs {
		if len(daily) > 0 && m.Date >= daily[0].Date {
			break // the daily rows take over from the first day they cover
		}
		hist = append(hist, NWPoint{Date: m.Date, NetWorth: m.NetWorth, Owed: m.Owed, Cash: m.Cash, Investments: m.Investments})
	}
	hist = append(hist, daily...)
	now0 := newPoint(t.Format("2006-01-02"), d.Position.Cash, d.Position.Current, d.Position.Liabilities)
	// Today's snapshot is rewritten only every 15 minutes; the live figures just computed are fresher, so an edit shows at once.
	if n := len(hist); n > 0 && hist[n-1].Date == now0.Date {
		hist[n-1] = now0
	}
	setChanges(hist, 0)
	if len(hist) > 0 {
		hist[0].Change = 0
	}
	return &NetWorthResponse{History: hist, Scenarios: project(now0, d.Upcoming, now, 3), Method: projectionMethod}, nil
}

func (s *Service) UseCopilot(c *copilot.Service) { s.copilot = c }
