package posreport

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"
	"unicode"
)

// MaxPeriodDays is the longest stretch of days one total may stand for.
const MaxPeriodDays = 366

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
	// First and Last are zero when only the owner can say which days the
	// report covers; see Cover.
	First, Last time.Time
	IncludesTax bool
	Rows        int
	Skipped     int
	NetCents    int64
	TaxCents    int64
	StatedCents *int64
	Facts       []Fact
	// Fingerprint is the same for two files with the same sales, whatever
	// their name, row order, receipts and unused columns.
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
	case undated == s.Rows && !from.IsZero() && !to.Before(from):
		s.First, s.Last = Day(from), Day(to)
	}

	h := sha256.New()
	fmt.Fprintf(h, "1|%s|%t|%t|%s|%s\n", s.Kind, s.ByDay, s.IncludesTax, date(s.First), date(s.Last))
	for _, f := range s.Facts {
		fmt.Fprintf(h, "%s|%q|%q|%q|%d|%d|%d|%d\n", date(f.Day), f.Code, f.Name, f.Category, f.QtyMilli, f.NetCents, f.TaxCents, costOr(f.CostCents))
	}
	s.Fingerprint = hex.EncodeToString(h.Sum(nil))
	h.Reset()
	io.WriteString(h, s.Fingerprint)
	fmt.Fprintf(h, "|%d|%d|%s|%s", s.Rows, s.Skipped, date(rep.From), date(rep.To))
	if s.StatedCents != nil {
		fmt.Fprintf(h, "|%d", *s.StatedCents)
	}
	s.Seen = hex.EncodeToString(h.Sum(nil))
	return s
}

// Cover sets the days of a report whose rows have none. Totals for one
// single day are that day's.
func (s *Snapshot) Cover(first, last time.Time) {
	s.First, s.Last = Day(first), Day(last)
	if !s.First.Equal(s.Last) {
		return
	}
	s.ByDay = true
	for i := range s.Facts {
		s.Facts[i].Day = s.First
	}
}

// Days are the days the report speaks for: those with sales when it goes by
// day, else every day of its period.
func (s Snapshot) Days() []time.Time {
	var out []time.Time
	if s.ByDay {
		for _, f := range s.Facts { // sorted by day
			if n := len(out); n == 0 || !out[n-1].Equal(f.Day) {
				out = append(out, f.Day)
			}
		}
		return out
	}
	if s.First.IsZero() {
		return nil
	}
	for d := s.First; !d.After(s.Last); d = d.AddDate(0, 0, 1) {
		out = append(out, d)
	}
	return out
}

// HasProducts says whether the report names what was sold, not only totals.
func (s Snapshot) HasProducts() bool {
	return slices.ContainsFunc(s.Facts, func(f Fact) bool { return f.Code != "" || f.Name != "" })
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
