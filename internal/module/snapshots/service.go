package snapshots

import (
	appuse "ledger-backend/internal/activity"
	"context"
	"github.com/jackc/pgx/v5"
	"ledger-backend/internal/db"
	"log"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"ledger-backend/internal/cwlog"
	"ledger-backend/internal/ist"
	"ledger-backend/internal/module/accounts"
	"ledger-backend/internal/module/cards"
	"ledger-backend/internal/module/emis"
	"ledger-backend/internal/module/funds"
	"ledger-backend/internal/module/profile"
	"ledger-backend/internal/module/stocks"
)

type Service struct {
	db       *db.DB
	accounts *accounts.Service
	cards    *cards.Service
	emis     *emis.Service
	funds    *funds.Service
	stocks   *stocks.Service
	profile  *profile.Service

	changed chan struct{} // a write is waiting to reach the rows
	// OnRefresh runs after the rows were brought up to date with a change; may be nil.
	OnRefresh func()
}

func NewService(d *db.DB, a *accounts.Service, c *cards.Service, e *emis.Service, f *funds.Service, st *stocks.Service, p *profile.Service) *Service {
	return &Service{db: d, accounts: a, cards: c, emis: e, funds: f, stocks: st, profile: p, changed: make(chan struct{}, 1)}
}

type total struct {
	paise int64
	n     int
}

type activity struct{ spent, income, card map[string]total }

// activity totals spending, income and card-bill payments per IST day over [from, to), in one query however many days.
func (s *Service) activity(ctx context.Context, from, to time.Time) (*activity, error) {
	a := activity{map[string]total{}, map[string]total{}, map[string]total{}}
	rows, err := s.db.Query(ctx, `SELECT kind, to_char(occurred_at AT TIME ZONE 'Asia/Kolkata', 'YYYY-MM-DD'), sum(paise)::bigint, count(*)
		FROM (
			SELECT 'spent' AS kind, occurred_at, paise FROM ledger.spend WHERE user_id = $1 AND occurred_at >= $2 AND occurred_at < $3
			UNION ALL
			SELECT 'income', occurred_at, amount_paise FROM ledger.transactions
			WHERE user_id = $1 AND occurred_at >= $2 AND occurred_at < $3 AND type = 'income' AND direction <> 'debit'
			UNION ALL
			SELECT 'card', occurred_at, amount_paise FROM ledger.transactions
			WHERE user_id = $1 AND occurred_at >= $2 AND occurred_at < $3 AND type = 'card_bill_payment' AND direction <> 'credit'
		) x GROUP BY 1, 2`, s.db.UserID, from.UTC(), to.UTC())
	if err != nil {
		return nil, err
	}
	var kind, day string
	var t total
	into := map[string]map[string]total{"spent": a.spent, "income": a.income, "card": a.card}
	_, err = pgx.ForEachRow(rows, []any{&kind, &day, &t.paise, &t.n}, func() error { into[kind][day] = t; return nil })
	return &a, err
}

// deltas is each account's net movement per IST day (by arrival time) before `to`. after counts only transactions on or after the account's
// opening, the same rule as the live balance; before is the rest, which the opening balance already includes.
func (s *Service) deltas(ctx context.Context, to time.Time) (after, before map[bson.ObjectID]map[string]int64, err error) {
	rows, err := s.db.Query(ctx, `SELECT t.account_id, to_char(t.received_at AT TIME ZONE 'Asia/Kolkata', 'YYYY-MM-DD'), t.received_at >= a.opening_at, sum(t.signed_paise)::bigint
		FROM ledger.accounts a
		JOIN ledger.transactions t ON t.user_id = a.user_id AND t.account_id = a.id AND t.received_at < $2
		WHERE a.user_id = $1 GROUP BY 1, 2, 3`, s.db.UserID, to.UTC())
	if err != nil {
		return nil, nil, err
	}
	after, before = map[bson.ObjectID]map[string]int64{}, map[bson.ObjectID]map[string]int64{}
	var acc bson.ObjectID
	var day string
	var post bool
	var net int64
	_, err = pgx.ForEachRow(rows, []any{&acc, &day, &post, &net}, func() error {
		m := before
		if post {
			m = after
		}
		if m[acc] == nil {
			m[acc] = map[string]int64{}
		}
		m[acc][day] = net
		return nil
	})
	return after, before, err
}

