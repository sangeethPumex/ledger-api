package dashboard

import (
	"context"
	"github.com/jackc/pgx/v5"
	"ledger-backend/internal/db"
	"log"
	"sort"
	"sync"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"golang.org/x/sync/errgroup"

	"ledger-backend/internal/ist"
	"ledger-backend/internal/module/accounts"
	"ledger-backend/internal/module/cards"
	"ledger-backend/internal/module/copilot"
	"ledger-backend/internal/module/emis"
	"ledger-backend/internal/module/funds"
	"ledger-backend/internal/module/mandates"
	"ledger-backend/internal/module/profile"
	"ledger-backend/internal/module/snapshots"
	"ledger-backend/internal/module/stocks"
	"ledger-backend/internal/nim"
)

// Chatter is the LLM call (nim.Client satisfies it).
type Chatter interface {
	Chat(ctx context.Context, system, user string) (string, error)
	Complete(ctx context.Context, system string, msgs []nim.Message, tools []nim.Tool) (nim.Message, error)
}

type Service struct {
	db       *db.DB
	accounts *accounts.Service
	cards    *cards.Service
	profile  *profile.Service
	emis     *emis.Service
	funds    *funds.Service
	stocks   *stocks.Service
	mandates *mandates.Service
	llm      Chatter
	snaps    *snapshots.Service // daily rows; nil in tests
	copilot  *copilot.Service   // deterministic safe-to-spend and purchase answers; nil in tests
	findings func(context.Context) (any, error) // what the investigator has open; nil in tests
	wedding  copilot.WeddingSpend

	sumMu sync.Mutex
	sums  map[string]cachedSummary // 60 s dashboard summaries for the AI paths
}

func NewService(d *db.DB, a *accounts.Service, c *cards.Service, p *profile.Service, e *emis.Service, f *funds.Service, st *stocks.Service, m *mandates.Service, llm Chatter) *Service {
	return &Service{db: d, accounts: a, cards: c, profile: p, emis: e, funds: f, stocks: st, mandates: m, llm: llm, sums: map[string]cachedSummary{}}
}

type txnDoc struct {
	ID     bson.ObjectID  `json:"id"`
	Vendor string         `json:"vendor"`
	At     time.Time      `json:"at"`
	Paise  int64          `json:"paise"`
	Acc    *bson.ObjectID `json:"acc"`
	Card   *bson.ObjectID `json:"card"`
}

type flowDoc struct {
	ID    struct{ Dir, Name string }
	Paise int64
	Count int
	Txns  []txnDoc
}

type dayDoc struct {
	ID  string
	Sum int64
	Top struct {
		Vendor string `json:"vendor"`
		Cat    string `json:"cat"`
		Paise  int64  `json:"paise"`
	}
}

// counted is every income and spending line of a window as the dashboard sees it, parameters $1 user, $2 from, $3 to. Spending is the
// user's own part (what a friend owes back is taken off) with a split payment counted once per category. Transfers, refunds and card-bill
// payments never match. A saved vendor's name beats the raw SMS payee / UPI id; the flow name is the payer for income, else the category.
const counted = `WITH line AS (
		SELECT id, type, occurred_at, received_at, account_id, card_id, vendor_id, category_id, raw_vendor, upi_id, paise
		FROM ledger.spend_parts WHERE user_id = $1 AND occurred_at >= $2 AND occurred_at < $3
		UNION ALL
		SELECT id, type, occurred_at, received_at, account_id, card_id, vendor_id, category_id, raw_vendor, upi_id, amount_paise - owed_paise
		FROM ledger.transactions
		WHERE user_id = $1 AND occurred_at >= $2 AND occurred_at < $3 AND type = 'income' AND direction <> 'debit' AND amount_paise > owed_paise
	), named AS (
		SELECT l.id, l.occurred_at, l.received_at AS at, l.account_id, l.card_id, l.paise,
			CASE WHEN l.type = 'income' THEN 'in' ELSE 'out' END AS dir,
			coalesce(v.name, nullif(l.raw_vendor, ''), nullif(l.upi_id, ''), 'Unknown') AS label,
			coalesce(c.name, 'Uncategorised') AS cat,
			CASE WHEN l.type = 'income' THEN coalesce(v.name, nullif(l.raw_vendor, ''), nullif(l.upi_id, ''), 'Unknown')
				WHEN l.type = 'emi' THEN 'EMIs' ELSE coalesce(c.name, 'Uncategorised') END AS name
		FROM line l
		LEFT JOIN ledger.vendors v ON v.user_id = $1 AND v.id = l.vendor_id
		LEFT JOIN ledger.categories c ON c.user_id = $1 AND c.id = l.category_id
	)`

