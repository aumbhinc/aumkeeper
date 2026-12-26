package routines

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

var everything = func() []string {
	var out []string
	for k := range Features {
		out = append(out, k)
	}
	return out
}()

func find(t *testing.T, list []Template, key string) Template {
	t.Helper()
	i := slices.IndexFunc(list, func(x Template) bool { return x.Key == key })
	if i < 0 {
		t.Fatalf("no %s", key)
	}
	return list[i]
}

func TestEveryRoutineIsPlannedAndLabelled(t *testing.T) {
	_, list, err := Load("gas-station-kitchen-24h")
	if err != nil {
		t.Fatal(err)
	}
	for _, x := range list {
		c := cadence(t, x.Cadence)
		if c.Unit != OnEvent && x.Minutes == 0 {
			t.Errorf("%s has no estimate of time", x.Key)
		}
		// What a rule asks for is never offered switched off, unless it
		// applies only to some stores and says so.
		if x.Off && x.Required() && x.Confirm == "" {
			t.Errorf("%s is required, off, and does not say when to turn it on", x.Key)
		}
		if c.Unit == OnEvent && x.Priority == "critical" && !x.Required() {
			t.Errorf("%s is an emergency an owner could drop as advice", x.Key)
		}
	}
	// An emergency never sends anyone back for a photo, and people come first.
	for _, key := range []string{"fire", "gas-smell", "incident", "fuel-spill", "hazard", "equipment-failure", "power-outage", "no-water", "illness"} {
		x := find(t, list, key)
		for _, p := range x.Proof {
			if p.Kind == ProofPhoto {
				t.Errorf("%s asks for a photo", key)
			}
		}
	}
	for key, first := range map[string]string{"fire": "everyone out", "gas-smell": "Leave now", "incident": "get away", "fuel-spill": "Move people away", "illness": "911", "hazard": "danger"} {
		if got := find(t, list, key).Steps[0]; !strings.Contains(got, first) {
			t.Errorf("%s starts with %q", key, got)
		}
	}
}

