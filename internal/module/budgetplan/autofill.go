// Auto-fill: a month's lines worked out from what the app already records. No model is involved, so the same data gives the same lines.
package budgetplan

import (
	"context"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"go.mongodb.org/mongo-driver/v2/bson"

	"ledger-backend/internal/db"
	"ledger-backend/internal/ist"
	"ledger-backend/internal/module/cards"
	"ledger-backend/internal/module/categories"
	"ledger-backend/internal/module/emis"
	"ledger-backend/internal/module/funds"
	"ledger-backend/internal/module/mandates"
	"ledger-backend/internal/module/profile"
)

// Sources are the modules auto-fill reads. All of them hold the signed-in user's rows only.
type Sources struct {
	Emis     *emis.Service
	Mandates *mandates.Service
	Cards    *cards.Service
	Funds    *funds.Service
	Profile  *profile.Service
	Cats     *categories.Service // the owner's category names, for a partner who has their own
}

const historyMonths = 3 // complete months the spending estimates are worked out from

// records is what auto-fill works from. Money is paise.
type records struct {
	emis     []emis.View
	mandates []mandates.Mandate
	cards    []cards.View
	sips     []funds.SipBrief
	sip      float64 // the profile's monthly SIP in rupees, used when no fund carries one
	fixed    float64 // the profile's fixed commitments in rupees (rent, bills)
	spend    []spendRow
}

// spendRow is one category's spending with one payee in one past month.
type spendRow struct {
	CategoryID *bson.ObjectID `db:"category_id"`
	Category   string         `db:"category"`
	Payee      string         `db:"payee"`
	Month      string         `db:"month"`
	OnCard     bool           `db:"on_card"`
	Paise      int64          `db:"paise"`
}

var (
	// investNames matches what the dashboard treats as investing, not spending.
	investNames    = regexp.MustCompile(`(?i)invest|sip|mutual|stock|saving|\bfd\b|deposit|nps|ppf`)
	fixedNames     = regexp.MustCompile(`(?i)rent|bill`)
	essentialNames = regexp.MustCompile(`(?i)grocer|fuel|utilit|health|medic|bill|rent|educat|transport|insur`)
)

// suggest turns the records into the lines of month's plan. current is this month; me is the partner slot the records belong to.
// Loans, cards and SIPs are one person's, so they are me's; rent, mandates and everyday spending are shared equally. Pure.
func suggest(month, current, me string, r records) []LineInput {
	var out []LineInput
	add := func(in LineInput) {
		if in.AmountPaise <= 0 || in.AmountPaise > maxPaise {
			return
		}
		if name := []rune(in.Name); len(name) > 0 {
			for len(string(name)) > maxNameLen {
				name = name[:len(name)-1]
			}
			in.Name = string(name)
		}
		if in.Clean() == "" {
			out = append(out, in)
		}
	}
	start, err := time.ParseInLocation("2006-01", month, ist.Loc)
	if err != nil {
		return nil
	}
	end := start.AddDate(0, 1, 0)

	// Card statements falling due this month. Their totals already hold the instalments charged to those cards.
	billed := map[bson.ObjectID]bool{}
	for _, c := range r.cards {
		if s := c.Statement; s != nil && s.UnpaidPaise > 0 && strings.HasPrefix(s.DueDate, month) {
			billed[c.ID] = true
			add(LineInput{Name: c.Name + " statement", Bucket: BucketCardDues, Owner: me, AmountType: Fixed, AmountPaise: s.UnpaidPaise, Note: "Due " + s.DueDate})
		}
	}

	for _, e := range r.emis {
		if !e.Active || (e.CardID != nil && billed[*e.CardID]) {
			continue
		}
		in := LineInput{Name: e.Name, Bucket: BucketCommitment, Owner: me, AmountType: Fixed, AmountPaise: toPaise(e.Amount), OnCard: e.CardID != nil}
		if e.Total > 0 && e.InstalmentsLeft > 0 {
			now, _ := time.Parse("2006-01", current)
			last := now.AddDate(0, e.InstalmentsLeft-1, 0).Format("2006-01")
			if month > last {
				continue
			}
			in.AmountType, in.EndsMonth = Ends, &last
		}
		add(in)
	}

	if r.fixed > 0 {
		add(LineInput{Name: "Rent and bills", Bucket: BucketCommitment, AmountType: Fixed, AmountPaise: toPaise(r.fixed), Note: "Fixed commitments from your profile"})
	}
	for _, m := range r.mandates {
		if n := int64(len(m.Occurrences(start, end))); n > 0 {
			add(LineInput{Name: m.Name, Bucket: BucketCommitment, CategoryID: m.CategoryID, AmountType: Fixed, AmountPaise: n * m.AmountPaise})
		}
	}

	for _, s := range r.sips {
		add(LineInput{Name: s.Name + " SIP", Bucket: BucketInvestment, Owner: me, AmountType: Fixed, AmountPaise: toPaise(s.Amount)})
	}
	if len(r.sips) == 0 && r.sip > 0 {
		add(LineInput{Name: "SIP", Bucket: BucketInvestment, Owner: me, AmountType: Fixed, AmountPaise: toPaise(r.sip)})
	}

	for _, in := range estimates(r, len(billed) > 0) {
		add(in)
	}
	return out
}