// aggregate classifies a window of transactions: totals per flow (income by payer, spend by category, and spend per vendor with
// investments left out, under dir "vendor", and what was bought on a credit card under dir "card") each with its biggest transactions, and spend per IST day with the day's biggest.
// Two queries in one round trip.
func (s *Service) aggregate(ctx context.Context, from, to time.Time) (flows []flowDoc, days []dayDoc, err error) {
	args := []any{s.db.UserID, from.UTC(), to.UTC(), investPattern}
	b := &pgx.Batch{}
	b.Queue(counted+`, grouped AS (
			SELECT dir, name, id, label, at, paise, account_id, card_id FROM named
			UNION ALL
			SELECT 'vendor', label, id, label, at, paise, account_id, card_id FROM named WHERE dir = 'out' AND cat !~* $4
			UNION ALL
			SELECT 'card', 'Charged to card', id, label, at, paise, account_id, card_id FROM named WHERE dir = 'out' AND card_id IS NOT NULL
		), ranked AS (
			SELECT *, row_number() OVER (PARTITION BY dir, name ORDER BY paise DESC, id) AS n FROM grouped
		)
		SELECT dir, name, sum(paise)::bigint, count(*),
			json_agg(json_build_object('id', id, 'vendor', label, 'at', at, 'paise', paise, 'acc', account_id, 'card', card_id) ORDER BY n) FILTER (WHERE n <= 8)
		FROM ranked GROUP BY dir, name ORDER BY dir, name`, args...).Query(func(rows pgx.Rows) error {
		var f flowDoc
		_, err := pgx.ForEachRow(rows, []any{&f.ID.Dir, &f.ID.Name, &f.Paise, &f.Count, &f.Txns}, func() error {
			flows = append(flows, f)
			f.Txns = nil // the next row must not reuse this one's array
			return nil
		})
		return err
	})
	b.Queue(counted+`
		SELECT to_char(occurred_at AT TIME ZONE 'Asia/Kolkata', 'YYYY-MM-DD') AS day, sum(paise)::bigint,
			(array_agg(json_build_object('vendor', label, 'cat', cat, 'paise', paise) ORDER BY paise DESC, id))[1]
		FROM named WHERE dir = 'out' AND name !~* $4 GROUP BY day ORDER BY day`, args...).Query(func(rows pgx.Rows) error {
		var d dayDoc
		_, err := pgx.ForEachRow(rows, []any{&d.ID, &d.Sum, &d.Top}, func() error {
			days = append(days, d)
			return nil
		})
		return err
	})
	return flows, days, s.db.SendBatch(ctx, b).Close()
}