func midnight(day string) time.Time {
	t, _ := time.ParseInLocation("2006-01-02", day, ist.Loc)
	return t
}

// history rebuilds the given consecutive days from the transactions. Exact for balances and spending; holdings are valued at cost.
func (s *Service) history(ctx context.Context, days []string) ([]Snapshot, error) {
	if len(days) == 0 {
		return nil, nil
	}
	accs, err := s.accounts.Raw(ctx)
	if err != nil {
		return nil, err
	}
	lots, err := s.stocks.Lots(ctx)
	if err != nil {
		return nil, err
	}
	fs, err := s.funds.All(ctx)
	if err != nil {
		return nil, err
	}
	prof, err := s.profile.Get(ctx)
	if err != nil {
		return nil, err
	}
	end := midnight(days[len(days)-1]).AddDate(0, 0, 1)
	first := midnight(days[0])
	monthStart := time.Date(first.Year(), first.Month(), 1, 0, 0, 0, 0, ist.Loc) // so "spent this month" is right from the first day
	act, err := s.activity(ctx, monthStart, end)
	if err != nil {
		return nil, err
	}
	dl, pre, err := s.deltas(ctx, end)
	if err != nil {
		return nil, err
	}
	bal := BalancesWithPre(days, accs, dl, pre)
	closes, err := s.stocks.Closes(ctx, stocks.Symbols(lots))
	if err != nil {
		log.Printf("snapshots: stock closes: %v (valuing stocks at cost)", err)
	}

	other := Holding{Invested: toPaise(prof.Other.Invested), Value: toPaise(prof.Other.Current)}
	mfProfile := Holding{Invested: toPaise(prof.MF.Invested), Value: toPaise(prof.MF.Current)}
	var month int64 // spending since the 1st, walked day by day
	out := make([]Snapshot, 0, len(days))
	for _, d := range monthStartTo(monthStart, days) {
		if d[len(d)-2:] == "01" {
			month = 0
		}
		month += act.spent[d].paise
		if d < days[0] {
			continue
		}
		sn := Snapshot{
			Date: d, Accounts: bal[d], MF: FundsAt(fs, d), Other: other,
			Spent: act.spent[d].paise, SpentMonth: month, SpendTxns: act.spent[d].n, Income: act.income[d].paise, CardPayments: act.card[d].paise,
			Valuation: ValuedCost, Source: SourceBackfill, UpdatedAt: time.Now().UTC(),
		}
		var priced bool
		if sn.Stocks, priced = StocksValuedAt(lots, d, closes); priced {
			sn.Valuation = ValuedStocks
		}
		if sn.Accounts == nil {
			sn.Accounts = []AccountBal{}
		}
		if len(fs) == 0 {
			sn.MF = mfProfile
		}
		if owed, ok, err := s.emis.OwedOn(ctx, d); err != nil {
			return nil, err
		} else if ok {
			p := toPaise(owed)
			sn.Owed = &p
		}
		sn.Seal()
		out = append(out, sn)
	}
	return out, nil
}

// monthStartTo lists every day from the month start through the last of days.
func monthStartTo(monthStart time.Time, days []string) []string {
	return DaysBetween(monthStart.Format("2006-01-02"), days[len(days)-1])
}