// estimates is one line per spending category: the middle month of the history as the expected figure, the smallest and biggest as the range.
// With card statements already in the plan, card purchases are left out so they are not counted twice.
func estimates(r records, skipCard bool) []LineInput {
	months := map[string]bool{}
	byCat := map[bson.ObjectID]map[string]int64{}
	names := map[bson.ObjectID]string{}
	for _, row := range r.spend {
		months[row.Month] = true // a month with any spending counts, so a category missing from it counts as zero
		if row.CategoryID == nil || (skipCard && row.OnCard) || investNames.MatchString(row.Category) || (r.fixed > 0 && fixedNames.MatchString(row.Category)) {
			continue
		}
		if slices.ContainsFunc(r.mandates, func(m mandates.Mandate) bool {
			return strings.Contains(strings.ToLower(row.Payee), strings.ToLower(strings.TrimSpace(m.Name)))
		}) {
			continue
		}
		id := *row.CategoryID
		if byCat[id] == nil {
			byCat[id] = map[string]int64{}
		}
		byCat[id][row.Month] += row.Paise
		names[id] = row.Category
	}
	var out []LineInput
	for id, sums := range byCat {
		var v []int64
		for m := range months {
			v = append(v, sums[m]/100*100) // whole rupees
		}
		slices.Sort(v)
		n := len(v)
		mid := (v[(n-1)/2] + v[n/2]) / 2 / 100 * 100
		low, high := v[0], v[n-1]
		if mid <= 0 { // bought in under half the months: not a monthly expense
			continue
		}
		bucket := BucketFlexible
		if essentialNames.MatchString(names[id]) {
			bucket = BucketEssential
		}
		cat := id
		in := LineInput{Name: names[id], Bucket: bucket, CategoryID: &cat, AmountType: Fixed, AmountPaise: mid}
		if low != high {
			in.AmountType, in.LowPaise, in.HighPaise = Estimated, &low, &high
		}
		out = append(out, in)
	}
	slices.SortFunc(out, func(a, b LineInput) int {
		if a.AmountPaise != b.AmountPaise {
			return int(b.AmountPaise - a.AmountPaise)
		}
		return strings.Compare(a.Name, b.Name)
	})
	return out
}

func toPaise(rupees float64) int64 { return int64(rupees*100 + 0.5) }

// missing drops the suggestions the plan already has: the same name, or for a spending line the same category. Pure.
func missing(have []Line, want []LineInput) []LineInput {
	names, cats := map[string]bool{}, map[bson.ObjectID]bool{}
	for _, l := range have {
		names[strings.ToLower(l.Name)] = true
		if l.CategoryID != nil {
			cats[*l.CategoryID] = true
		}
	}
	var out []LineInput
	for _, in := range want {
		spending := in.Bucket == BucketEssential || in.Bucket == BucketFlexible
		if names[strings.ToLower(in.Name)] || (spending && in.CategoryID != nil && cats[*in.CategoryID]) {
			continue
		}
		names[strings.ToLower(in.Name)] = true
		out = append(out, in)
	}
	return out
}