// cardPayments sums the bill payments of a window, with the biggest ones: bank debits of type card_bill_payment and the ones recorded
// by hand, as the cards page counts them. nil when there are none. aggregate leaves them out: they are not new spending.
func (s *Service) cardPayments(ctx context.Context, from, to time.Time, n names) (*Flow, error) {
	type bill struct {
		ID    bson.ObjectID  `db:"id"`
		Paid  *bson.ObjectID `db:"paid_card_id"`
		Raw   string         `db:"raw_vendor"`
		At    time.Time      `db:"received_at"`
		Paise int64          `db:"amount_paise"`
		Acc   *bson.ObjectID `db:"account_id"`
		Card  *bson.ObjectID `db:"card_id"`
		Count int            `db:"count"`
		Total int64          `db:"total"`
	}
	// The window functions count and total every payment before the limit keeps the biggest.
	got, err := db.All[bill](ctx, s.db, `SELECT id, paid_card_id, raw_vendor, received_at, amount_paise, account_id, card_id,
			count(*) OVER () AS count, (sum(amount_paise) OVER ())::bigint AS total
		FROM (
			SELECT id, paid_card_id, raw_vendor, received_at, amount_paise, account_id, card_id
			FROM ledger.transactions
			WHERE user_id = $1 AND occurred_at >= $2 AND occurred_at < $3 AND type = 'card_bill_payment' AND direction <> 'credit'
			UNION ALL
			SELECT id, card_id, '', paid_at, amount_paise, account_id, NULL
			FROM ledger.card_payments WHERE user_id = $1 AND paid_at >= $2 AND paid_at < $3
		) p
		ORDER BY amount_paise DESC, id LIMIT 8`, s.db.UserID, from.UTC(), to.UTC())
	if err != nil || len(got) == 0 {
		return nil, err
	}
	f := &Flow{ID: billsID, Name: "Credit card bills", Tone: "card", Paise: got[0].Total, Count: got[0].Count, Txns: make([]TxnView, 0, len(got))}
	for _, t := range got {
		label := t.Raw
		if t.Paid != nil && n.card[*t.Paid] != "" {
			label = n.card[*t.Paid] // the card it paid, when linked
		} else if label == "" {
			label = "Card bill (card not chosen)"
		}
		f.Txns = append(f.Txns, TxnView{ID: t.ID.Hex(), Vendor: label, Source: n.source(t.Acc, t.Card), At: t.At.UTC().Format(time.RFC3339), Paise: t.Paise})
	}
	return f, nil
}

// charged is the card purchases of a window as the chart's source node, nil when there are none.
func (n names) charged(docs []flowDoc) *Flow {
	f := n.flows(docs, "card")
	if len(f) == 0 {
		return nil
	}
	f[0].ID, f[0].Tone = chargedID, "card"
	return &f[0]
}

type names struct{ acc, card map[bson.ObjectID]string }

func (s *Service) names(ctx context.Context) (names, []accounts.View, error) {
	var (
		accs    []accounts.View
		cs      []cards.Card
		g, gctx = errgroup.WithContext(ctx)
	)
	g.Go(func() (err error) { accs, err = s.accounts.List(gctx); return })
	g.Go(func() (err error) { cs, err = s.cards.List(gctx); return })
	if err := g.Wait(); err != nil {
		return names{}, nil, err
	}
	n := names{acc: map[bson.ObjectID]string{}, card: map[bson.ObjectID]string{}}
	for _, a := range accs {
		n.acc[a.ID] = a.Name
	}
	for _, c := range cs {
		n.card[c.ID] = c.Name
	}
	return n, accs, nil
}

func (n names) source(acc, card *bson.ObjectID) string {
	if acc != nil {
		return n.acc[*acc]
	}
	if card != nil {
		return n.card[*card]
	}
	return ""
}

func (n names) flows(docs []flowDoc, dir string) []Flow {
	var out []Flow
	for _, d := range docs {
		if d.ID.Dir != dir {
			continue
		}
		f := Flow{ID: dir + "-" + d.ID.Name, Name: d.ID.Name, Paise: d.Paise, Count: d.Count, Txns: make([]TxnView, 0, len(d.Txns))}
		f.Tone = "income"
		switch dir {
		case "out":
			f.Tone = classify(d.ID.Name)
		case "vendor":
			f.Tone = "spend"
		}
		for _, t := range d.Txns {
			f.Txns = append(f.Txns, TxnView{ID: t.ID.Hex(), Vendor: t.Vendor, Source: n.source(t.Acc, t.Card), At: t.At.UTC().Format(time.RFC3339), Paise: t.Paise})
		}
		out = append(out, f)
	}
	return out
}

