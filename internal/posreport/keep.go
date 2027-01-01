package posreport

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"
)

// MaxPeriodDays is the longest stretch of days one total may stand for.
const MaxPeriodDays = 366

// Parts of cautions that point at the page where the file was read. A kept
// report has neither the rows left out nor a file to choose.
const (
	seeRowsBelow   = " See the rows left out below."
	nameSheetBelow = " To read it, give its name below and choose the file again."
)

// Fact is what a kept report says about one product or category on one day.
// Rows that differ only by receipt are one fact, and the receipt number is
// not in it. Refunds and rows without a cost are facts of their own, so that
// Analyze says the same of the facts as of the rows they came from.
type Fact struct {
	Day       time.Time // midnight UTC; zero when it is a total for the period
	Code      string
	Name      string
	Category  string
	Rows      int
	QtyMilli  int64
	NetCents  int64
	TaxCents  int64
	CostCents *int64 // nil when the report gives no cost
}

// Snapshot is a report as it would be kept (#1677, slice 2).
type Snapshot struct {
	Kind Kind
	// ByDay: every fact has its day. Without it the facts are totals for
	// First to Last, which can't be split.
	ByDay bool
	// First and Last are the days the page names: those of the rows, or the
	// longer period in the report's heading. They are zero when only the
	// owner can say which days the report covers; see Cover.
	First, Last time.Time
	// OwnerDays: the owner gave First and Last, and the file says nothing of
	// the kind. Two periods can then have the same file; see Cover.
	OwnerDays bool
	// Through is the last day the report speaks for, Last when it is zero;
	// see Until.
	Through     time.Time
	IncludesTax bool
	// Unsure, BeforeDiscounts, TaxUnclear and Cautions are the report's own:
	// what the owner was told may make the figures wrong stays with them.
	Unsure, BeforeDiscounts, TaxUnclear bool
	Cautions                            []string
	Rows                                int
	Skipped                             int
	NetCents                            int64
	TaxCents                            int64
	StatedCents                         *int64
	Facts                               []Fact
	// Sales is the same for two files with the same sales, whatever their
	// name, row order, receipts and unused columns, and however they were
	// read. Days that only the owner knows are not in it.
	Sales string
	// Fingerprint is Sales and how they were read: with tax or not, sure or
	// not, for which days.
	Fingerprint string
	// Seen is Fingerprint and everything else the owner was shown of the
	// file. It tells whether a file is the one they looked at.
	Seen string
}

// Snap turns a report into what would be kept of it.
func Snap(rep Report) Snapshot {
	s := Snapshot{
		Kind: rep.Kind, IncludesTax: rep.NetIncludesTax, Rows: len(rep.Lines), Skipped: len(rep.Skipped),
		StatedCents: rep.StatedNetCents,
		Unsure:      rep.Unsure, BeforeDiscounts: rep.BeforeDiscounts, TaxUnclear: rep.TaxUnclear,
	}
	for _, c := range rep.Cautions {
		s.Cautions = append(s.Cautions, storable(withoutPeople(strings.NewReplacer(seeRowsBelow, "", nameSheetBelow, "").Replace(c))))
	}
	undated := 0
	for _, l := range rep.Lines {
		if l.Date.IsZero() {
			undated++
		}
	}
	// With days on some rows only, the others can be from any of them.
	s.ByDay = s.Rows > 0 && undated == 0

	type key struct {
		day                  time.Time
		code, name, category string
		qty, net             int
		cost                 bool
	}
	at := map[key]int{}
	for _, l := range rep.Lines {
		s.NetCents += l.NetCents
		s.TaxCents += l.TaxCents
		k := key{code: storable(l.Code), name: storable(l.Name), category: storable(l.Category),
			qty: cmp.Compare(l.QtyMilli, 0), net: cmp.Compare(l.NetCents, 0)}
		if s.ByDay {
			k.day = Day(l.Date)
		}
		cost, known := ownCost(l)
		k.cost = known
		i, ok := at[k]
		if !ok {
			i = len(s.Facts)
			at[k] = i
			s.Facts = append(s.Facts, Fact{Day: k.day, Code: k.code, Name: k.name, Category: k.category})
			if known {
				s.Facts[i].CostCents = new(int64)
			}
		}
		f := &s.Facts[i]
		f.Rows++
		f.QtyMilli += l.QtyMilli
		f.NetCents += l.NetCents
		f.TaxCents += l.TaxCents
		if known {
			*f.CostCents += cost
		}
	}
	slices.SortFunc(s.Facts, func(a, b Fact) int {
		return cmp.Or(a.Day.Compare(b.Day), strings.Compare(a.Code, b.Code), strings.Compare(a.Name, b.Name),
			strings.Compare(a.Category, b.Category), cmp.Compare(a.NetCents, b.NetCents), cmp.Compare(a.QtyMilli, b.QtyMilli),
			cmp.Compare(costOr(a.CostCents), costOr(b.CostCents)))
	})

	from, to := rep.From, rep.To
	switch {
	case s.ByDay:
		s.First, s.Last = s.Facts[0].Day, s.Facts[len(s.Facts)-1].Day
		if !from.IsZero() && !to.IsZero() && !Day(from).After(s.First) && !Day(to).Before(s.Last) {
			s.First, s.Last = Day(from), Day(to)
		}
	case undated == s.Rows && !from.IsZero() && !to.Before(from):
		s.First, s.Last = Day(from), Day(to)
	}

	h := sha256.New()
	fmt.Fprintf(h, "1|%t\n", s.ByDay)
	if !s.ByDay {
		// Totals alone are the same sales only for the same days.
		fmt.Fprintf(h, "%s|%s\n", date(from), date(to))
	}
	for _, f := range s.Facts {
		fmt.Fprintf(h, "%s|%q|%q|%q|%d|%d|%d|%d\n", date(f.Day), f.Code, f.Name, f.Category, f.QtyMilli, f.NetCents, f.TaxCents, costOr(f.CostCents))
	}
	s.Sales = hex.EncodeToString(h.Sum(nil))
	s.print()
	h.Reset()
	fmt.Fprintf(h, "%s|%d|%d|%s|%s", s.Fingerprint, s.Rows, s.Skipped, date(rep.From), date(rep.To))
	if s.StatedCents != nil {
		fmt.Fprintf(h, "|%d", *s.StatedCents)
	}
	fmt.Fprintf(h, "|%q|%q", rep.Cautions, rep.Notes)
	s.Seen = hex.EncodeToString(h.Sum(nil))
	return s
}

