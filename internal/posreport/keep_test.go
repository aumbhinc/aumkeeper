package posreport

import (
	"math/rand/v2"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

// What is kept must mean what the owner saw: the analysis of the facts is
// the analysis of the rows, whatever the signs and gaps in them.
func TestKeptFactsMeanTheSame(t *testing.T) {
	r := rand.New(rand.NewPCG(1677, 2))
	items := []Item{
		{ID: 1, Name: "Cola", Codes: []ItemCode{{Value: "4000000000022", Units: 1}, {Value: "4000000000039", Units: 12}}, CostCents: cents(55), Stock: StockCounted, OnHand: 3},
		{ID: 2, Name: "Mug"},
	}
	codes := []string{"4000000000022", "4000000000039", "", "77"}
	names := []string{"Cola", "Mug", "mug", "Lamp", ""}
	for round := range 400 {
		var rep Report
		rep.Unsure, rep.BeforeDiscounts, rep.TaxUnclear, rep.NetIncludesTax = r.IntN(2) == 0, r.IntN(2) == 0, r.IntN(2) == 0, r.IntN(4) == 0
		if r.IntN(2) == 0 {
			rep.StatedNetCents = cents(int64(r.IntN(9000)))
		}
		rep.Kind, rep.From, rep.To = Transactions, nov(2), nov(8)
		for i := range 1 + r.IntN(60) {
			l := Line{Row: i + 2, Date: nov(2 + r.IntN(7)), Receipt: "R", Code: codes[r.IntN(4)], Name: names[r.IntN(5)], Category: []string{"", "Drinks"}[r.IntN(2)],
				QtyMilli: int64(r.IntN(5)-1) * []int64{1000, 1000, 333, 1}[r.IntN(4)], NetCents: int64(r.IntN(900) - 100), TaxCents: int64(r.IntN(9))}
			if r.IntN(2) == 0 {
				l.CostCents = cents(int64(r.IntN(500) - 60))
			}
			rep.Lines = append(rep.Lines, l)
		}
		snap := Snap(rep)
		back := snap.Report()
		want, got := Analyze(Input{Report: rep, Items: items, Expenses: rent}), Analyze(Input{Report: back, Items: items, Expenses: rent})
		// The order of equal products and the spelling that came first may
		// differ, the figures may not.
		for _, x := range []*Result{&want, &got} {
			for _, ps := range [][]Product{x.Products, x.Losing, x.Thin, x.NoCost, x.NotInCatalog, x.StockHints} {
				slices.SortFunc(ps, func(a, b Product) int { return int(a.NetCents - b.NetCents) })
				for i := range ps {
					ps[i].Name, ps[i].Code, ps[i].Match = "", "", 0
				}
			}
			x.Suggestions, x.Matched = nil, nil
		}
		if !reflect.DeepEqual(want, got) {
			t.Fatalf("round %d:\nrows  %+v\nfacts %+v", round, want, got)
		}
		if snap.NetCents != want.SalesCents || snap.Rows != len(rep.Lines) || !snap.ByDay {
			t.Fatalf("round %d: %+v", round, snap)
		}

		shuffled := rep
		shuffled.Lines = slices.Clone(rep.Lines)
		r.Shuffle(len(shuffled.Lines), func(i, j int) {
			shuffled.Lines[i], shuffled.Lines[j] = shuffled.Lines[j], shuffled.Lines[i]
		})
		for i := range shuffled.Lines {
			shuffled.Lines[i].Receipt = "other"
		}
		if again := Snap(shuffled); again.Fingerprint != snap.Fingerprint || again.Seen != snap.Seen {
			t.Fatalf("round %d: the row order changed the fingerprint", round)
		}
		shuffled.Lines[0].NetCents++
		if Snap(shuffled).Fingerprint == snap.Fingerprint {
			t.Fatalf("round %d: another amount has the same fingerprint", round)
		}
	}
}

func TestSnapshotDays(t *testing.T) {
	// Midnight in Honolulu is ten in the morning in UTC; the day is the
	// register's own.
	hawaii := time.FixedZone("HST", -10*3600)
	east := time.FixedZone("+14", 14*3600)
	s := Snap(Report{Kind: DailyTotals, Lines: []Line{
		{Date: time.Date(2026, 11, 4, 0, 0, 0, 0, hawaii), NetCents: 100},
		{Date: time.Date(2026, 11, 2, 0, 0, 0, 0, east), NetCents: 100},
	}})
	if !s.ByDay || !reflect.DeepEqual(s.Days(), []time.Time{nov(2), nov(3), nov(4)}) || s.HasProducts() {
		t.Errorf("days %v, by day %v", s.Days(), s.ByDay)
	}

	// Without days in the rows nothing is spread over them.
	undated := Report{Kind: ItemSales, Lines: []Line{{Name: "Mug", NetCents: 700}}}
	s = Snap(undated)
	if s.ByDay || s.Days() != nil || !s.HasProducts() {
		t.Errorf("undated: %+v", s)
	}
	before, week := s, s
	week.Cover(nov(2), nov(8))
	if week.ByDay || len(week.Days()) != 7 || len(week.Facts) != 1 || !week.Facts[0].Day.IsZero() {
		t.Errorf("a week's total: %+v", week)
	}
	// Two weeks can have the same totals: the same file, and two reports.
	next, again := Snap(undated), Snap(undated)
	next.Cover(nov(9), nov(15))
	again.Cover(nov(2), nov(8))
	if week.Fingerprint == before.Fingerprint || next.Fingerprint == week.Fingerprint || again.Fingerprint != week.Fingerprint || !week.OwnerDays {
		t.Error("the owner's days don't tell two weeks apart")
	}
	if next.Sales != before.Sales || next.Seen != before.Seen {
		t.Error("the owner's days changed what the file says")
	}
	s.Cover(nov(3), nov(3))
	if !s.ByDay || !reflect.DeepEqual(s.Days(), []time.Time{nov(3)}) {
		t.Errorf("one day's total: %+v", s)
	}
	undated.From, undated.To = nov(2), nov(8)
	if s = Snap(undated); !s.First.Equal(nov(2)) || !s.Last.Equal(nov(8)) || s.Fingerprint == before.Fingerprint {
		t.Errorf("the days in the heading: %+v", s)
	}
	dated := s.Fingerprint
	if s.Cover(s.First, s.Last); s.Fingerprint != dated || s.OwnerDays {
		t.Error("the heading's own days count as the owner's")
	}
	// Days on some rows only: the others can be from any of them.
	undated.Lines = append(undated.Lines, Line{Name: "Cup", Date: nov(3), NetCents: 5})
	if s = Snap(undated); s.ByDay || !s.First.IsZero() {
		t.Errorf("half dated: %+v", s)
	}
	// The stated total is shown, so it is part of what was seen.
	a, b := Snap(undated), undated
	b.StatedNetCents = cents(999)
	if b := Snap(b); a.Fingerprint != b.Fingerprint || a.Seen == b.Seen {
		t.Error("the report's own total: same sales, not the same page")
	}
	if got := Snap(Report{Lines: []Line{{Name: "a\x00b\xff", NetCents: 1}}}).Facts[0].Name; got != "a b" {
		t.Errorf("name %q", got)
	}
}

// keptAsRead says that a file means the same once it is kept: the figures,
// the days and what makes them unsure.
func keptAsRead(t *testing.T, r Report) {
	t.Helper()
	snap := Snap(r)
	back := snap.Report()
	if snap.First.IsZero() && !r.From.IsZero() {
		back.From, back.To = r.From, r.To // the owner has to give these
	}
	figures := func(rep Report) []any {
		a := Analyze(Input{Report: rep, Expenses: rent})
		return []any{a.Rows, a.SalesCents, a.RefundCents, a.CostCents, a.CoverageBP, a.NetCents, a.Held, date(a.From), date(a.To), a.SalesIncludeTax,
			a.BeforeDiscounts, a.TaxUnclear, a.DifferenceCents, a.Categories, len(a.Products), len(rep.Cautions)}
	}
	if want, got := figures(r), figures(back); !reflect.DeepEqual(want, got) {
		t.Errorf("read %v\nkept %v", want, got)
	}
	if said := strings.Join(snap.Cautions, " "); strings.Contains(said, "below") {
		t.Errorf("a kept report has nothing below: %q", said)
	}
}

// Everything the page said about a report tells it from another reading of
// the same sales, and none of it hides that they are the same sales.
func TestSnapshotReading(t *testing.T) {
	rep := Report{Kind: ItemSales, From: nov(2), To: nov(8), Lines: []Line{{Date: nov(3), Name: "Mug", NetCents: 700}}}
	first := Snap(rep)
	if !first.First.Equal(nov(2)) || !first.Last.Equal(nov(8)) || len(first.Days()) != 7 {
		t.Errorf("the heading's days: %+v", first)
	}
	// It speaks for the days that were over, and for those with sales.
	for over, days := range map[int]int{1: 2, 3: 2, 5: 4, 8: 7, 20: 7} {
		s := first
		if s.Until(nov(over)); len(s.Days()) != days || s.Fingerprint != first.Fingerprint {
			t.Errorf("%d November was over: %d days, want %d", over, len(s.Days()), days)
		}
	}
	if !first.SellsOn(nov(3)) || first.SellsOn(nov(2)) || first.SellsOn(nov(4)) {
		t.Error("the wrong day has sales")
	}
	for name, change := range map[string]func(*Report){
		"kind":        func(r *Report) { r.Kind = Transactions },
		"tax in it":   func(r *Report) { r.NetIncludesTax = true },
		"tax unclear": func(r *Report) { r.TaxUnclear = true },
		"discounts":   func(r *Report) { r.BeforeDiscounts = true },
		"unsure":      func(r *Report) { r.Unsure = true },
		"last day":    func(r *Report) { r.To = nov(9) },
		"cautions":    func(r *Report) { r.Cautions = []string{"x"} },
		"notes":       func(r *Report) { r.Notes = []string{"x"} },
		"rows left":   func(r *Report) { r.Skipped = []Skipped{{4, whyBroken}} },
	} {
		other := rep
		change(&other)
		s := Snap(other)
		if s.Sales != first.Sales || s.Seen == first.Seen {
			t.Errorf("%s: same sales %v, same page %v", name, s.Sales == first.Sales, s.Seen == first.Seen)
		}
		if told := name == "cautions" || name == "notes" || name == "rows left"; (s.Fingerprint == first.Fingerprint) != told {
			t.Errorf("%s: same reading %v", name, !told)
		}
	}
	// Half of the rows without a day: the days that are known still count.
	half := func(day int) Snapshot {
		return Snap(Report{From: nov(day), To: nov(day), Lines: []Line{{Date: nov(day), Name: "Mug", NetCents: 700}, {Name: "Cup", NetCents: 5}}})
	}
	if half(2).Sales == half(9).Sales {
		t.Error("two weeks with the same totals are one report")
	}
}