func (s *Service) recent(ctx context.Context, r Range, n names, limit int64) ([]TxnView, error) {
	type doc struct {
		ID        bson.ObjectID  `db:"id"`
		Type      string         `db:"type"`
		Direction string         `db:"direction"`
		Paise     int64          `db:"amount_paise"`
		At        time.Time      `db:"received_at"`
		Vendor    string         `db:"vendor"`
		Bank      string         `db:"bank"`
		Last4     string         `db:"account_last4"`
		AccountID *bson.ObjectID `db:"account_id"`
		CardID    *bson.ObjectID `db:"card_id"`
	}
	// A saved vendor's name beats the raw SMS payee / UPI id.
	docs, err := db.All[doc](ctx, s.db, `SELECT t.id, t.type, t.direction, t.amount_paise, t.received_at, t.bank, t.account_last4, t.account_id, t.card_id,
			coalesce(v.name, nullif(t.raw_vendor, ''), nullif(t.upi_id, ''), 'Unknown') AS vendor
		FROM ledger.transactions t LEFT JOIN ledger.vendors v ON v.user_id = t.user_id AND v.id = t.vendor_id
		WHERE t.user_id = $1 AND t.occurred_at >= $2 AND t.occurred_at < $3
		ORDER BY t.received_at DESC, t.occurred_at DESC, t.id DESC LIMIT $4`, s.db.UserID, r.From.UTC(), r.To.UTC(), limit)
	if err != nil {
		return nil, err
	}
	out := make([]TxnView, 0, len(docs))
	for _, d := range docs {
		src := n.source(d.AccountID, d.CardID)
		if src == "" && d.Last4 != "" {
			src = d.Bank
		}
		credit := d.Direction == "credit" || (d.Direction == "" && (d.Type == "income" || d.Type == "refund"))
		out = append(out, TxnView{ID: d.ID.Hex(), Vendor: d.Vendor, Source: src, At: d.At.UTC().Format(time.RFC3339), Paise: d.Paise, Credit: credit})
	}
	return out, nil
}

type Position struct {
	Cash           int64        `json:"cashPaise"`
	Accounts       int          `json:"accounts"`
	NetWorth       int64        `json:"netWorthPaise"`                 // cash + investments; money owed is not subtracted
	Liabilities    int64        `json:"liabilitiesPaise"`              // money owed: outstanding EMIs and loans
	NetWorthChange *int64       `json:"netWorthChangePaise,omitempty"` // against the last recorded month-end
	ChangeSince    string       `json:"netWorthChangeSince,omitempty"`
	Invested       int64        `json:"investedPaise"`
	Current        int64        `json:"currentPaise"`
	Pnl            int64        `json:"pnlPaise"`
	Allocation     []Allocation `json:"allocation"`
	UsesFunds      bool         `json:"usesFunds"` // mutual funds come from tracked funds, not the typed bucket
}

type Allocation struct {
	Name  string `json:"name"`
	Paise int64  `json:"paise"`
}

// Mandates is what must be paid in the next 90 days (see the mandates module), soonest first.
type Mandates struct {
	Next30   int64          `json:"next30Paise"`
	Next90   int64          `json:"next90Paise"`
	SetAside int64          `json:"setAsidePaise"` // per month, across all mandates
	Due      []mandates.Occ `json:"due"`
}

type Response struct {
	Period       Period    `json:"period"`
	Position     Position  `json:"position"`
	Cashflow     Cashflow  `json:"cashflow"`
	Upcoming     Upcoming  `json:"upcoming"`
	OwedToYou    int64     `json:"owedToYouPaise"` // still to come back from people the user paid for
	Mandates     Mandates  `json:"mandates"`
	Recent       []TxnView `json:"recent"`
	NeedsProfile bool      `json:"needsProfile"`
}