func TestForSite(t *testing.T) {
	base, err := ForSite("gas-station-kitchen-24h", Site{Has: everything})
	if err != nil {
		t.Fatal(err)
	}
	if len(base.Ask) == 0 {
		t.Error("a site with no state is not told its rules are missing")
	}
	for key := range must(jurisdictions()) {
		site := Site{Has: everything, Jurisdictions: []string{"us-la"}}
		if key != "us-la" {
			site.Jurisdictions = append(site.Jurisdictions, key)
		}
		p, err := ForSite("gas-station-kitchen-24h", site)
		if err != nil {
			t.Fatalf("%s: %v", key, err)
		}
		for _, x := range base.Routines { // a jurisdiction removes nothing
			find(t, p.Routines, x.Key)
		}
		for _, x := range p.Routines {
			if x.Basis == BasisLaw && x.Source == "" {
				t.Errorf("%s: %s names no rule", key, x.Key)
			}
		}
		if len(p.Ask) == 0 {
			t.Errorf("%s claims nothing is left to check", key)
		}
	}
	// Every change must still name a library routine.
	_, lib, _ := Load("gas-station-kitchen-24h")
	added := map[string]bool{}
	for _, j := range must(jurisdictions()) {
		for _, a := range j.Add {
			added[a.Key] = true
		}
	}
	for key, j := range must(jurisdictions()) {
		for _, c := range j.Change {
			if !added[c.Key] && !slices.ContainsFunc(lib, func(x Template) bool { return x.Key == c.Key }) {
				t.Errorf("%s changes %s, which does not exist", key, c.Key)
			}
		}
	}

	la, _ := ForSite("gas-station-kitchen-24h", Site{Has: everything, Jurisdictions: []string{"us-la"}})
	if x := find(t, la.Routines, "kitchen-temps"); x.Basis != BasisLaw || !strings.Contains(x.Source, "LAC 51") {
		t.Errorf("Louisiana food temperatures: %s, %s", x.Basis, x.Source)
	}
	if x := find(t, base.Routines, "kitchen-temps"); x.Basis != BasisStandard {
		t.Error("the shared library was changed, or calls the model Food Code law everywhere")
	}
	// No alcohol or tanks, no routines for them.
	small, _ := ForSite("gas-station-kitchen-24h", Site{Has: []string{"kitchen", "fryer"}, Jurisdictions: []string{"us-la", "us-la-bossier-city"}})
	for _, x := range small.Routines {
		if x.Key == "alcohol-hours" || x.Key == "ust-30-day" || x.Key == "la-server-permits" {
			t.Errorf("%s at a site without it", x.Key)
		}
	}
	if _, err := ForSite("restaurant", Site{Jurisdictions: []string{"us-la-bossier-city"}}); err == nil {
		t.Error("a city without its state")
	}
	if p, err := ForSite("restaurant", Site{Jurisdictions: []string{"us-tx"}}); err != nil || !strings.Contains(strings.Join(p.Ask, " "), "us-tx") {
		t.Errorf("an unknown state should be said, not hidden: %v %v", p.Ask, err)
	}
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

func TestARuleCannotLoosen(t *testing.T) {
	x := Template{Key: "x", Title: "X", Category: "store", Department: "store", Role: "Cashier", Priority: "high", Cadence: "every 2 hours", Steps: []string{"a"}}
	if _, err := (RuleChange{Cadence: "every 4 hours"}).apply(x, false); err == nil {
		t.Error("made rarer")
	}
	if _, err := (RuleChange{DueMinutes: 200}).apply(x, false); err == nil {
		t.Error("made slower")
	}
	y, err := (RuleChange{Cadence: "every 1 hours", AddSteps: []string{"b"}}).apply(x, false)
	if err != nil || y.Cadence != "every 1 hours" || len(y.Steps) != 2 || len(x.Steps) != 1 {
		t.Errorf("%+v %v", y, err)
	}
}

func TestWorkload(t *testing.T) {
	set := Settings{ShiftStarts: []int{6 * 60, 14 * 60, 22 * 60}}
	r := func(key, cad, role string, mins int, edit func(*Template)) Template {
		x := Template{Key: key, Title: key, Role: role, Cadence: cad, Minutes: mins, Priority: "medium", DueMinutes: 60}
		if edit != nil {
			edit(&x)
		}
		return x
	}
	crews := func(night map[string]int) []Crew {
		return []Crew{{0, map[string]int{"Cashier": 1, "Shift lead": 1}}, {1, map[string]int{"Cashier": 1, "Shift lead": 1}}, {2, night}}
	}
	run := func(list []Template, night map[string]int) []ShiftLoad {
		t.Helper()
		out, err := Workload(t.Context(), list, set, crews(night), local(t, "2026-12-21 00:00"), 7, chicago, Assumptions{FreeShare: 0.5})
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	why := func(l ShiftLoad) string {
		var s []string
		for _, c := range l.Conflicts {
			s = append(s, c.Key+": "+c.Why)
		}
		return strings.Join(s, "; ")
	}

	out := run([]Template{r("till", "every 1 hours", "Cashier", 10, nil), r("event", "on fire", "Cashier", 10, nil)}, map[string]int{"Cashier": 1})
	for i, l := range out {
		if l.Rounds != 8 || l.Minutes != 80 || len(l.Conflicts) != 0 {
			t.Errorf("shift %d: %d rounds, %d minutes, %s", i, l.Rounds, l.Minutes, why(l))
		}
	}
	if out[2].Capacity != 240 {
		t.Errorf("night capacity %d, want half of one person's 8 hours", out[2].Capacity)
	}
	// One person cannot leave the counter; with two, one stays.
	mop := []Template{r("mop", "daily at 02:00", AnyoneOnShift, 35, func(x *Template) { x.Away = true })}
	if got := why(run(mop, map[string]int{"Cashier": 1})[2]); !strings.Contains(got, "only person away") {
		t.Errorf("alone: %q", got)
	}
	if got := why(run(mop, map[string]int{"Cashier": 2})[2]); got != "" {
		t.Errorf("two people: %q", got)
	}
	two := append(slices.Clone(mop), r("bins", "daily at 02:00", AnyoneOnShift, 35, func(x *Template) { x.Away = true }))
	if got := why(run(two, map[string]int{"Cashier": 2})[2]); !strings.Contains(got, "no one free") {
		t.Errorf("both away in the same hour: %q", got)
	}
	if got := why(run([]Template{r("safe", "daily at 03:00", "Cashier", 5, func(x *Template) { x.People = 2 })}, map[string]int{"Cashier": 1})[2]); !strings.Contains(got, "needs 2 people") {
		t.Errorf("two-person job alone: %q", got)
	}
	if got := why(run([]Template{r("cook", "daily at 03:00", "Manager", 5, nil)}, map[string]int{"Cashier": 1})[2]); !strings.Contains(got, "nobody on this shift") {
		t.Errorf("nobody qualified: %q", got)
	}

	// Suggest moves what may move, and leaves what a rule asks for.
	law := r("rule", "daily at 02:00", AnyoneOnShift, 20, func(x *Template) { x.Away, x.Basis, x.Source = true, BasisLaw, "a rule" })
	list, moves, err := Suggest(t.Context(), append(slices.Clone(mop), law), set, crews(map[string]int{"Cashier": 1}), local(t, "2026-12-21 00:00"), chicago, Assumptions{FreeShare: 0.5})
	if err != nil || len(moves) != 1 || moves[0].Key != "mop" || find(t, list, "rule").Cadence != "daily at 02:00" {
		t.Fatalf("moves %+v %v", moves, err)
	}
	if got := why(run(list[:1], map[string]int{"Cashier": 1})[2]); got != "" {
		t.Errorf("the suggested time does not work: %q", got)
	}
	if _, err := Workload(t.Context(), mop, Settings{}, nil, time.Now(), 1, chicago, Assumptions{FreeShare: 0.5}); err != ErrNoShifts {
		t.Errorf("no shifts: %v", err)
	}
}

// Defects the second independent review proved in the planner and the rules.
func TestPlannerReview(t *testing.T) {
	set := Settings{ShiftStarts: []int{6 * 60, 14 * 60, 22 * 60}}
	one := func(at, due string, mins int, away bool) Template {
		d, err := time.ParseDuration(due)
		if err != nil {
			t.Fatal(err)
		}
		return Template{Key: at + due, Title: at, Category: "store", Department: "management", Role: AnyoneOnShift, Priority: "medium",
			Cadence: at, DueMinutes: int(d.Minutes()), Steps: []string{"x"}, Minutes: mins, Away: away}
	}
	crew := func(night int) (out []Crew) {
		for i := range 3 {
			n := 1
			if i == 2 {
				n = night
			}
			out = append(out, Crew{Shift: i, Jobs: map[string]int{"Cashier": n}})
		}
		return out
	}
	conflicts := func(crews []Crew, list ...Template) (n int) {
		out, err := Workload(t.Context(), list, set, crews, local(t, "2026-12-21 00:00"), 3, chicago, Assumptions{FreeShare: 0.5})
		if err != nil {
			t.Fatal(err)
		}
		for _, l := range out {
			n += len(l.Conflicts)
		}
		return n
	}
	if conflicts(crew(1), one("daily at 06:00", "24h", 20*60, false)) == 0 {
		t.Error("a 20-hour job fits nobody's shift, and nothing was said")
	}
	if n := conflicts(crew(1), one("daily at 13:20", "20m", 20, false), one("daily at 06:00", "8h", 30, false)); n != 0 {
		t.Errorf("%d conflicts, with the whole morning free", n)
	}
	two := crew(1)
	two[1].Jobs["Cashier"] = 2
	if n := conflicts(two, one("daily at 07:00", "24h", 30, true)); n != 0 {
		t.Errorf("%d conflicts, though the next shift has two people", n)
	}

	// A plan of many rows stops when time is up, with what it has.
	var many []Template
	for i := range 300 {
		x := one(fmt.Sprintf("daily at %02d:%02d", i%24, i%60), "1h", 30, true)
		x.Key = fmt.Sprint(i)
		many = append(many, x)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	from := time.Now()
	if _, _, err := Suggest(ctx, many, set, crew(1), local(t, "2026-12-21 00:00"), chicago, Assumptions{FreeShare: 0.5}); err != nil || time.Since(from) > 5*time.Second {
		t.Errorf("%v after %s", err, time.Since(from))
	}

	keys := func(has ...string) map[string]Template {
		p, err := ForSite("gas-station-kitchen-24h", Site{Jurisdictions: []string{"us-la", "us-la-bossier-city"}, Has: has})
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]Template{}
		for _, x := range p.Routines {
			out[x.Key] = x
		}
		return out
	}
	beer := keys("fuel", "alcohol")
	for _, k := range []string{"age-check", "la-server-permits", "alcohol-hours"} {
		if _, ok := beer[k]; !ok {
			t.Errorf("a store with beer and no tobacco lacks %s", k)
		}
	}
	for k, x := range beer {
		if x.Department == "kitchen" && !strings.HasPrefix(x.Cadence, "on ") {
			t.Errorf("a store with no kitchen has %s", k)
		}
	}
	if _, ok := keys("kitchen")["chicken-cook"]; !ok {
		t.Error("a kitchen with no fryer has no cooking check")
	}
	if x := beer["alcohol-hours"]; x.Cadence != "daily at 01:45" || x.Due() != 15*time.Minute {
		t.Errorf("alcohol is locked up by %s + %s, sales stop at 2:00", x.Cadence, x.Due())
	}
	if s := strings.Join(beer["fuel-spill"].Steps, " "); !strings.Contains(s, "One hour at most") {
		t.Error("the Louisiana spill step is missing")
	}

	base := Template{Key: "k", Title: "T", Category: "store", Department: "store", Role: AnyoneOnShift, Priority: "high", Cadence: "every 2 hours", Steps: []string{"a", "b"}, Basis: BasisLaw, Source: "s"}
	for _, c := range []RuleChange{{Cadence: "every 2 hours kitchen"}, {Basis: BasisAdvice}, {Cadence: "on low_stock"}, {DueMinutes: 5000}} {
		if _, err := c.apply(base, false); err == nil {
			t.Errorf("a place loosened a rule: %+v", c)
		}
	}
	if _, err := (RuleChange{Cadence: "every hour", AddSteps: []string{"c"}}).apply(base, false); err != nil {
		t.Errorf("a place could not tighten: %v", err)
	}
}

// One person alone and two people get different nights. Neither gets less
// of what a rule or safety asks for.
func TestNightCrews(t *testing.T) {
	set := Settings{ShiftStarts: []int{6 * 60, 14 * 60, 22 * 60}, Kitchen: &Window{From: 6 * 60, To: 22 * 60}}
	for _, pkg := range Packages {
		for _, place := range [][]string{nil, {"us-la"}, {"us-la", "us-la-bossier-city"}, {"us-la", "us-la-bossier-parish"}} {
			plan := func(night string) map[string]Template {
				p, err := ForSite(pkg.Key, Site{Jurisdictions: place, Has: append(slices.Clone(everything), night)})
				if err != nil {
					t.Fatalf("%s %v %s: %v", pkg.Key, place, night, err)
				}
				out := map[string]Template{}
				for _, x := range p.Routines {
					if _, twice := out[x.Key]; twice {
						t.Errorf("%s twice", x.Key)
					}
					out[x.Key] = x
				}
				return out
			}
			base := plan("") // before anyone has said
			for _, night := range []string{NightOne, NightTwo} {
				got := plan(night)
				for k, x := range base {
					y, ok := got[k]
					if !ok {
						t.Errorf("%s: %s is gone", night, k)
					} else if why := Loosens(x, y); x.Required() && why != "" {
						t.Errorf("%s: %s %s", night, k, why)
					}
				}
			}
			alone := plan(NightOne)
			sendsAway := func(list []Template, what string) {
				t.Helper()
				for _, x := range list {
					c, err := ParseCadence(x.Cadence)
					if err != nil {
						t.Fatal(err)
					}
					if !x.Away || x.Role == "Owner" || c.Unit == OnEvent {
						continue
					}
					from := local(t, "2026-12-01 00:00")
					for _, at := range c.Next(from, 200, chicago, set) {
						// Nor may an afternoon job still be waiting when only the
						// clerk is left. What has days to be done says "daytime only".
						day := at.In(chicago)
						h, late := day.Hour(), x.Due() < 12*time.Hour && at.Add(x.Due()).After(time.Date(day.Year(), day.Month(), day.Day(), 22, 0, 0, 0, chicago))
						if (h >= 22 || h < 6 || late) && at.Before(from.AddDate(0, 3, 0)) {
							t.Errorf("alone at night, %s %s sends the clerk away at %s", what, x.Key, at.In(chicago).Format("15:04"))
							break
						}
					}
				}
			}
			var list []Template
			for _, x := range alone {
				list = append(list, x)
			}
			slices.SortFunc(list, func(a, b Template) int { return strings.Compare(a.Key, b.Key) })
			sendsAway(list, "the set")
			// Nor do the times suggested for it, when the day is too thin
			// for the work and the night has one person (#1429).
			thin := []Crew{{0, map[string]int{"Cashier": 1}}, {1, map[string]int{"Cashier": 1}}, {2, map[string]int{"Cashier": 1}}}
			if len(place) > 0 || pkg.Key != "gas-station-kitchen-24h" {
				continue // the most work, once: suggesting takes a while
			}
			moved, moves, err := Suggest(t.Context(), list, set, thin, local(t, "2026-12-21 00:00"), chicago, Assumptions{FreeShare: 0.2})
			if err != nil {
				t.Fatal(err)
			}
			if len(moves) == 0 {
				t.Error("nothing was suggested, so nothing was checked")
			}
			sendsAway(moved, "a suggestion")
			if _, ok := alone["night-check-in"]; pkg.Key != "restaurant" && !ok {
				t.Error("nobody checks on a clerk who is alone")
			}
		}
	}

	// First aid comes before any phone call to an agency.
	la, err := ForSite("gas-station-24h", Site{Jurisdictions: []string{"us-la"}, Has: []string{"fuel", NightTwo}})
	if err != nil {
		t.Fatal(err)
	}
	spill := find(t, la.Routines, "fuel-spill").Steps
	if e, c := slices.IndexFunc(spill, func(x string) bool { return strings.HasPrefix(x, "Fuel in the eyes") }), slices.IndexFunc(spill, func(x string) bool { return strings.Contains(x, "hazmat line") }); e < 0 || c < e {
		t.Errorf("the spill steps call the state before rinsing eyes: %q", spill)
	}

	// The check that guards approval agrees with the plans.
	for _, night := range []string{NightOne, NightTwo} {
		p, err := ForSite("gas-station-kitchen-24h", Site{Has: append(slices.Clone(everything), night)})
		if err != nil {
			t.Fatal(err)
		}
		if bad := Alone(p.Routines, set, chicago); (len(bad) == 0) != (night == NightOne) {
			t.Errorf("%s: %v", night, bad)
		}
	}
	for _, k := range []struct {
		w  Window
		ok bool
	}{{Window{0, 0}, false}, {Window{360, 1320}, true}, {Window{600, 1380}, true}, {Window{600, 120}, false}, {Window{1200, 300}, false}, {Window{300, 1320}, false}} {
		if bad := Alone(nil, Settings{ShiftStarts: set.ShiftStarts, Kitchen: &k.w}, chicago); (len(bad) == 0) != k.ok {
			t.Errorf("kitchen %v with one person at night: %v", k.w, bad)
		}
	}
	// The night is the shift that covers 3 in the morning, whatever the times.
	mop := Template{Key: "mop", Title: "Mop", Role: AnyoneOnShift, Away: true, DueMinutes: 60}
	for _, starts := range [][]int{{360, 840, 1320}, {0, 480, 960}, {60, 540, 1020}, {360, 1080}, {420, 900, 1380}, {480}} {
		for at, bad := range map[string]bool{"daily at 02:00": true, "daily at 14:30": false} {
			mop.Cadence = at
			if got := Alone([]Template{mop}, Settings{ShiftStarts: starts}, chicago); (len(got) > 0) != bad {
				t.Errorf("shifts %v, mop %s: %v", starts, at, got)
			}
		}
	}
	closed, err := ForSite("gas-station-kitchen-24h", Site{Jurisdictions: []string{"us-la", "us-la-bossier-city"}, Has: append(slices.Clone(everything), NightClosed)})
	if err != nil {
		t.Fatal(err)
	}
	for _, x := range closed.Routines {
		c, _ := ParseCadence(x.Cadence)
		if x.Off || c.Unit == OnEvent || c.Unit == ShiftStart || c.Unit == ShiftEnd || c.AtKitchen != "" || x.Role == "Owner" {
			continue
		}
		for _, at := range c.Next(local(t, "2027-01-04 00:00"), 60, chicago, set) {
			if h := at.In(chicago).Hour(); h >= 22 || h < 6 {
				t.Errorf("closed at night, yet %s comes at %s", x.Key, at.In(chicago).Format("15:04"))
				break
			}
		}
	}

	// The plan for one fits one, apart from the kitchen, which a cook closes.
	crews := []Crew{{0, map[string]int{"Cashier": 1, "Shift lead": 1, "Kitchen": 1, "Manager": 1}}, {1, map[string]int{"Cashier": 1, "Shift lead": 1, "Kitchen": 1}}, {2, map[string]int{"Cashier": 1}}}
	p, err := ForSite("gas-station-kitchen-24h", Site{Jurisdictions: []string{"us-la", "us-la-bossier-city"}, Has: append(slices.Clone(everything), NightOne)})
	if err != nil {
		t.Fatal(err)
	}
	list := slices.DeleteFunc(slices.Clone(p.Routines), func(x Template) bool { return strings.Contains(x.Cadence, "at kitchen close") })
	loads, err := Workload(t.Context(), list, set, crews, local(t, "2026-12-21 00:00"), 28, chicago, Assumptions{FreeShare: 0.4})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range loads[2].Conflicts {
		t.Errorf("one person at night can't do %s at %s: %s", c.Key, c.At.In(chicago), c.Why)
	}
}

// The night follows the shift times, and check-ins leave no part of it out.
func TestNightFollowsTheShifts(t *testing.T) {
	in := func(cadence string, shifts ...int) []string {
		x := Template{Key: CheckIn, Title: "Check in", Role: AnyoneOnShift, Cadence: cadence, DueMinutes: 15}
		return Alone([]Template{x}, Settings{ShiftStarts: shifts}, chicago)
	}
	for _, shifts := range [][]int{{360, 840, 1320}, {420, 1140}, {0, 480, 960}, {480}, {300, 1380}} {
		if bad := in("every 2 hours night", shifts...); len(bad) != 0 {
			t.Errorf("shifts %v: %v", shifts, bad)
		}
		night := Settings{ShiftStarts: shifts}.NightShift()
		c := cadence(t, "daily at 30 minutes before night")
		at := c.Next(local(t, "2026-12-01 00:00"), 1, chicago, Settings{ShiftStarts: shifts})[0].In(chicago)
		if got := at.Hour()*60 + at.Minute(); got != (night.From+24*60-30)%(24*60) {
			t.Errorf("shifts %v: the night is set up at %s", shifts, at.Format("15:04"))
		}
	}
	for cad, ok := range map[string]bool{"every 2 hours 23:00-06:00": false, "every 2 hours 19:00-07:00": true, "every 1 hours": true, "every 12 hours 20:00-22:00": false, "daily at 02:00": false, "every 1 hours 19:00-05:00": false} {
		if bad := in(cad, 420, 1140); (len(bad) == 0) != ok {
			t.Errorf("%s for 19:00 to 07:00: %v", cad, bad)
		}
	}
	for _, s := range []string{"every 2 hours night", "every 1 days at 30 minutes before night"} {
		if c := cadence(t, s); c.String() != s || c.Missing(Settings{}) != ErrNoShifts {
			t.Errorf("%q became %q", s, c)
		}
	}
	// A kitchen open all through the night is named even when it closes
	// after the night does.
	if len(Alone(nil, Settings{ShiftStarts: []int{360, 840, 1320}, Kitchen: &Window{From: 20 * 60, To: 7 * 60}}, chicago)) == 0 {
		t.Error("a kitchen open from 20:00 to 07:00 was missed")
	}
}

func TestEmergenciesAreReal(t *testing.T) {
	for _, e := range Emergencies {
		if !slices.Contains(Events, e) {
			t.Errorf("%s can't be reported", e)
		}
	}
	for _, e := range []string{"delivery", "cold_delivery", "fuel_delivery", "equipment_failure", "low_stock", "customer_complaint", "inspection_visit"} {
		if slices.Contains(Emergencies, e) {
			t.Errorf("%s is not an emergency", e)
		}
	}
}

// The kitchen may close just as the clerk who is alone takes over.
func TestHandoverSaysTheFryersAreOff(t *testing.T) {
	setup := func(has ...string) []string {
		p, err := ForSite("gas-station-kitchen-24h", Site{Has: append(has, NightOne)})
		if err != nil {
			t.Fatal(err)
		}
		return find(t, p.Routines, "night-setup").Steps
	}
	for _, has := range []string{"kitchen", "fryer"} {
		if s := setup(has); !slices.Contains(s, "Fryers and gas are off, or a cook stays") || s[0] != "Nobody leaves until the night clerk is here and ready" {
			t.Errorf("%s: %q", has, s)
		}
	}
	if s := setup("fuel"); slices.Contains(s, KitchenOff) {
		t.Error("a store that does not cook hears about fryers")
	}
}

// Louisiana's steps show there and nowhere else (#1435 review).
func TestLouisianaStepsStayInLouisiana(t *testing.T) {
	has := []string{"fuel", "tanks", "kitchen", "tobacco"}
	find := func(site Site) bool {
		plan, err := ForSite("gas-station-kitchen-24h", site)
		if err != nil {
			t.Fatal(err)
		}
		for _, x := range plan.Routines {
			for _, s := range x.Steps {
				if strings.Contains(s, "R.S. 47:818.62") {
					return true
				}
			}
		}
		return false
	}
	if !find(Site{Jurisdictions: []string{"us-la"}, Has: has}) {
		t.Error("a Louisiana store lacks the fuel tax sign")
	}
	if find(Site{Has: has}) {
		t.Error("a store elsewhere gets Louisiana's law")
	}
}
