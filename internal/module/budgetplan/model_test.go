package budgetplan

import "testing"

func p64(v int64) *int64  { return &v }
func ps(v string) *string { return &v }
func pi(v int) *int       { return &v }

func TestEffectiveIn(t *testing.T) {
	wedding := Line{AmountType: Tapering, AmountPaise: 0, StartPaise: p64(8000000), SettlesMonth: ps("2027-02")}
	card := Line{AmountType: Estimated, AmountPaise: 2000000, LowPaise: p64(1000000), HighPaise: p64(3500000)}
	ends := Line{AmountType: Ends, AmountPaise: 250000, EndsMonth: ps("2027-01")}
	for _, c := range []struct {
		name  string
		line  Line
		month string
		want  Range
	}{
		{"fixed is the same every month", Line{AmountType: Fixed, AmountPaise: 1157800}, "2027-03", Range{1157800, 1157800, 1157800}},
		{"estimate carries its range", card, "2027-01", Range{1000000, 2000000, 3500000}},
		{"tapering is high before it settles", wedding, "2027-01", Range{0, 8000000, 8000000}},
		{"tapering drops to the normal amount once settled", wedding, "2027-02", Range{}},
		{"tapering that rises is risky at the new level", Line{AmountType: Tapering, AmountPaise: 500000, StartPaise: p64(100000), SettlesMonth: ps("2027-02")}, "2027-01", Range{100000, 100000, 500000}},
		{"ends applies in its last month", ends, "2027-01", Range{250000, 250000, 250000}},
		{"ends stops after its last month", ends, "2027-02", Range{}},
	} {
		if got := c.line.EffectiveIn(c.month); got != c.want {
			t.Errorf("%s: got %+v, want %+v", c.name, got, c.want)
		}
	}
}

func TestSplitLosesNoPaise(t *testing.T) {
	for _, paise := range []int64{0, 1, 7, 99999, 1157801, maxPaise} {
		for _, bp := range []int{0, 1, 3333, 5000, 6667, 10000} {
			a, b := Split(paise, bp)
			if a+b != paise || a < 0 || b < 0 {
				t.Errorf("Split(%d, %d) = %d, %d", paise, bp, a, b)
			}
		}
	}
	if a, b := Split(10001, 5000); a != 5000 || b != 5001 {
		t.Errorf("odd paisa should land on B: %d, %d", a, b)
	}
}

func TestSharedLineSplitModes(t *testing.T) {
	plan := Plan{Month: "2027-01", IncomeAPaise: 6000000, IncomeBPaise: 4000000}
	line := func(mode string, bp int) Line {
		return Line{Bucket: BucketCommitment, Owner: OwnerShared, SplitMode: mode, SplitABP: bp, AmountType: Fixed, AmountPaise: 1000000}
	}
	for _, c := range []struct {
		name   string
		l      Line
		wa, wb int64
	}{
		{"equal", line(SplitEqual, 5000), 500000, 500000},
		{"by income 60:40", line(SplitIncome, 5000), 600000, 400000},
		{"custom 70:30", line(SplitCustom, 7000), 700000, 300000},
		{"owned by a", Line{Bucket: BucketFlexible, Owner: OwnerA, AmountType: Fixed, AmountPaise: 1000000}, 1000000, 0},
		{"owned by b", Line{Bucket: BucketFlexible, Owner: OwnerB, AmountType: Fixed, AmountPaise: 1000000}, 0, 1000000},
	} {
		lines := []Line{c.l}
		Fill(plan, lines)
		if lines[0].ShareA != c.wa || lines[0].ShareB != c.wb {
			t.Errorf("%s: got %d/%d, want %d/%d", c.name, lines[0].ShareA, lines[0].ShareB, c.wa, c.wb)
		}
	}
	// With no income entered, an income split falls back to equal instead of dividing by zero.
	lines := []Line{line(SplitIncome, 5000)}
	Fill(Plan{Month: "2027-01"}, lines)
	if lines[0].ShareA != 500000 {
		t.Errorf("no income: A share %d", lines[0].ShareA)
	}
}