// owedToYou is what is still outstanding on payments made for others.
func (s *Service) owedToYou(ctx context.Context) (paise int64, err error) {
	err = s.db.QueryRow(ctx, `SELECT coalesce(sum(owed_paise - repaid_paise), 0)::bigint FROM ledger.transactions WHERE user_id = $1 AND owed_paise > 0`,
		s.db.UserID).Scan(&paise)
	return paise, err
}

// Get builds the whole dashboard for a period. It also nudges a background NAV refresh so fund values are fresh next time.
// Every read below depends only on the request, so they run concurrently: the page costs the slowest query, not the sum of them.
func (s *Service) Get(ctx context.Context, r Range, key string, now time.Time) (*Response, error) {
	s.funds.RefreshIfStale()
	// Spend rate inputs: a window long enough for both "last 30 days" and "since the 1st".
	today := ist.Midnight(now)
	monthStart := time.Date(today.Year(), today.Month(), 1, 0, 0, 0, 0, ist.Loc)
	since := today.AddDate(0, 0, -29)
	if monthStart.Before(since) {
		since = monthStart
	}

	// Each goroutine writes only its own variables; g.Wait is the barrier that makes them safe to read.
	var (
		n          names
		accs       []accounts.View
		cardPay    *Flow
		recent     []TxnView
		prof       *profile.Profile
		emiSum     *emis.Summary
		fundSum    *funds.Summary
		port       *stocks.Portfolio
		flowDocs   []flowDoc
		periodDays []dayDoc
		recentDays []dayDoc
		owed       int64
		plan       mandates.Plan
		g, gctx    = errgroup.WithContext(ctx)
	)
	g.Go(func() (err error) {
		if n, accs, err = s.names(gctx); err != nil {
			return err
		}
		// Both only need the account and card names, so they start together once those are in.
		g2, c2 := errgroup.WithContext(gctx)
		g2.Go(func() (err error) { cardPay, err = s.cardPayments(c2, r.From, r.To, n); return })
		g2.Go(func() (err error) {
			recent, err = s.recent(c2, Range{From: today, To: today.AddDate(0, 0, 1)}, n, 50)
			return
		})
		return g2.Wait()
	})
	g.Go(func() (err error) { prof, err = s.profile.Get(gctx); return })
	g.Go(func() (err error) { emiSum, err = s.emis.Summary(gctx, now); return })
	g.Go(func() (err error) { fundSum, err = s.funds.Summary(gctx, now); return })
	g.Go(func() (err error) { port, err = s.stocks.Portfolio(gctx, now); return })
	g.Go(func() (err error) { flowDocs, periodDays, err = s.aggregate(gctx, r.From, r.To); return })
	g.Go(func() (err error) { _, recentDays, err = s.aggregate(gctx, since, today.AddDate(0, 0, 1)); return })
	g.Go(func() (err error) { owed, err = s.owedToYou(gctx); return })
	g.Go(func() (err error) { plan, err = s.mandates.Plan(gctx, now); return })
	if err := g.Wait(); err != nil {
		return nil, err
	}

	// Wedding payments linked to expenses are one-offs, not the usual rate of spending.
	wedding := s.weddingByDay(ctx, since, today.AddDate(0, 0, 1))
	for i := range recentDays {
		recentDays[i].Sum = max(recentDays[i].Sum-wedding[recentDays[i].ID], 0)
	}
	var last30, monthSpent, todaySpent int64
	todayKey, monthKey, from30 := today.Format("2006-01-02"), monthStart.Format("2006-01-02"), today.AddDate(0, 0, -29).Format("2006-01-02")
	for _, d := range recentDays {
		if d.ID >= from30 {
			last30 += d.Sum
		}
		if d.ID >= monthKey {
			monthSpent += d.Sum
		}
		if d.ID == todayKey {
			todaySpent = d.Sum
		}
	}

	var earlierIncome, earlierSpent int64
	if prof.Prior.YM == now.In(ist.Loc).Format("2006-01") && !now.Before(r.From) && now.Before(r.To) {
		earlierIncome, earlierSpent = paise(prof.Prior.Income), paise(prof.Prior.Spent)
	}
	cf := buildCashflow(n.flows(flowDocs, "in"), n.flows(flowDocs, "out"), n.charged(flowDocs), cardPay, earlierIncome, earlierSpent)
	cf.Vendors = topFlows(n.flows(flowDocs, "vendor"), 7, "Other", "spend")
	cf.Daily = fillDays(periodDays, r, now)
	for _, paise := range s.weddingByDay(ctx, r.From, r.To) {
		cf.Wedding += paise
	}

	var cash int64
	for _, a := range accs {
		cash += a.BalancePaise
	}
	pos := Position{Cash: cash, Accounts: len(accs), UsesFunds: fundSum.Count > 0}
	mfInvested, mfCurrent := paise(prof.MF.Invested), paise(prof.MF.Current)
	if pos.UsesFunds {
		mfInvested, mfCurrent = paise(fundSum.Invested), paise(fundSum.Value)
	}
	stInvested, stCurrent := paise(port.Summary.Invested), paise(port.Summary.Value)
	pos.Invested = mfInvested + stInvested + paise(prof.Other.Invested)
	pos.Current = mfCurrent + stCurrent + paise(prof.Other.Current)
	pos.Liabilities = paise(emiSum.Outstanding)
	pos.Pnl, pos.NetWorth = pos.Current-pos.Invested, cash+pos.Current

	// Writing this month's row and reading last month's touch different documents, so they overlap. record gets its own copy of pos
	// because the change fields below are set on the original while it may still be running.
	var wg sync.WaitGroup
	snap := pos
	wg.Go(func() {
		if err := s.record(ctx, now, snap); err != nil {
			log.Printf("dashboard: net-worth record: %v", err)
		}
	})
	if ch, since, ok, err := s.lastMonthChange(ctx, now, pos.NetWorth); err != nil {
		log.Printf("dashboard: net-worth change: %v", err)
	} else if ok {
		pos.NetWorthChange, pos.ChangeSince = &ch, since
	}
	wg.Wait()
	pos.Allocation = []Allocation{{"Cash", cash}, {"Mutual Funds", mfCurrent}, {"Stocks", stCurrent}, {"Other", paise(prof.Other.Current)}}

	m := Mandates{Next30: plan.Next30, Next90: plan.Next90, SetAside: plan.SetAside, Due: []mandates.Occ{}}
	for _, o := range plan.Calendar {
		if o.Days < 90 {
			m.Due = append(m.Due, o)
		}
	}
	return &Response{
		Period:   Period{Key: key, From: r.From.Format(time.RFC3339), To: r.To.Format(time.RFC3339)},
		Position: pos, Cashflow: cf, Recent: recent, Mandates: m, OwedToYou: owed,
		Upcoming:     upcoming(upcomingIn{Cash: cash, NetWorth: pos.NetWorth, Profile: prof, Emis: emiSum, Funds: fundSum, Last30: last30, MonthSpent: monthSpent, Today: todaySpent, Now: now}),
		NeedsProfile: prof.Salary == 0 && pos.Invested == 0,
	}, nil
}

// fillDays lists every IST day of the range up to today, zero where nothing was spent.
func fillDays(docs []dayDoc, r Range, now time.Time) []Day {
	by := map[string]dayDoc{}
	for _, d := range docs {
		by[d.ID] = d
	}
	var out []Day
	end := ist.Midnight(now).AddDate(0, 0, 1)
	if r.To.Before(end) {
		end = r.To
	}
	for d := r.From; d.Before(end); d = d.AddDate(0, 0, 1) {
		k := d.Format("2006-01-02")
		day := Day{Date: k}
		if doc, ok := by[k]; ok {
			day.Paise = doc.Sum
			day.Top = &struct {
				Vendor   string `json:"vendor"`
				Category string `json:"category"`
				Paise    int64  `json:"paise"`
			}{doc.Top.Vendor, doc.Top.Cat, doc.Top.Paise}
		}
		out = append(out, day)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Date < out[j].Date })
	return out
}