func (s *Service) gather(ctx context.Context, month, current string, now time.Time) (r records, err error) {
	if r.emis, err = s.src.Emis.List(ctx, now); err != nil {
		return r, err
	}
	plan, err := s.src.Mandates.Plan(ctx, now)
	if err != nil {
		return r, err
	}
	for _, v := range plan.Items {
		r.mandates = append(r.mandates, v.Mandate)
	}
	if r.cards, err = s.src.Cards.Views(ctx, now); err != nil {
		return r, err
	}
	fund, err := s.src.Funds.Summary(ctx, now)
	if err != nil {
		return r, err
	}
	prof, err := s.src.Profile.Get(ctx)
	if err != nil {
		return r, err
	}
	r.sips, r.sip, r.fixed = fund.Sips, prof.SIP, prof.FixedMonthly

	// The complete months before the plan's month, or before this one when planning ahead. EMI payments, wedding spending and
	// payments linked to a mandate have their own lines (or do not belong in an ordinary month), so they are left out.
	to, err := time.ParseInLocation("2006-01", min(month, current), ist.Loc)
	if err != nil {
		return r, err
	}
	r.spend, err = db.All[spendRow](ctx, s.db, `SELECT p.category_id, coalesce(c.name, '') AS category, coalesce(v.name, p.raw_vendor, '') AS payee,
			to_char(p.occurred_at AT TIME ZONE 'Asia/Kolkata', 'YYYY-MM') AS month, p.card_id IS NOT NULL AS on_card, sum(p.paise)::bigint AS paise
		FROM ledger.spend_parts p
		LEFT JOIN ledger.categories c ON c.user_id = p.user_id AND c.id = p.category_id
		LEFT JOIN ledger.vendors v ON v.user_id = p.user_id AND v.id = p.vendor_id
		WHERE p.user_id = $1 AND p.occurred_at >= $2 AND p.occurred_at < $3 AND p.type <> 'emi'
			AND NOT EXISTS (SELECT 1 FROM ledger.wedding_links w WHERE w.user_id = p.user_id AND w.transaction_id = p.id)
			AND NOT EXISTS (SELECT 1 FROM ledger.mandate_payments m WHERE m.user_id = p.user_id AND m.transaction_id = p.id)
		GROUP BY 1, 2, 3, 4, 5`, s.db.UserID, to.AddDate(0, -historyMonths, 0).UTC(), to.UTC())
	return r, err
}

// Filled is the plan after auto-fill, and how many lines it added.
type Filled struct {
	Added int `json:"added"`
	PlanDetail
}

// Autofill adds the lines the records suggest and the plan does not have yet, so running it again adds only what is new and
// never changes a line. ErrNotFound when the month has no plan.
func (s *Service) Autofill(ctx context.Context, month string, now time.Time) (Filled, error) {
	d, err := s.Plan(ctx, month)
	if err != nil {
		return Filled{}, err
	}
	current := now.In(ist.Loc).Format("2006-01")
	r, err := s.gather(ctx, month, current, now)
	if err != nil {
		return Filled{}, err
	}
	me := OwnerA
	for _, m := range d.Household.Members {
		if m.LinkedUserID != nil && *m.LinkedUserID == s.db.UserID {
			me = m.Slot
		}
	}
	want := suggest(month, current, me, r)

	added := 0
	err = s.db.Tx(ctx, func(tx pgx.Tx) error {
		added = 0
		// Lock the plan and read its lines again, so two clicks at once cannot add everything twice.
		if _, err := tx.Exec(ctx, `SELECT 1 FROM ledger.budget_plans WHERE user_id = $1 AND id = $2 FOR UPDATE`, s.db.UserID, d.Plan.ID); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT `+lineCols+` FROM ledger.budget_lines WHERE user_id = $1 AND plan_id = $2`, s.db.UserID, d.Plan.ID)
		if err != nil {
			return err
		}
		have, err := pgx.CollectRows(rows, pgx.RowToStructByNameLax[Line])
		if err != nil {
			return err
		}
		for _, in := range missing(have, want) {
			if len(have)+added >= maxLines {
				break
			}
			if err := s.insertLine(ctx, tx, bson.NewObjectID(), d.Plan.ID, len(have)+added, in); err != nil {
				return err
			}
			added++
		}
		return nil
	})
	if err != nil {
		return Filled{}, err
	}
	d, err = s.Plan(ctx, month)
	return Filled{added, d}, err
}
