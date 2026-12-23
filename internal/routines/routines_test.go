package routines

import (
	"encoding/json"
	"math"
	"slices"
	"strings"
	"testing"
	"time"
	_ "time/tzdata"
)

var chicago = func() *time.Location {
	l, err := time.LoadLocation("America/Chicago")
	if err != nil {
		panic(err)
	}
	return l
}()

func local(t *testing.T, s string) time.Time {
	t.Helper()
	v, err := time.ParseInLocation("2006-01-02 15:04", s, chicago)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func cadence(t *testing.T, s string) Cadence {
	t.Helper()
	c, err := ParseCadence(s)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestParseCadence(t *testing.T) {
	for in, want := range map[string]string{
		"every 15 minutes":               "every 15 minutes",
		"Hourly":                         "every 1 hours",
		"every 90 minutes 22:00-06:00":   "every 90 minutes 22:00-06:00",
		"every 2 hours kitchen":          "every 2 hours kitchen",
		"daily":                          "every 1 days at 09:00",
		"every 3 days at 5:30":           "every 3 days at 05:30",
		"daily at kitchen close":         "every 1 days at kitchen close",
		"weekly on thu, mon at 10:00":    "every 1 weeks on mon,thu at 10:00",
		"monthly on day 31":              "every 1 months in jan on day 31 at 09:00",
		"quarterly on day 1 at 09:00":    "every 3 months in jan on day 1 at 09:00",
		"annually in feb on day 1":       "every 12 months in feb on day 1 at 09:00",
		"every 6 months in mar on day 2": "every 6 months in mar on day 2 at 09:00",
		"shift start":                    "shift start",
		"on fuel delivery":               "on fuel_delivery",
	} {
		c, err := ParseCadence(in)
		if err != nil {
			t.Errorf("%q: %v", in, err)
			continue
		}
		if c.String() != want {
			t.Errorf("%q = %q, want %q", in, c, want)
		}
		if again, err := ParseCadence(c.String()); err != nil || again.String() != want {
			t.Errorf("%q does not read back: %q %v", want, again, err)
		}
	}
	for _, in := range []string{
		"", "sometimes", "every 5 minutes", "every 25 hours", "every 0 days", "every 30 minutes 25:00-26:00",
		"weekly", "weekly on someday", "monthly", "monthly on day 32", "annually in foo on day 1", "daily on mon",
		"on tuesday", "every 99999999999999999999 days", "every 40 days", "daily at noon", "daily please",
	} {
		if c, err := ParseCadence(in); err == nil {
			t.Errorf("%q should be refused, got %q", in, c)
		}
	}
}

func TestLatest(t *testing.T) {
	shifts, _ := ParseShiftStarts("22:00, 06:00, 14:00")
	s := Settings{ShiftStarts: shifts, Kitchen: &Window{From: 10 * 60, To: 60}} // 10:00 to 01:00
	for _, tc := range []struct{ cadence, after, now, want string }{
		{"every 15 minutes", "2026-12-23 09:00", "2026-12-23 09:44", "2026-12-23 09:30"},
		{"every 15 minutes", "2026-12-23 09:30", "2026-12-23 09:44", ""}, // already made
		{"every 30 minutes", "2026-12-23 23:30", "2026-12-24 00:10", "2026-12-24 00:00"},
		// An overnight window keeps its own start, across midnight.
		{"every 90 minutes 22:00-06:00", "2026-12-23 12:00", "2026-12-24 02:45", "2026-12-24 02:30"},
		{"every 90 minutes 22:00-06:00", "2026-12-24 05:30", "2026-12-24 12:00", ""},
		{"every 2 hours kitchen", "2026-12-23 09:00", "2026-12-24 00:30", "2026-12-24 00:00"},
		{"daily at 05:30", "2026-12-22 12:00", "2026-12-23 05:29", ""},
		{"daily at 05:30", "2026-12-22 12:00", "2026-12-23 05:30", "2026-12-23 05:30"},
		{"daily at kitchen close", "2026-12-23 12:00", "2026-12-24 01:05", "2026-12-24 01:00"},
		{"shift start", "2026-12-23 14:30", "2026-12-24 03:00", "2026-12-23 22:00"},
		{"shift end", "2026-12-23 22:30", "2026-12-24 05:10", "2026-12-24 05:00"},
		{"weekly on mon,thu at 10:00", "2026-12-22 00:00", "2026-12-24 11:00", "2026-12-24 10:00"},
		{"every 2 weeks on mon", "2026-12-01 00:00", "2026-12-31 00:00", "2026-12-28 09:00"},
		{"monthly on day 31", "2027-02-01 00:00", "2027-03-01 00:00", "2027-02-28 09:00"},
		{"quarterly on day 1", "2026-12-23 00:00", "2027-01-01 09:00", "2027-01-01 09:00"},
		{"quarterly on day 1", "2027-01-02 00:00", "2027-03-31 00:00", ""},
		{"annually in feb on day 1", "2026-12-23 00:00", "2027-06-01 00:00", "2027-02-01 09:00"},
		// Down for a day: only the latest round appears.
		{"hourly", "2026-12-22 09:00", "2026-12-23 09:05", "2026-12-23 09:00"},
		{"on delivery", "2026-12-22 09:00", "2026-12-23 09:05", ""},
	} {
		got, ok := cadence(t, tc.cadence).Latest(local(t, tc.after), local(t, tc.now), chicago, s)
		if tc.want == "" {
			if ok {
				t.Errorf("%s after %s at %s: got %s, want nothing", tc.cadence, tc.after, tc.now, got)
			}
			continue
		}
		if want := local(t, tc.want); !ok || !got.Equal(want) {
			t.Errorf("%s after %s at %s: got %s %v, want %s", tc.cadence, tc.after, tc.now, got, ok, want)
		}
	}
}

// Walking a clock minute by minute, as the worker will, makes each round
// exactly once, on ordinary days and when the clocks change.
func TestNoRoundIsMadeTwiceOrSkipped(t *testing.T) {
	shifts, _ := ParseShiftStarts("06:00,14:00,22:00")
	s := Settings{ShiftStarts: shifts, Kitchen: &Window{From: 10 * 60, To: 60}}
	for _, tc := range []struct {
		name, day string
		hours     int
	}{{"ordinary", "2026-12-23", 24}, {"spring forward", "2027-03-14", 23}, {"fall back", "2027-11-07", 25}} {
		start := local(t, tc.day+" 00:00")
		end := start.Add(time.Duration(tc.hours) * time.Hour)
		if !end.Equal(local(t, tc.day+" 00:00").AddDate(0, 0, 1)) {
			t.Fatalf("%s is not %d hours", tc.day, tc.hours)
		}
		for spec, want := range map[string]int{
			"every 15 minutes": tc.hours * 4, "every 1 hours": tc.hours, "shift start": 3, "shift end": 3,
			"daily at 02:30": 1, "daily at 01:30": 1, "daily at kitchen close": 1,
		} {
			c, last := cadence(t, spec), start.Add(-time.Second)
			seen := map[int64]bool{}
			for now := start; now.Before(end); now = now.Add(time.Minute) {
				if at, ok := c.Latest(last, now, chicago, s); ok {
					if seen[at.Unix()] {
						t.Fatalf("%s, %s: %s made twice", tc.name, spec, at)
					}
					if now.Sub(at) >= time.Minute {
						t.Errorf("%s, %s: %s seen late at %s", tc.name, spec, at, now)
					}
					seen[at.Unix()], last = true, at
				}
			}
			if len(seen) != want {
				t.Errorf("%s, %s: %d rounds, want %d", tc.name, spec, len(seen), want)
			}
		}
	}
}

func TestNextAgreesWithLatest(t *testing.T) {
	shifts, _ := ParseShiftStarts("07:00,19:00")
	s := Settings{ShiftStarts: shifts, Kitchen: &Window{From: 600, To: 1320}}
	from := local(t, "2026-12-23 13:05")
	for _, spec := range []string{"every 45 minutes 22:00-06:00", "shift end", "every 3 days", "every 2 weeks on tue", "every 6 months in feb on day 30"} {
		c := cadence(t, spec)
		next := c.Next(from, 3, chicago, s)
		if len(next) != 3 {
			t.Fatalf("%s: %d times", spec, len(next))
		}
		prev := from
		for _, n := range next {
			if got, ok := c.Latest(prev, n, chicago, s); !ok || !got.Equal(n) {
				t.Errorf("%s: Next says %s, Latest %s %v", spec, n, got, ok)
			}
			if _, ok := c.Latest(prev, n.Add(-time.Minute), chicago, s); ok {
				t.Errorf("%s: a round before %s was left out", spec, n)
			}
			prev = n
		}
	}
}

func TestMissingFactsStopARoutine(t *testing.T) {
	now := local(t, "2026-12-23 13:05")
	for spec, want := range map[string]error{
		"shift start": ErrNoShifts, "every 1 hours kitchen": ErrNoKitchen, "daily at kitchen open": ErrNoKitchen, "daily": nil,
	} {
		c := cadence(t, spec)
		if got := c.Missing(Settings{}); got != want {
			t.Errorf("%s: %v, want %v", spec, got, want)
		}
		if _, ok := c.Latest(now.AddDate(0, 0, -3), now, chicago, Settings{}); ok != (want == nil) {
			t.Errorf("%s ran = %v without its facts", spec, ok)
		}
		if n := c.Next(now, 1, chicago, Settings{}); (len(n) > 0) != (want == nil) {
			t.Errorf("%s previewed %v without its facts", spec, n)
		}
	}
}

func TestValidateReportsEveryProblem(t *testing.T) {
	lo, hi, nan := 50.0, 40.0, math.NaN()
	err := Template{
		Key: "x", Title: "Two\nlines", Category: "nope", Department: "store", Role: "Cashier", Priority: "urgent",
		Cadence: "every 30 minutes", DueMinutes: 45,
		Proof: []Proof{{Kind: "photo", Label: "a"}, {Kind: "photo", Label: "b"}, {Kind: "number", Label: "c", Min: &lo, Max: &hi}, {Kind: "number", Label: "d", Min: &nan}, {Kind: "video", Label: "e"}},
	}.Validate()
	if err == nil {
		t.Fatal("accepted")
	}
	for _, want := range []string{"line break", "category", "priority", "before it is due", "1 to 15 steps", "lowest is above", "usable number", "one photo", `"video"`} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("no mention of %q in: %v", want, err)
		}
	}
}

