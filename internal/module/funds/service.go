package funds

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/jackc/pgx/v5"
	"ledger-backend/internal/db"
	"log"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"ledger-backend/internal/ist"
)

var codeRe = regexp.MustCompile(`^\d{1,8}$`)

type Service struct {
	db   *db.DB
	http *http.Client
	mu   sync.Mutex
	last time.Time // last background NAV refresh
}

func NewService(d *db.DB) *Service {
	return &Service{db: d, http: &http.Client{Timeout: 10 * time.Second}}
}

// Lookup is a scheme's identity and latest NAV from mfapi.in.
type Lookup struct {
	Code      int64   `json:"code"`
	Name      string  `json:"name"`
	FundHouse string  `json:"fundHouse"`
	Category  string  `json:"category"`
	Nav       float64 `json:"nav"`
	Date      string  `json:"date"` // YYYY-MM-DD
}

var errNotFound = fmt.Errorf("no fund found for that code")

func (s *Service) Lookup(ctx context.Context, code string) (*Lookup, error) {
	if !codeRe.MatchString(code) {
		return nil, fmt.Errorf("scheme code must be digits")
	}
	req, err := http.NewRequestWithContext(ctx, "GET", "https://api.mfapi.in/mf/"+code+"/latest", nil)
	if err != nil {
		return nil, err
	}
	resp, err := s.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("could not reach mfapi.in")
	}
	defer resp.Body.Close()
	var j struct {
		Meta struct {
			FundHouse string `json:"fund_house"`
			Category  string `json:"scheme_category"`
			Name      string `json:"scheme_name"`
		} `json:"meta"`
		Data []struct {
			Date string `json:"date"` // DD-MM-YYYY
			Nav  string `json:"nav"`
		} `json:"data"`
		Status string `json:"status"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&j); err != nil || resp.StatusCode != 200 || j.Status != "SUCCESS" || len(j.Data) == 0 {
		return nil, errNotFound
	}
	nav, err := strconv.ParseFloat(j.Data[0].Nav, 64)
	d, derr := time.Parse("02-01-2006", j.Data[0].Date)
	if err != nil || derr != nil || nav <= 0 {
		return nil, errNotFound
	}
	n, _ := strconv.ParseInt(code, 10, 64)
	return &Lookup{Code: n, Name: j.Meta.Name, FundHouse: j.Meta.FundHouse, Category: j.Meta.Category, Nav: nav, Date: d.Format("2006-01-02")}, nil
}

func (s *Service) List(ctx context.Context, now time.Time) ([]View, error) {
	fs, err := s.All(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]View, len(fs))
	for i, f := range fs {
		out[i] = ViewOf(f, now)
	}
	return out, nil
}

// Create looks the scheme up so name and NAV are the registry's, not the client's.
func (s *Service) Create(ctx context.Context, in Input) (*Fund, error) {
	l, err := s.Lookup(ctx, strconv.FormatInt(in.Code, 10))
	if err != nil {
		return nil, err
	}
	f := &Fund{ID: bson.NewObjectID(), Code: l.Code, Name: l.Name, FundHouse: l.FundHouse, Platform: strings.TrimSpace(in.Platform), AccountID: in.AccountID, Type: in.Type, Membership: in.Membership,
		Units: in.Units, AvgNav: in.AvgNav, Invested: in.invested(), Nav: &l.Nav, NavDate: l.Date, Sip: in.Sip, JoinedAt: in.JoinedAt}
	if f.JoinedAt == "" {
		f.JoinedAt = ist.Midnight(time.Now()).Format("2006-01-02")
	}
	return f, s.db.Tx(ctx, func(tx pgx.Tx) error { return s.save(ctx, tx, f) })
}

// Update changes the holding, platform, type, membership and SIP. A different scheme code re-reads the registry,
// so name, fund house and NAV follow the new code (errNotFound when there is no such scheme).
func (s *Service) Update(ctx context.Context, id bson.ObjectID, in Input) error {
	cur, err := s.get(ctx, id)
	if err != nil {
		return err
	}
	var l *Lookup // fetched before the row is locked
	if in.Code != cur.Code {
		if l, err = s.Lookup(ctx, strconv.FormatInt(in.Code, 10)); err != nil {
			return err
		}
	}
	_, err = s.modify(ctx, id, func(f *Fund) bool {
		f.Platform, f.AccountID, f.Type, f.Membership = strings.TrimSpace(in.Platform), in.AccountID, in.Type, in.Membership
		f.Units, f.AvgNav, f.Invested = in.Units, in.AvgNav, in.invested()
		if l != nil {
			f.Code, f.Name, f.FundHouse, f.Nav, f.NavDate = l.Code, l.Name, l.FundHouse, &l.Nav, l.Date
		}
		if in.JoinedAt != "" {
			f.JoinedAt = in.JoinedAt
		}
		if in.Membership == "Genius" {
			in.Sip = nil // the basket SIP covers it
		}
		Carry(f.Sip, in.Sip, time.Now())
		f.Sip = in.Sip
		return true
	})
	return err
}

func (s *Service) Delete(ctx context.Context, id bson.ObjectID) error {
	return s.db.One(ctx, `DELETE FROM ledger.funds WHERE user_id = $1 AND id = $2`, s.db.UserID, id)
}

// RecordGeniusSip books one basket instalment across the active Genius funds. ok is false without a live SIP, a fund or a NAV.
func (s *Service) RecordGeniusSip(ctx context.Context) (ok bool, err error) {
	g, err := s.GeniusSip(ctx)
	if err != nil || g == nil {
		return false, err
	}
	err = s.db.Tx(ctx, func(tx pgx.Tx) error {
		basket, err := s.read(ctx, tx, `AND f.membership = 'Genius' AND f.status <> 'exited' ORDER BY f.name, f.id FOR UPDATE`)
		if err != nil {
			return err
		}
		ptrs := make([]*Fund, len(basket))
		for i := range basket {
			ptrs[i] = &basket[i]
		}
		if ok = AddGeniusSip(ptrs, &g.Sip); !ok {
			return nil
		}
		for _, f := range ptrs {
			if err := s.save(ctx, tx, f); err != nil {
				return err
			}
		}
		return nil
	})
	return ok && err == nil, err
}

// Exit moves a fund out of the portfolio (a Genius rebalance, or a full redemption). ok is false when it already left.
func (s *Service) Exit(ctx context.Context, id bson.ObjectID, req ExitReq, now time.Time) (ok bool, err error) {
	return s.modify(ctx, id, func(f *Fund) bool {
		if f.Exited() {
			return false
		}
		date, proceeds := req.Date, Value(f)
		if date == "" {
			date = ist.Midnight(now).Format("2006-01-02")
		}
		if req.Proceeds != nil {
			proceeds = *req.Proceeds
		}
		Exit(f, date, proceeds)
		return true
	})
}

// Reenter puts an exited fund back. ok is false when it was never out.
func (s *Service) Reenter(ctx context.Context, id bson.ObjectID, now time.Time) (ok bool, err error) {
	return s.modify(ctx, id, func(f *Fund) bool {
		if !f.Exited() {
			return false
		}
		Reenter(f)
		f.JoinedAt = ist.Midnight(now).Format("2006-01-02")
		return true
	})
}

// RecordSip books one instalment; ok is false when the fund has no SIP or no NAV yet.
func (s *Service) RecordSip(ctx context.Context, id bson.ObjectID) (ok bool, err error) {
	return s.modify(ctx, id, AddSip)
}

// Refresh fetches the latest NAV for every fund; a fund whose lookup fails keeps its old NAV.
func (s *Service) Refresh(ctx context.Context) error {
	fs, err := s.All(ctx)
	if err != nil {
		return err
	}
	var wg sync.WaitGroup
	for _, f := range fs {
		if f.Exited() {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			l, err := s.Lookup(ctx, strconv.FormatInt(f.Code, 10))
			if err != nil {
				log.Printf("nav refresh %d: %v", f.Code, err)
				return
			}
			if _, err := s.db.Exec(ctx, `UPDATE ledger.funds SET nav = $3, nav_date = nullif($4, '')::date WHERE user_id = $1 AND id = $2`,
				s.db.UserID, f.ID, l.Nav, l.Date); err != nil {
				log.Printf("nav save %d: %v", f.Code, err)
			}
		}()
	}
	wg.Wait()
	return nil
}

// RefreshIfStale starts a background refresh unless one ran in the last 30 minutes. Never blocks the caller.
func (s *Service) RefreshIfStale() {
	s.mu.Lock()
	if time.Since(s.last) < 30*time.Minute {
		s.mu.Unlock()
		return
	}
	s.last = time.Now()
	s.mu.Unlock()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		if err := s.Refresh(ctx); err != nil {
			log.Printf("nav refresh: %v", err)
		}
	}()
}

type Slice struct {
	Name  string  `json:"name"`
	Value float64 `json:"value"`
}

type SipBrief struct {
	Name   string  `json:"name"`
	Amount float64 `json:"amount"`
	Day    int     `json:"day"`
}

type NextSip struct {
	Name   string  `json:"name"`
	Amount float64 `json:"amount"`
	Days   int     `json:"days"`
}

type Summary struct {
	Invested   float64    `json:"invested"`
	Value      float64    `json:"value"`
	Pnl        float64    `json:"pnl"`
	Count      int        `json:"count"`
	SipMonthly float64    `json:"sipMonthly"`
	AsOf       string     `json:"asOf,omitempty"`
	ByType     []Slice    `json:"byType"`
	ByPlatform []Slice    `json:"byPlatform"`
	Sips       []SipBrief `json:"sips"`
	NextSip    *NextSip   `json:"nextSip,omitempty"`
	Realised   float64    `json:"realised"` // gain or loss booked on funds that were sold out
	Exited     int        `json:"exited"`
	Genius     Genius     `json:"genius"`
}

// totals adds up the funds still held: money, splits by type and platform, and each live SIP. Exited funds stay out of every current
// figure and only count towards what was realised. Pure.
func totals(all []Fund) *Summary {
	out := &Summary{ByType: []Slice{}, ByPlatform: []Slice{}, Sips: []SipBrief{}}
	byType, byPlatform := map[string]float64{}, map[string]float64{}
	for i := range all {
		f := &all[i]
		if f.Exited() {
			out.Exited++
			out.Realised += Value(f) - f.Invested
			continue
		}
		out.Count++
		out.Invested += f.Invested
		out.Value += Value(f)
		byType[f.Type] += Value(f)
		byPlatform[f.Platform] += Value(f)
		out.AsOf = max(out.AsOf, f.NavDate)
		if sip := f.OwnSip(); sip.Live() {
			out.SipMonthly += sip.Amount
			out.Sips = append(out.Sips, SipBrief{Name: f.Name, Amount: sip.Amount, Day: sip.Day})
		}
	}
	out.Pnl = out.Value - out.Invested
	slices := func(m map[string]float64, out []Slice) []Slice {
		for name, v := range m {
			out = append(out, Slice{name, v})
		}
		sort.Slice(out, func(i, j int) bool {
			return out[i].Value > out[j].Value || out[i].Value == out[j].Value && out[i].Name < out[j].Name
		})
		return out
	}
	out.ByType, out.ByPlatform = slices(byType, out.ByType), slices(byPlatform, out.ByPlatform)
	return out
}

// Summary totals every fund. The Genius figures need each fund anyway, so they are all read once and added up here.
func (s *Service) Summary(ctx context.Context, now time.Time) (*Summary, error) {
	all, err := s.All(ctx)
	if err != nil {
		return nil, err
	}
	out := totals(all)
	out.Genius = GeniusOf(all, now)
	// the Genius basket has one SIP of its own, counted once whatever the number of funds in it
	if gs, err := s.GeniusSip(ctx); err != nil {
		return nil, err
	} else if gs != nil {
		out.Genius.Sip = gs
		if gs.Live() {
			d := ist.DaysUntil(gs.Day, now)
			out.Genius.SipInDays = &d
			out.SipMonthly += gs.Amount
			out.Sips = append(out.Sips, SipBrief{Name: "Genius basket", Amount: gs.Amount, Day: gs.Day})
		}
	}
	sort.Slice(out.Sips, func(i, j int) bool { return ist.DaysUntil(out.Sips[i].Day, now) < ist.DaysUntil(out.Sips[j].Day, now) })
	if len(out.Sips) > 0 {
		a := out.Sips[0]
		out.NextSip = &NextSip{Name: a.Name, Amount: a.Amount, Days: ist.DaysUntil(a.Day, now)}
	}
	return out, nil
}