// print works out the fingerprint.
func (s *Snapshot) print() {
	sum := sha256.Sum256(fmt.Appendf(nil, "%s|%s|%s|%s|%t|%t|%t|%t", s.Sales, s.Kind, date(s.First), date(s.Last), s.IncludesTax, s.Unsure, s.BeforeDiscounts, s.TaxUnclear))
	s.Fingerprint = hex.EncodeToString(sum[:])
}

// Cover sets the days of a report whose rows have none. Totals for one
// single day are that day's. When the owner gives other days than the file
// does, they become part of the fingerprint: two weeks can have the same
// totals, and are two reports. Seen stays what it was, as the file has not
// changed.
func (s *Snapshot) Cover(first, last time.Time) {
	first, last = Day(first), Day(last)
	s.OwnerDays = s.OwnerDays || !first.Equal(s.First) || !last.Equal(s.Last)
	s.First, s.Last, s.Through = first, last, time.Time{}
	s.print()
	if !s.First.Equal(s.Last) {
		return
	}
	s.ByDay = true
	for i := range s.Facts {
		s.Facts[i].Day = s.First
	}
}

// Until says which day was the last to be over when the report was kept. A
// report by day whose heading names later days doesn't speak for those, as
// "no sales" isn't known of them yet. It always speaks for days with sales.
func (s *Snapshot) Until(over time.Time) {
	if !s.ByDay {
		return
	}
	s.Through = Day(over)
	if _, sold := s.Sold(); s.Through.Before(sold) {
		s.Through = sold
	}
	if s.Through.After(s.Last) {
		s.Through = s.Last
	}
}

// Sold are the first and the last day with sales, of a report by day.
func (s Snapshot) Sold() (first, last time.Time) {
	return s.Facts[0].Day, s.Facts[len(s.Facts)-1].Day // sorted by day
}

// SellsOn says whether a report by day has sales on a day.
func (s Snapshot) SellsOn(day time.Time) bool {
	_, ok := slices.BinarySearchFunc(s.Facts, day, func(f Fact, d time.Time) int { return f.Day.Compare(d) })
	return ok
}

// End is Through, or Last.
func (s Snapshot) End() time.Time {
	if s.Through.IsZero() {
		return s.Last
	}
	return s.Through
}

// Days are the days the report speaks for: every day of its period, up to
// End. A day without sales is one of them: when a corrected report moves a
// sale to another day, an earlier report's sales for the first day must not
// count beside it.
func (s Snapshot) Days() []time.Time {
	var out []time.Time
	if s.First.IsZero() {
		return nil
	}
	for d := s.First; !d.After(s.End()); d = d.AddDate(0, 0, 1) {
		out = append(out, d)
	}
	return out
}

// HasProducts says whether the report names what was sold, not only totals.
func (s Snapshot) HasProducts() bool {
	return slices.ContainsFunc(s.Facts, func(f Fact) bool { return f.Code != "" || f.Name != "" })
}

// Report gives a kept report back to Analyze, with what makes it unsure.
func (s Snapshot) Report() Report {
	return Report{Kind: s.Kind, From: s.First, To: s.Last, Lines: Lines(s.Facts), NetIncludesTax: s.IncludesTax, StatedNetCents: s.StatedCents,
		Cautions: s.Cautions, Unsure: s.Unsure, BeforeDiscounts: s.BeforeDiscounts, TaxUnclear: s.TaxUnclear}
}

// Lines gives kept facts back to Analyze.
func Lines(facts []Fact) []Line {
	out := make([]Line, len(facts))
	for i, f := range facts {
		out[i] = Line{Date: f.Day, Code: f.Code, Name: f.Name, Category: f.Category,
			QtyMilli: f.QtyMilli, NetCents: f.NetCents, TaxCents: f.TaxCents, CostCents: f.CostCents, Rows: f.Rows}
	}
	return out
}

// Day is a time's own calendar day, as midnight UTC. It never moves the day
// into another time zone.
func Day(t time.Time) time.Time {
	y, m, d := t.Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
}

func date(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.Format(time.DateOnly)
}

func costOr(c *int64) int64 {
	if c == nil {
		return 0 // a known cost is never 0, see ownCost
	}
	return *c
}

// storable is text without what a database can't hold or a page can't show.
func storable(s string) string {
	return clean(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, strings.ToValidUTF8(s, "")))
}