func TestPackages(t *testing.T) {
	for _, p := range Packages {
		_, list, err := Load(p.Key)
		if err != nil {
			t.Fatal(err)
		}
		byKey := map[string]Template{}
		units := map[Unit]int{}
		events := map[string]bool{}
		for _, x := range list {
			byKey[x.Key] = x
			c := cadence(t, x.Cadence)
			units[c.Unit]++
			events[c.Event] = true
			// Real names of people or brands do not belong in a shared library.
			raw, _ := json.Marshal(x)
			for _, name := range []string{"krispy", "swan"} {
				if strings.Contains(strings.ToLower(string(raw)), name) {
					t.Errorf("%s names %q", x.Key, name)
				}
			}
			// A stated rule is a starting point, so it says what to check.
			if x.Source != "" && x.Category == "compliance" && x.Confirm == "" {
				t.Errorf("%s cites a rule but asks the owner to confirm nothing", x.Key)
			}
		}
		for _, u := range []Unit{Minutes, Days, Weeks, Months, ShiftStart, ShiftEnd, OnEvent} {
			if units[u] == 0 {
				t.Errorf("%s has no %s routine", p.Key, u)
			}
		}
		for _, e := range []string{"equipment_failure", "customer_complaint", "incident", "fire", "gas_smell"} {
			if !events[e] {
				t.Errorf("%s has nothing for %s", p.Key, e)
			}
		}
		if p.Key != "gas-station-kitchen-24h" {
			continue
		}
		have := map[string]bool{}
		for _, x := range list {
			have[x.Category] = true
		}
		for _, c := range Categories {
			if !have[c.Key] {
				t.Errorf("no routine for %s", c.Name)
			}
		}
		// The safety limits, pinned: changing one must be deliberate.
		if p := byKey["chicken-cook"].Proof[0]; !p.OutOfRange(164.9) || p.OutOfRange(165) {
			t.Error("chicken limit is not 165°F")
		}
		if p := byKey["kitchen-temps"].Proof[0]; !p.OutOfRange(134.9) || p.OutOfRange(135) {
			t.Error("hot holding limit is not 135°F")
		}
		if p := byKey["cooler-temps"].Proof[0]; !p.OutOfRange(41.1) || p.OutOfRange(41) {
			t.Error("cold holding limit is not 41°F")
		}
	}
	// Every event a person can report starts something somewhere.
	_, full, _ := Load("gas-station-kitchen-24h")
	for _, e := range Events {
		if !slices.ContainsFunc(full, func(x Template) bool { return x.Cadence == "on "+e }) {
			t.Errorf("nothing starts on %s", e)
		}
	}
	if _, _, err := Load("nope"); err != ErrNoPackage {
		t.Errorf("unknown package: %v", err)
	}
}