func TestFillTotals(t *testing.T) {
	plan := Plan{Month: "2027-01", IncomeAPaise: 7000000, IncomeBPaise: 3000000, BufferPaise: 100000}
	lines := []Line{
		{Bucket: BucketCommitment, Owner: OwnerShared, SplitMode: SplitEqual, AmountType: Fixed, AmountPaise: 1600000},                                                  // rent
		{Bucket: BucketInvestment, Owner: OwnerA, AmountType: Fixed, AmountPaise: 400000},                                                                               // SIPs
		{Bucket: BucketCardDues, Owner: OwnerA, AmountType: Estimated, AmountPaise: 2000000, LowPaise: p64(1000000), HighPaise: p64(3500000)},                           // card bill
		{Bucket: BucketWedding, Owner: OwnerShared, SplitMode: SplitEqual, AmountType: Tapering, AmountPaise: 0, StartPaise: p64(1500000), SettlesMonth: ps("2027-02")}, // wedding
		{Bucket: BucketFlexible, Owner: OwnerB, AmountType: Fixed, AmountPaise: 300000},
	}
	s := Fill(plan, lines)
	want := Summary{
		IncomePaise: 10000000, CommittedPaise: 1600000 + 2000000, InvestmentPaise: 400000, SpendingPaise: 100000 + 1500000 + 300000, BufferPaise: 100000,
		AIncomePaise: 7000000, BIncomePaise: 3000000,
	}
	want.ExpectedExtra = 10000000 - 3600000 - 400000 - 1900000 // 4,100,000
	want.SafeExtra = 10000000 - (1600000 + 400000 + 3500000 + 1500000 + 300000 + 100000)
	if s.IncomePaise != want.IncomePaise || s.CommittedPaise != want.CommittedPaise || s.InvestmentPaise != want.InvestmentPaise ||
		s.SpendingPaise != want.SpendingPaise || s.ExpectedExtra != want.ExpectedExtra || s.SafeExtra != want.SafeExtra {
		t.Errorf("got %+v\nwant %+v", s, want)
	}
	if s.SafeExtra >= s.ExpectedExtra {
		t.Error("safe extra must be below expected extra when a line is uncertain")
	}
	if s.AOutPaise+s.BOutPaise != s.CommittedPaise+s.InvestmentPaise+s.SpendingPaise {
		t.Errorf("partners' outgoings %d + %d should add up to the plan's %d", s.AOutPaise, s.BOutPaise, s.CommittedPaise+s.InvestmentPaise+s.SpendingPaise)
	}
	if s.Deficit {
		t.Error("this plan has cash left over")
	}
}

func TestFillDeficitAndEmpty(t *testing.T) {
	if s := Fill(Plan{Month: "2027-01"}, nil); s.ExpectedExtra != 0 || s.SafeExtra != 0 || s.Deficit {
		t.Errorf("an empty plan is flat: %+v", s)
	}
	s := Fill(Plan{Month: "2027-01", IncomeAPaise: 100000}, []Line{{Bucket: BucketCommitment, Owner: OwnerA, AmountType: Fixed, AmountPaise: 300000}})
	if !s.Deficit || s.ExpectedExtra != -200000 {
		t.Errorf("a shortfall should show as a negative extra: %+v", s)
	}
}