// live is today's snapshot from the current figures: real balances and market prices.
func (s *Service) live(ctx context.Context, now time.Time) (*Snapshot, error) {
	today := ist.Midnight(now)
	day := today.Format("2006-01-02")
	monthStart := time.Date(today.Year(), today.Month(), 1, 0, 0, 0, 0, ist.Loc)
	accs, err := s.accounts.List(ctx)
	if err != nil {
		return nil, err
	}
	port, err := s.stocks.LivePortfolio(ctx, now)
	if err != nil {
		return nil, err
	}
	fsum, err := s.funds.Summary(ctx, now)
	if err != nil {
		return nil, err
	}
	prof, err := s.profile.Get(ctx)
	if err != nil {
		return nil, err
	}
	esum, err := s.emis.Summary(ctx, now)
	if err != nil {
		return nil, err
	}
	cs, err := s.cards.Views(ctx, now)
	if err != nil {
		return nil, err
	}
	act, err := s.activity(ctx, monthStart, today.AddDate(0, 0, 1))
	if err != nil {
		return nil, err
	}

	sn := &Snapshot{
		Date: day, Accounts: make([]AccountBal, 0, len(accs)),
		Stocks: Holding{Invested: toPaise(port.Summary.Invested), Value: toPaise(port.Summary.Value)},
		Other:  Holding{Invested: toPaise(prof.Other.Invested), Value: toPaise(prof.Other.Current)},
		Spent:  act.spent[day].paise, SpendTxns: act.spent[day].n, Income: act.income[day].paise, CardPayments: act.card[day].paise,
		Valuation: ValuedMarket, Source: SourceLive, UpdatedAt: time.Now().UTC(),
	}
	if fsum.Count > 0 {
		sn.MF = Holding{Invested: toPaise(fsum.Invested), Value: toPaise(fsum.Value)}
	} else {
		sn.MF = Holding{Invested: toPaise(prof.MF.Invested), Value: toPaise(prof.MF.Current)}
	}
	for _, a := range accs {
		sn.Accounts = append(sn.Accounts, AccountBal{ID: a.ID, Name: a.Name, Bank: a.Bank, Last4: a.Last4, Paise: a.BalancePaise})
	}
	for d, t := range act.spent { // everything from the 1st to today
		if d <= day {
			sn.SpentMonth += t.paise
		}
	}
	owed := toPaise(esum.Outstanding)
	sn.Owed = &owed
	var used int64
	for _, c := range cs {
		used += c.UsedPaise
	}
	sn.CardUsed = &used
	sn.Seal()
	return sn, nil
}

// put writes each day's row and its account balances, replacing what was there; all or nothing, in one round trip.
func (s *Service) put(ctx context.Context, snaps ...Snapshot) error {
	if len(snaps) == 0 {
		return nil
	}
	b := &pgx.Batch{}
	for _, n := range snaps {
		b.Queue(`DELETE FROM ledger.daily_snapshots WHERE user_id = $1 AND day = $2::text::date`, s.db.UserID, n.Date) // takes its accounts with it
		b.Queue(`INSERT INTO ledger.daily_snapshots (user_id, day, cash_paise, stocks_invested_paise, stocks_value_paise, mf_invested_paise, mf_value_paise,
				other_invested_paise, other_value_paise, invested_paise, investments_paise, net_worth_paise, owed_paise, card_used_paise, spent_paise,
				spent_month_paise, spend_txns, income_paise, card_payments_paise, valuation, source, updated_at)
			VALUES ($1, $2::text::date, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21, $22)`,
			s.db.UserID, n.Date, n.Cash, n.Stocks.Invested, n.Stocks.Value, n.MF.Invested, n.MF.Value, n.Other.Invested, n.Other.Value, n.Invested,
			n.Investments, n.NetWorth, n.Owed, n.CardUsed, n.Spent, n.SpentMonth, n.SpendTxns, n.Income, n.CardPayments, n.Valuation, n.Source, n.UpdatedAt)
		for i, a := range n.Accounts {
			b.Queue(`INSERT INTO ledger.snapshot_accounts (user_id, day, account_id, position, name, bank, last4, paise) VALUES ($1, $2::text::date, $3, $4, $5, $6, $7, $8)`,
				s.db.UserID, n.Date, a.ID, i, a.Name, a.Bank, a.Last4, a.Paise)
		}
	}
	return s.db.SendBatch(ctx, b).Close()
}

