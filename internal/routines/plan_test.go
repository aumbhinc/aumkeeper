package routines

import (
	"fmt"
	"testing"
	"time"
)

// A published schedule can put different people on each day. A shift nobody
// is planned for is empty, never assumed staffed (#1429).
func TestPlanDays(t *testing.T) {
	set := Settings{ShiftStarts: []int{6 * 60, 14 * 60, 22 * 60}}
	till := Template{Key: "till", Title: "Till", Role: AnyoneOnShift, Cadence: "daily at 15:00", Minutes: 10, Priority: "medium", DueMinutes: 60}
	plan := func(day, shift int) Crew {
		if day == 2 && shift == 1 {
			return Crew{Shift: shift} // Wednesday afternoon: nobody
		}
		return Crew{Shift: shift, Jobs: map[string]int{"Cashier": 1}}
	}
	out, err := PlanDays(t.Context(), []Template{till}, set, plan, local(t, "2026-12-28 00:00"), 7, chicago, Assumptions{FreeShare: 0.5})
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != 21 {
		t.Fatalf("%d shifts, want 7 days of 3", len(out))
	}
	for _, l := range out {
		empty := l.Day == 2 && l.Shift == 1
		if got := len(l.Conflicts) > 0; got != empty {
			t.Errorf("day %d shift %d: conflicts %+v", l.Day, l.Shift, l.Conflicts)
		}
		if empty && (l.People != 0 || l.Conflicts[0].Why != "nobody is planned for this shift") {
			t.Errorf("an empty shift reads %+v", l)
		}
		if want := local(t, "2026-12-28 00:00").AddDate(0, 0, l.Day).Add(time.Duration(set.ShiftStarts[l.Shift]) * time.Minute); !l.Begin.Equal(want) {
			t.Errorf("day %d shift %d begins %s, want %s", l.Day, l.Shift, l.Begin, want)
		}
	}
}

// One person alone at night never gets work outside, in the kitchen or away
// from the counter from a suggestion, even where a night with two people
// would fit it (#1429).
func TestSuggestionsKeepOnePersonAtTheCounter(t *testing.T) {
	set := Settings{ShiftStarts: []int{6 * 60, 14 * 60, 22 * 60}}
	mop := Template{Key: "mop", Title: "Mop the back room", Role: AnyoneOnShift, Cadence: "weekly on tue at 10:00", Minutes: 30, Priority: "medium", DueMinutes: 60, Away: true}
	fry := Template{Key: "fry", Title: "Filter the fryer", Department: "kitchen", Role: AnyoneOnShift, Cadence: "weekly on tue at 10:00", Minutes: 30, Priority: "medium", DueMinutes: 60, People: 2}
	from, as := local(t, "2026-12-28 00:00"), Assumptions{FreeShare: 0.5}
	// One person by day, so neither fits there; two at night.
	plan := func(lonely int) CrewPlan {
		return func(day, shift int) Crew {
			n := 1
			if shift == 2 && day != lonely {
				n = 2
			}
			return Crew{Shift: shift, Jobs: map[string]int{"Cashier": n}}
		}
	}
	for _, x := range []Template{mop, fry} {
		_, moves, err := SuggestPlan(t.Context(), []Template{x}, set, plan(-1), from, 7, chicago, as)
		if err != nil || len(moves) != 1 {
			t.Fatalf("%s with two every night: %+v %v", x.Key, moves, err)
		}
		// One night of the week with one person: the night is out.
		_, moves, err = SuggestPlan(t.Context(), []Template{x}, set, plan(4), from, 7, chicago, as)
		if err != nil || len(moves) != 0 {
			t.Errorf("%s with one person on Friday night: %+v %v", x.Key, moves, err)
		}
		// The owner said one person works at night.
		alone := as
		alone.Alone = true
		_, moves, err = SuggestPlan(t.Context(), []Template{x}, set, plan(-1), from, 7, chicago, alone)
		if err != nil || len(moves) != 0 {
			t.Errorf("%s when the owner says one person: %+v %v", x.Key, moves, err)
		}
	}
	if !SentAway(mop, set, 2*60) || !SentAway(mop, set, 21*60+30) || SentAway(mop, set, 15*60) {
		t.Error("SentAway disagrees with the night")
	}
	till := mop
	till.Away = false
	if SentAway(till, set, 2*60) {
		t.Error("work at the counter is fine at night")
	}
}

// Only the time of day of recommended work moves (#1429).
func TestRetime(t *testing.T) {
	x := Template{Key: "k", Title: "T", Role: AnyoneOnShift, Cadence: "weekly on mon,thu at 10:00", Priority: "medium", DueMinutes: 60}
	if got, err := Retime(x, "weekly on thu, mon at 15:30"); err != nil || got != "every 1 weeks on mon,thu at 15:30" {
		t.Errorf("another time: %q %v", got, err)
	}
	for _, to := range []string{"weekly on mon at 15:00", "every 2 weeks on mon,thu at 15:00", "every 2 hours", "daily at kitchen close", "nonsense"} {
		if _, err := Retime(x, to); err == nil {
			t.Errorf("%s became %s", x.Cadence, to)
		}
	}
	law := x
	law.Basis, law.Source = BasisLaw, "a rule"
	if _, err := Retime(law, "weekly on mon,thu at 15:00"); err != ErrNotMovable {
		t.Errorf("a rule's time moved: %v", err)
	}
	for _, cad := range []string{"every 2 hours", "shift start", "daily at kitchen open", "on fire"} {
		y := x
		y.Cadence = cad
		if _, err := Retime(y, "daily at 15:00"); err == nil {
			t.Errorf("%s moved", cad)
		}
	}
}

// Planning 200 routines for four weeks takes under a second (#1429).
func TestPlanningIsQuick(t *testing.T) {
	if raceEnabled {
		t.Skip("timed without the race detector")
	}
	set := Settings{ShiftStarts: []int{6 * 60, 14 * 60, 22 * 60}}
	var list []Template
	for i := range 200 {
		cad := fmt.Sprintf("daily at %02d:%02d", i%24, (i*7)%60)
		switch i % 4 {
		case 1:
			cad = "every 2 hours"
		case 2:
			cad = fmt.Sprintf("weekly on mon,thu at %02d:00", i%24)
		}
		list = append(list, Template{Key: fmt.Sprint(i), Title: fmt.Sprint(i), Role: []string{AnyoneOnShift, "Cashier", "Shift lead"}[i%3],
			Cadence: cad, Minutes: 5 + i%20, Priority: "medium", DueMinutes: 60, Away: i%5 == 0})
	}
	crews := []Crew{{0, map[string]int{"Cashier": 2, "Shift lead": 1}}, {1, map[string]int{"Cashier": 2, "Shift lead": 1}}, {2, map[string]int{"Cashier": 2}}}
	start := time.Now()
	loads, err := Workload(t.Context(), list, set, crews, local(t, "2026-12-28 00:00"), 28, chicago, Assumptions{FreeShare: 0.4})
	if took := time.Since(start); err != nil || took > time.Second {
		t.Errorf("%v after %s", err, took)
	}
	if len(loads) != 3 || loads[0].Rounds == 0 {
		t.Errorf("planned nothing: %+v", loads)
	}
}
