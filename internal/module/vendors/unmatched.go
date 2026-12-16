package vendors

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/jackc/pgx/v5"
	"go.mongodb.org/mongo-driver/v2/bson"

	"ledger-backend/internal/db"
)

// Key is a payee name with case, spaces and punctuation gone, the Go twin of ledger.vendor_key for names.
func Key(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// minPrefix is how long the shorter of two keys must be before one being the start of the other makes them the same payee. Bank
// statements cut names at 14 to 20 characters ("JANATHA RESTAU"), so a cut name still has eight or more.
const minPrefix = 8

// minAlias is the shortest key kept as an alias: a shorter one ("m") would match almost every message.
const minAlias = 4

// skipTypes have no outside payee: money between own accounts and card bills.
const skipTypes = `type NOT IN ('transfer', 'card_bill_payment')`

// Group is the unlinked payments sharing one key, as the database counts them.
type Group struct {
	Key   string    `db:"key" json:"key"`
	Names []string  `db:"names" json:"names"`
	UPIs  []string  `db:"upis" json:"upis"`
	Count int64     `db:"count" json:"count"`
	Paise int64     `db:"paise" json:"paise"`
	Last  time.Time `db:"last" json:"last"`
}

// Suggestion is the vendor a cluster most likely belongs to, and why.
type Suggestion struct {
	VendorID bson.ObjectID `json:"vendor_id"`
	Name     string        `json:"name"`
	Why      string        `json:"why"` // same | prefix | typo | upi
}

// Cluster is groups that are one payee written differently ("JANATHA RESTAU", "JANATHA RESTAURANT"). Linking it links every key.
type Cluster struct {
	Keys    []string    `json:"keys"`
	Name    string      `json:"name"`
	Names   []string    `json:"names"`
	UPIs    []string    `json:"upis"`
	Count   int64       `json:"count"`
	Paise   int64       `json:"paise"`
	Last    time.Time   `json:"last"`
	Flags   []string    `json:"flags"` // no_name | short | unreadable
	Suggest *Suggestion `json:"suggest,omitempty"`
}

// Duplicate is two vendors that look like one payee, for a merge.
type Duplicate struct {
	AID   bson.ObjectID `json:"a_id"`
	AName string        `json:"a_name"`
	BID   bson.ObjectID `json:"b_id"`
	BName string        `json:"b_name"`
	Why   string        `json:"why"`
}

type Unmatched struct {
	Clusters   []Cluster   `json:"clusters"`
	Duplicates []Duplicate `json:"duplicates"`
}

// alike says how two keys are the same payee: "same", "prefix" (one cut short) or "typo" (one letter off); "" when they are not.
func alike(a, b string) string {
	switch {
	case a == "" || b == "":
		return ""
	case a == b:
		return "same"
	case min(len(a), len(b)) >= minPrefix && (strings.HasPrefix(a, b) || strings.HasPrefix(b, a)):
		return "prefix"
	// Only longer, letters-only names: one digit off is another account or bill, and short personal names one letter apart are other people.
	case min(len(a), len(b)) >= 9 && letters(a) && letters(b) && oneEdit(a, b):
		return "typo"
	}
	return ""
}

// oneEdit says whether a and b differ by one inserted, removed or changed byte, or two neighbours swapped ("transaisa").
func oneEdit(a, b string) bool {
	if len(a) > len(b) {
		a, b = b, a
	}
	if len(b)-len(a) > 1 {
		return false
	}
	i := 0
	for i < len(a) && a[i] == b[i] {
		i++
	}
	if len(a) == len(b) {
		return a[i+1:] == b[i+1:] || i+2 <= len(a) && a[i] == b[i+1] && a[i+1] == b[i] && a[i+2:] == b[i+2:]
	}
	return a[i:] == b[i+1:]
}

func letters(s string) bool { return !strings.ContainsFunc(s, unicode.IsDigit) }

var rank = map[string]int{"upi": 0, "same": 1, "prefix": 2, "typo": 3}

func flags(key string) []string {
	digits := 0
	for _, r := range key {
		if unicode.IsDigit(r) {
			digits++
		}
	}
	switch {
	case key == "":
		return []string{"no_name"}
	case len(key) < minAlias:
		return []string{"short"}
	case strings.HasPrefix(key, "xxxx") || digits*2 >= len(key):
		return []string{"unreadable"} // a masked account number or a bare phone number
	}
	return []string{}
}

// Cluster joins groups that are one payee (one key the cut-short start of another, or a shared UPI id), flags names nobody can
// read, and suggests the vendor each most likely is. Biggest spend first. Pure.
func ClusterGroups(groups []Group, vs []Vendor) []Cluster {
	parent := make([]int, len(groups))
	for i := range parent {
		parent[i] = i
	}
	var find func(int) int
	find = func(i int) int {
		if parent[i] != i {
			parent[i] = find(parent[i])
		}
		return parent[i]
	}
	byUPI := map[string]int{}
	for i, g := range groups {
		for j := range i {
			if r := alike(g.Key, groups[j].Key); r == "same" || r == "prefix" {
				parent[find(i)] = find(j)
			}
		}
		for _, u := range g.UPIs {
			if u = strings.ToLower(u); u == "" {
				continue
			} else if j, ok := byUPI[u]; ok {
				parent[find(i)] = find(j)
			} else {
				byUPI[u] = i
			}
		}
	}
	at := map[int]int{}
	var out []Cluster
	for i, g := range groups {
		r := find(i)
		k, ok := at[r]
		if !ok {
			k, at[r] = len(out), len(out)
			out = append(out, Cluster{})
		}
		c := &out[k]
		c.Keys = append(c.Keys, g.Key)
		c.Count += g.Count
		c.Paise += g.Paise
		if g.Last.After(c.Last) {
			c.Last = g.Last
		}
		for _, n := range g.Names {
			if n != "" && !slices.Contains(c.Names, n) {
				c.Names = append(c.Names, n)
			}
		}
		for _, u := range g.UPIs {
			if u != "" && !slices.Contains(c.UPIs, u) {
				c.UPIs = append(c.UPIs, u)
			}
		}
	}
	upiOwner := map[string]*Vendor{}
	for i := range vs {
		for _, a := range vs[i].Aliases {
			if strings.Contains(a, "@") {
				upiOwner[a] = &vs[i]
			}
		}
	}
	for i := range out {
		c := &out[i]
		// The longest spelling is the least cut short; a UPI id names it only when no payee name was printed.
		for _, n := range c.Names {
			if len(n) > len(c.Name) {
				c.Name = n
			}
		}
		if c.Name == "" && len(c.UPIs) > 0 {
			c.Name = c.UPIs[0]
		}
		longest := ""
		for _, k := range c.Keys {
			if len(k) > len(longest) {
				longest = k
			}
		}
		c.Flags = flags(longest)
		if len(c.Flags) > 0 && c.Flags[0] != "unreadable" {
			continue // nothing to compare a blank or one-letter name with
		}
		for _, u := range c.UPIs {
			if v := upiOwner[strings.ToLower(u)]; v != nil {
				c.Suggest = &Suggestion{v.ID, v.Name, "upi"}
			}
		}
		for _, k := range c.Keys {
			for j := range vs {
				v := &vs[j]
				for _, vk := range append([]string{Key(v.Name)}, mapKeys(v.Aliases)...) {
					if why := alike(k, vk); why != "" && (c.Suggest == nil || rank[why] < rank[c.Suggest.Why]) {
						c.Suggest = &Suggestion{v.ID, v.Name, why}
					}
				}
			}
		}
	}
	slices.SortStableFunc(out, func(a, b Cluster) int { return cmp.Or(cmp.Compare(b.Paise, a.Paise), cmp.Compare(b.Count, a.Count)) })
	return out
}

func mapKeys(aliases []string) []string {
	out := make([]string, len(aliases))
	for i, a := range aliases {
		out[i] = Key(a)
	}
	return out
}

// Duplicates lists vendor pairs whose names look like one payee. Pure.
func Duplicates(vs []Vendor) []Duplicate {
	out := []Duplicate{}
	keys := make([]string, len(vs))
	for i, v := range vs {
		keys[i] = Key(v.Name)
	}
	for i := range vs {
		for j := range i {
			if len(keys[i]) < minAlias || len(keys[j]) < minAlias {
				continue
			}
			if why := alike(keys[i], keys[j]); why != "" {
				out = append(out, Duplicate{AID: vs[j].ID, AName: vs[j].Name, BID: vs[i].ID, BName: vs[i].Name, Why: why})
			}
		}
	}
	return out
}

// Unmatched is every payment without a vendor, grouped by payee, plus vendors that look like duplicates.
func (s *Service) Unmatched(ctx context.Context) (*Unmatched, error) {
	groups, err := db.All[Group](ctx, s.db, `SELECT ledger.vendor_key(raw_vendor, upi_id) AS key,
			array_agg(DISTINCT raw_vendor) AS names, array_agg(DISTINCT upi_id) AS upis, count(*) AS count,
			sum(amount_paise)::bigint AS paise, max(occurred_at) AS last
		FROM ledger.transactions WHERE user_id = $1 AND vendor_id IS NULL AND `+skipTypes+`
		GROUP BY 1 ORDER BY 1`, s.db.UserID)
	if err != nil {
		return nil, err
	}
	vs, err := s.List(ctx)
	if err != nil {
		return nil, err
	}
	clusters := ClusterGroups(groups, vs)
	if clusters == nil {
		clusters = []Cluster{} // JSON [] not null: the page reduces over it
	}
	return &Unmatched{Clusters: clusters, Duplicates: Duplicates(vs)}, nil
}

// LinkResult says what a link did.
type LinkResult struct {
	VendorID bson.ObjectID `json:"vendor_id"`
	Linked   int64         `json:"linked"`
	Aliases  []string      `json:"aliases"` // added, so later messages from this payee land on the vendor by themselves
	Taken    []string      `json:"taken"`   // left out because another vendor holds them
}

// Link gives every unlinked payment under keys the vendor (made from name when id is nil, or the one already called that), and
// keeps their spellings and UPI ids as aliases. One transaction: it all happens or none of it. Payments linked meanwhile are left alone.
func (s *Service) Link(ctx context.Context, keys []string, id *bson.ObjectID, name string, cat *bson.ObjectID) (*LinkResult, error) {
	// A blank key is every payment with no name at all: those are different payees, so they are linked one by one instead.
	keys = slices.DeleteFunc(slices.Compact(slices.Sorted(slices.Values(keys))), func(k string) bool { return k == "" || len(k) > 200 })
	if len(keys) == 0 || len(keys) > 50 || (id == nil) == (strings.TrimSpace(name) == "") {
		return nil, ErrInvalid
	}
	res := &LinkResult{Aliases: []string{}, Taken: []string{}}
	err := s.db.Tx(ctx, func(tx pgx.Tx) error {
		if id != nil {
			if err := tx.QueryRow(ctx, `SELECT id FROM ledger.vendors WHERE user_id = $1 AND id = $2`, s.db.UserID, *id).Scan(&res.VendorID); err != nil {
				if err == pgx.ErrNoRows {
					return db.ErrNotFound
				}
				return err
			}
		} else if err := tx.QueryRow(ctx, `INSERT INTO ledger.vendors (user_id, id, name, category_id) VALUES ($1, $2, $3, $4)
			ON CONFLICT (user_id, name) DO UPDATE SET name = EXCLUDED.name RETURNING id`, s.db.UserID, bson.NewObjectID(), strings.TrimSpace(name), cat).Scan(&res.VendorID); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `UPDATE ledger.transactions SET vendor_id = $3,
				needs_review = needs_review AND review_reason NOT IN ('', 'unknown_vendor'),
				review_reason = CASE WHEN review_reason = 'unknown_vendor' THEN '' ELSE review_reason END
			WHERE user_id = $1 AND vendor_id IS NULL AND `+skipTypes+` AND ledger.vendor_key(raw_vendor, upi_id) = ANY($2)
			RETURNING raw_vendor, upi_id`, s.db.UserID, keys, res.VendorID)
		if err != nil {
			return err
		}
		var aliases []string
		for rows.Next() {
			var raw, upi string
			if err := rows.Scan(&raw, &upi); err != nil {
				return err
			}
			res.Linked++
			for _, a := range []string{Normalize(raw), Normalize(upi)} {
				if len(Key(a)) >= minAlias && !slices.Contains(aliases, a) {
					aliases = append(aliases, a)
				}
			}
		}
		if err := rows.Err(); err != nil {
			return err
		}
		if res.Linked == 0 {
			return db.ErrNotFound // already linked by someone else, or no such payee
		}
		slices.Sort(aliases)
		for _, a := range aliases {
			var owner bson.ObjectID
			err := tx.QueryRow(ctx, `SELECT vendor_id FROM ledger.vendor_aliases WHERE user_id = $1 AND alias = $2`, s.db.UserID, a).Scan(&owner)
			switch {
			case err == pgx.ErrNoRows:
				res.Aliases = append(res.Aliases, a)
			case err != nil:
				return err
			case owner != res.VendorID:
				res.Taken = append(res.Taken, a)
			}
		}
		return addAliases(ctx, tx, s.db.UserID, res.VendorID, res.Aliases)
	})
	if db.IsMissingRef(err) {
		return nil, ErrInvalid // no such category
	}
	if err != nil {
		return nil, err
	}
	s.changed(ctx)
	return res, nil
}