func TestLineInputClean(t *testing.T) {
	ok := func() LineInput {
		return LineInput{Name: " Rent ", Bucket: BucketCommitment, AmountType: Fixed, AmountPaise: 1600000}
	}
	in := ok()
	if msg := in.Clean(); msg != "" || in.Name != "Rent" || in.Owner != OwnerShared || in.SplitMode != SplitEqual || *in.SplitABP != 5000 {
		t.Errorf("defaults: %q %+v", msg, in)
	}
	// Fields of another amount type are dropped, so the table's checks always hold.
	in = ok()
	in.LowPaise, in.StartPaise, in.EndsMonth = p64(1), p64(2), ps("2027-01")
	if msg := in.Clean(); msg != "" || in.LowPaise != nil || in.StartPaise != nil || in.EndsMonth != nil {
		t.Errorf("a fixed line keeps no range: %q %+v", msg, in)
	}
	// A stored custom share only counts for a shared, custom line.
	in = ok()
	in.Owner, in.SplitMode, in.SplitABP = OwnerA, SplitCustom, pi(7000)
	if in.Clean(); in.SplitMode != SplitEqual || *in.SplitABP != 5000 {
		t.Errorf("owned line keeps no split: %+v", in)
	}
	for name, mut := range map[string]func(*LineInput){
		"no name":               func(i *LineInput) { i.Name = "  " },
		"bad bucket":            func(i *LineInput) { i.Bucket = "fun" },
		"bad owner":             func(i *LineInput) { i.Owner = "c" },
		"negative":              func(i *LineInput) { i.AmountPaise = -1 },
		"too big":               func(i *LineInput) { i.AmountPaise = maxPaise + 1 },
		"bad share":             func(i *LineInput) { i.SplitMode, i.SplitABP = SplitCustom, pi(10001) },
		"unknown type":          func(i *LineInput) { i.AmountType = "weekly" },
		"estimate no range":     func(i *LineInput) { i.AmountType = Estimated },
		"estimate out of order": func(i *LineInput) { i.AmountType, i.LowPaise, i.HighPaise = Estimated, p64(2000000), p64(3000000) },
		"tapering no month":     func(i *LineInput) { i.AmountType, i.StartPaise = Tapering, p64(5) },
		"tapering bad month":    func(i *LineInput) { i.AmountType, i.StartPaise, i.SettlesMonth = Tapering, p64(5), ps("2027-13") },
		"ends no month":         func(i *LineInput) { i.AmountType = Ends },
		"ends bad month":        func(i *LineInput) { i.AmountType, i.EndsMonth = Ends, ps("Jan 2027") },
	} {
		in := ok()
		mut(&in)
		if in.Clean() == "" {
			t.Errorf("%s should be rejected", name)
		}
	}
}

func TestHouseholdInputClean(t *testing.T) {
	good := func() HouseholdInput {
		var in HouseholdInput
		in.Members = append(in.Members, struct {
			Slot         string `json:"slot"`
			Name         string `json:"name"`
			LinkedUserID *int64 `json:"linked_user_id"`
			IncomePaise  int64  `json:"income_paise"`
		}{"a", " Sangeeth ", p64(4), 6675200}, struct {
			Slot         string `json:"slot"`
			Name         string `json:"name"`
			LinkedUserID *int64 `json:"linked_user_id"`
			IncomePaise  int64  `json:"income_paise"`
		}{"b", "Silpa", p64(3), 0})
		return in
	}
	in := good()
	if msg := in.Clean(); msg != "" || in.Members[0].Name != "Sangeeth" || in.DefaultSplit != SplitEqual {
		t.Errorf("good household: %q %+v", msg, in)
	}
	for name, mut := range map[string]func(*HouseholdInput){
		"one partner":     func(i *HouseholdInput) { i.Members = i.Members[:1] },
		"two a":           func(i *HouseholdInput) { i.Members[1].Slot = "a" },
		"blank name":      func(i *HouseholdInput) { i.Members[1].Name = " " },
		"same user":       func(i *HouseholdInput) { i.Members[1].LinkedUserID = p64(4) },
		"negative income": func(i *HouseholdInput) { i.Members[0].IncomePaise = -5 },
		"bad default":     func(i *HouseholdInput) { i.DefaultSplit = "random" },
	} {
		in := good()
		mut(&in)
		if in.Clean() == "" {
			t.Errorf("%s should be rejected", name)
		}
	}
}

func TestParseMonth(t *testing.T) {
	for s, want := range map[string]bool{"2027-01": true, "2027-1": false, "2027-13": false, "2027-01-01": false, "": false, "Jan 2027": false} {
		if got := ParseMonth(s); got != want {
			t.Errorf("ParseMonth(%q) = %v", s, got)
		}
	}
}