// FirstDay is the earliest day worth a row: the first transaction or account opening, but never before StartDay. "" when there is no data.
func (s *Service) FirstDay(ctx context.Context, now time.Time) (string, error) {
	first := ""
	accs, err := s.accounts.Raw(ctx)
	if err != nil {
		return "", err
	}
	for _, a := range accs {
		if d := Day(a.OpeningAt); first == "" || d < first {
			first = d
		}
	}
	var at *time.Time
	if err := s.db.QueryRow(ctx, `SELECT min(received_at) FROM ledger.transactions WHERE user_id = $1`, s.db.UserID).Scan(&at); err != nil {
		return "", err
	}
	if at != nil {
		if d := Day(*at); first == "" || d < first {
			first = d
		}
	}
	if first != "" && first < StartDay {
		first = StartDay
	}
	return first, nil
}

// Backfill writes the days from..to (never today or later: today is live) that have no row yet. With force it also rebuilds rows that
// came from an earlier backfill, but never a live one. Returns how many rows it wrote.
func (s *Service) Backfill(ctx context.Context, from, to string, force bool, now time.Time) (int, error) {
	if yday := Day(now.AddDate(0, 0, -1)); to == "" || to > yday {
		to = yday
	}
	from = max(from, StartDay)
	days := DaysBetween(from, to)
	if len(days) == 0 {
		return 0, nil
	}
	have, err := s.Range(ctx, days[0], days[len(days)-1])
	if err != nil {
		return 0, err
	}
	src := map[string]string{}
	for _, h := range have {
		src[h.Date] = h.Source
	}
	want := map[string]bool{}
	var first, last string
	for _, d := range days {
		if s, ok := src[d]; !ok || (force && s != SourceLive) {
			want[d] = true
			if first == "" {
				first = d
			}
			last = d
		}
	}
	if len(want) == 0 {
		return 0, nil
	}
	built, err := s.history(ctx, DaysBetween(first, last))
	if err != nil {
		return 0, err
	}
	var out []Snapshot
	for _, b := range built {
		if want[b.Date] {
			out = append(out, b)
		}
	}
	return len(out), s.put(ctx, out...)
}

// Finalize settles a finished day: balances and spending are rebuilt from the transactions (late messages and recategorising change them),
// while a live row keeps the market values it had.
func (s *Service) Finalize(ctx context.Context, day string) error {
	built, err := s.history(ctx, []string{day})
	if err != nil || len(built) == 0 {
		return err
	}
	sn := built[0]
	old, err := s.Range(ctx, day, day)
	if err != nil {
		return err
	}
	if len(old) == 1 && old[0].Source == SourceLive {
		keepMarket(&sn, old[0])
	}
	return s.put(ctx, sn)
}

// Resettle brings every past day back in line with the transactions: balances, spending and income are rebuilt, so a late,
// imported, edited or deleted transaction reaches the charts. A live row keeps the market values it had, as in Finalize.
func (s *Service) Resettle(ctx context.Context, now time.Time) error {
	first, err := s.FirstDay(ctx, now)
	if err != nil {
		return err
	}
	yday := Day(now.AddDate(0, 0, -1))
	if first == "" || first > yday {
		return nil
	}
	built, err := s.history(ctx, DaysBetween(first, yday))
	if err != nil {
		return err
	}
	old, err := s.Range(ctx, first, yday)
	if err != nil {
		return err
	}
	live := map[string]Snapshot{}
	for _, o := range old {
		if o.Source == SourceLive {
			live[o.Date] = o
		}
	}
	for i := range built {
		if o, ok := live[built[i].Date]; ok {
			keepMarket(&built[i], o)
		}
	}
	return s.put(ctx, built...)
}

// keepMarket gives a rebuilt day the figures only its live row knew.
func keepMarket(sn *Snapshot, o Snapshot) {
	sn.Stocks, sn.MF, sn.Other, sn.Owed, sn.CardUsed, sn.Valuation, sn.Source = o.Stocks, o.MF, o.Other, o.Owed, o.CardUsed, o.Valuation, o.Source
	sn.Seal()
}

// Poke says the money data changed, so Run should refresh the rows now rather than at its next turn. Non-blocking.
func (s *Service) Poke() {
	select {
	case s.changed <- struct{}{}:
	default: // a refresh is already waiting
	}
}

