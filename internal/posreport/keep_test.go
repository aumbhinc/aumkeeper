package posreport

import (
	"math/rand/v2"
	"reflect"
	"slices"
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
	for round := range 200 {
		var rep Report
		rep.Kind, rep.From, rep.To = Transactions, nov(2), nov(8)
		for i := range 1 + r.IntN(60) {
			l := Line{Row: i + 2, Date: nov(2 + r.IntN(7)), Receipt: "R", Code: codes[r.IntN(4)], Name: names[r.IntN(5)], Category: []string{"", "Drinks"}[r.IntN(2)],
				QtyMilli: int64(r.IntN(5)-1) * 1000, NetCents: int64(r.IntN(900) - 100), TaxCents: int64(r.IntN(9))}
			if r.IntN(2) == 0 {
				l.CostCents = cents(int64(r.IntN(500) - 60))
			}
			rep.Lines = append(rep.Lines, l)
		}
		snap := Snap(rep)
		back := rep
		back.Lines = Lines(snap.Facts)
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
	if !s.ByDay || !reflect.DeepEqual(s.Days(), []time.Time{nov(2), nov(4)}) || s.HasProducts() {
		t.Errorf("days %v, by day %v", s.Days(), s.ByDay)
	}

	// Without days in the rows nothing is spread over them.
	undated := Report{Kind: ItemSales, Lines: []Line{{Name: "Mug", NetCents: 700}}}
	s = Snap(undated)
	if s.ByDay || s.Days() != nil || !s.HasProducts() {
		t.Errorf("undated: %+v", s)
	}
	before := s.Fingerprint
	s.Cover(nov(2), nov(8))
	if s.ByDay || len(s.Days()) != 7 || len(s.Facts) != 1 || !s.Facts[0].Day.IsZero() || s.Fingerprint != before {
		t.Errorf("a week's total: %+v", s)
	}
	s.Cover(nov(3), nov(3))
	if !s.ByDay || !reflect.DeepEqual(s.Days(), []time.Time{nov(3)}) {
		t.Errorf("one day's total: %+v", s)
	}
	undated.From, undated.To = nov(2), nov(8)
	if s = Snap(undated); !s.First.Equal(nov(2)) || !s.Last.Equal(nov(8)) || s.Fingerprint == before {
		t.Errorf("the days in the heading: %+v", s)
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