// Tick keeps the table current: fills any missing past days, settles yesterday once, and rewrites today from live figures.
func (s *Service) Tick(ctx context.Context, now time.Time) error {
	if _, err := s.db.Exec(ctx, `DELETE FROM ledger.daily_snapshots WHERE user_id = $1 AND day < $2::text::date`, s.db.UserID, StartDay); err != nil { // rows from before the statements began
		return err
	}
	yday := Day(now.AddDate(0, 0, -1))
	first, err := s.FirstDay(ctx, now)
	if err != nil {
		return err
	}
	if first != "" && first <= yday {
		// New closes from Yahoo: rebuild the days that were built without them. Never fatal: without prices stocks stay at cost.
		lots, err := s.stocks.Lots(ctx)
		if err != nil {
			return err
		}
		fresh, err := s.stocks.SyncPrices(ctx, lots, now)
		if err != nil {
			log.Printf("snapshots: stock prices: %v", err)
		}
		if _, err := s.Backfill(ctx, first, yday, fresh, now); err != nil {
			return err
		}
		y, err := s.Range(ctx, yday, yday)
		if err != nil {
			return err
		}
		if len(y) == 1 && y[0].UpdatedAt.Before(ist.Midnight(now)) {
			if err := s.Finalize(ctx, yday); err != nil { // yesterday's last live write was before midnight: settle it once
				return err
			}
		}
	}
	sn, err := s.live(ctx, now)
	if err != nil {
		return err
	}
	return s.put(ctx, *sn)
}

// Run ticks now, every interval and soon after a Poke, until ctx ends. At start and after a Poke it also resettles past days.
func (s *Service) Run(ctx context.Context, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	stale := true // rows written before this start may predate changes to their transactions
	for {
		if appuse.Allow(false) {
			tctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
			done := cwlog.Job(ctx, "snapshots")
			var err error
			if stale {
				if err = s.Resettle(tctx, time.Now()); err == nil {
					stale = false
				}
			}
			if err == nil {
				err = s.Tick(tctx, time.Now())
			}
			done(err)
			if err != nil {
				log.Printf("snapshots: %v", err)
			} else if s.OnRefresh != nil {
				s.OnRefresh()
			}
			cancel()
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-s.changed:
			stale = true
			select { // let a burst of writes finish, then refresh once
			case <-ctx.Done():
				return
			case <-time.After(3 * time.Second):
			}
			select {
			case <-s.changed:
			default:
			}
		}
	}
}

// Range lists the rows from..to inclusive, oldest first.
func (s *Service) Range(ctx context.Context, from, to string) ([]Snapshot, error) {
	from = max(from, StartDay)
	return db.All[Snapshot](ctx, s.db, `SELECT d.day::text AS date, d.cash_paise AS cash,
			json_build_object('investedPaise', d.stocks_invested_paise, 'valuePaise', d.stocks_value_paise) AS stocks,
			json_build_object('investedPaise', d.mf_invested_paise, 'valuePaise', d.mf_value_paise) AS mf,
			json_build_object('investedPaise', d.other_invested_paise, 'valuePaise', d.other_value_paise) AS other,
			d.invested_paise AS invested, d.investments_paise AS investments, d.net_worth_paise AS net_worth, d.owed_paise AS owed,
			d.card_used_paise AS card_used, d.spent_paise AS spent, d.spent_month_paise AS spent_month, d.spend_txns, d.income_paise AS income,
			d.card_payments_paise AS card_payments, d.valuation, d.source, d.updated_at,
			coalesce((SELECT json_agg(json_build_object('id', a.account_id, 'name', a.name, 'bank', a.bank, 'last4', a.last4, 'paise', a.paise) ORDER BY a.position)
				FROM ledger.snapshot_accounts a WHERE a.user_id = d.user_id AND a.day = d.day), '[]') AS accounts
		FROM ledger.daily_snapshots d WHERE d.user_id = $1 AND d.day BETWEEN $2::text::date AND $3::text::date ORDER BY d.day`, s.db.UserID, from, to)
}
