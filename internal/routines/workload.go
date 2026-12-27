package routines

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

// Crew is who works a shift: how many hold each job. A job is matched as
// rounds are: "Cashier" covers a round for Cashier.
type Crew struct {
	Shift int // index into Settings.ShiftStarts
	Jobs  map[string]int
}

// People is how many work the shift.
func (c Crew) People() int {
	n := 0
	for _, v := range c.Jobs {
		n += v
	}
	return n
}

// Assumptions are the owner's, shown beside every result.
type Assumptions struct {
	// FreeShare is the part of a shift a person can spend on rounds, after
	// customers, cooking and breaks. Work done between customers takes
	// longer by the same measure; work away from them does not.
	FreeShare float64
	// Alone is set when the owner said one person works at night. A plan
	// with one person on a night counts as alone too.
	Alone bool
}

// ShiftLoad is one shift's work on the busiest day of the period.
type ShiftLoad struct {
	Shift         int
	People        int
	Rounds        int
	Minutes       int            // work, counting a two-person job twice
	RequiredShare float64        // of Minutes, work a rule or standard asks for
	ByRole        map[string]int // minutes
	Capacity      int            // People × shift length × FreeShare
	Passed        int            // rounds left for the next shift, still in time
	Conflicts     []Conflict
}

// Load is Minutes as a share of Capacity.
func (l ShiftLoad) Load() float64 {
	if l.Capacity == 0 {
		return 0
	}
	return float64(l.Minutes) / float64(l.Capacity)
}

// Conflict is something the crew cannot do as planned.
type Conflict struct {
	Key, Title string
	At         time.Time
	Why        string
	Required   bool
}

type job struct {
	t       Template
	at, due time.Time
	mins    int
	people  int
	role    string
}

// Workload walks days of a plan and reports each shift's worst day. Rounds
// started by an event are not in it: nobody can plan a robbery.
//
// It is a planning estimate. It places each round with someone who may do
// it, earliest deadline first, in five-minute steps, and never has one
// person in two places. Work that takes a clerk away from the counter
// cannot be placed when nobody else is there. What a shift cannot do and
// is not due yet passes to the next one.
func Workload(ctx context.Context, list []Template, set Settings, crews []Crew, from time.Time, days int, loc *time.Location, as Assumptions) ([]ShiftLoad, error) {
	return walk(ctx, list, set, Same(crews), from, days, loc, as, times{}, nil)
}

// CrewPlan is who works shift on the day'th day of a plan, counted from 0.
type CrewPlan func(day, shift int) Crew

// Same is a plan with the same crews every day.
func Same(crews []Crew) CrewPlan {
	return func(_, shift int) Crew {
		for _, c := range crews {
			if c.Shift == shift {
				return c
			}
		}
		return Crew{Shift: shift}
	}
}

// DayLoad is one shift on one day of a plan.
type DayLoad struct {
	Day        int // counted from the plan's first
	Begin, End time.Time
	ShiftLoad
}

// PlanDays walks a plan whose crew can differ each day, such as a
// published schedule, and returns every shift of every day.
func PlanDays(ctx context.Context, list []Template, set Settings, plan CrewPlan, from time.Time, days int, loc *time.Location, as Assumptions) ([]DayLoad, error) {
	var out []DayLoad
	_, err := walk(ctx, list, set, plan, from, days, loc, as, times{}, func(d DayLoad) { out = append(out, d) })
	return out, err
}

// times remembers when each cadence comes round in a shift. Trying another
// time for one routine then does not work out all the others again.
type times map[timesKey][]time.Time

type timesKey struct {
	cadence string
	from    int64
}

func walk(ctx context.Context, list []Template, set Settings, plan CrewPlan, from time.Time, days int, loc *time.Location, as Assumptions, seen times, each func(DayLoad)) ([]ShiftLoad, error) {
	if len(set.ShiftStarts) == 0 {
		return nil, ErrNoShifts
	}
	if as.FreeShare <= 0 || as.FreeShare > 1 {
		return nil, fmt.Errorf("free share %g is not between 0 and 1", as.FreeShare)
	}
	worst := make([]*ShiftLoad, len(set.ShiftStarts))
	night := NightIndex(set)
	start := time.Date(from.Year(), from.Month(), from.Day(), 0, 0, 0, 0, time.UTC)
	var passed []job
	for d := range days {
		day := start.AddDate(0, 0, d)
		for i, m := range set.ShiftStarts {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			at := func(d time.Time, min int) time.Time {
				return time.Date(d.Year(), d.Month(), d.Day(), min/60, min%60, 0, 0, loc)
			}
			begin, end := at(day, m), at(day.AddDate(0, 0, 1), set.ShiftStarts[0])
			if i+1 < len(set.ShiftStarts) {
				end = at(day, set.ShiftStarts[i+1])
			}
			jobs, err := due(list, set, begin, end, loc, seen)
			if err != nil {
				return nil, err
			}
			crew := plan(d, i)
			// One person on the night shift never gets work outside, in the
			// kitchen or away from the counter.
			alone := i == night && (as.Alone || crew.People() == 1)
			var l ShiftLoad
			l, passed = place(append(passed, jobs...), crew, begin, end, as, alone)
			l.Shift = i
			if each != nil {
				each(DayLoad{Day: d, Begin: begin, End: end, ShiftLoad: l})
			}
			if w := worst[i]; w == nil || len(l.Conflicts) > len(w.Conflicts) || len(l.Conflicts) == len(w.Conflicts) && l.Minutes > w.Minutes {
				worst[i] = &l
			}
		}
	}
	out := make([]ShiftLoad, len(worst))
	for i, w := range worst {
		if w != nil {
			out[i] = *w
		}
	}
	return out, nil
}

// due lists the rounds that appear during [from, to).
func due(list []Template, set Settings, from, to time.Time, loc *time.Location, seen times) ([]job, error) {
	var out []job
	for _, t := range list {
		c, err := ParseCadence(t.Cadence)
		if err != nil {
			return nil, err
		}
		if t.Off || c.Unit == OnEvent || strings.EqualFold(t.Role, "Owner") {
			continue // an owner's work is not tied to a shift
		}
		if err := c.Missing(set); err != nil {
			return nil, err
		}
		key := timesKey{t.Cadence, from.Unix()}
		starts, ok := seen[key]
		if !ok {
			for at := from.Add(-time.Second); ; {
				next := c.Next(at, 1, loc, set)
				if len(next) == 0 || !next[0].Before(to) {
					break
				}
				at = next[0]
				starts = append(starts, at)
			}
			seen[key] = starts
		}
		for _, at := range starts {
			out = append(out, job{t: t, at: at, due: at.Add(t.Due()), mins: max(t.Minutes, 1), people: max(t.People, 1), role: t.Role})
		}
	}
	return out, nil
}

func rank(t Template) int {
	r := slices.Index(Priorities, t.Priority)
	if t.Required() {
		r += len(Priorities)
	}
	return r
}

const step = 5 * time.Minute

// span is time a person is booked for.
type span struct {
	from, to time.Time
	away     bool
}

func clash(list []span, from, to time.Time, awayOnly bool) bool {
	return slices.ContainsFunc(list, func(s span) bool {
		return (s.away || !awayOnly) && s.from.Before(to) && from.Before(s.to)
	})
}

// place books one shift. It returns the shift and what passes to the next.
func place(jobs []job, crew Crew, begin, end time.Time, as Assumptions, alone bool) (ShiftLoad, []job) {
	l := ShiftLoad{People: crew.People(), ByRole: map[string]int{}}
	l.Capacity = int(float64(l.People) * end.Sub(begin).Minutes() * as.FreeShare)
	slices.SortStableFunc(jobs, func(a, b job) int {
		return cmp.Or(a.due.Compare(b.due), cmp.Compare(rank(b.t), rank(a.t)))
	})
	required := 0
	for _, j := range jobs {
		if j.at.Before(begin) {
			continue // counted in the shift it came up in
		}
		l.Rounds++
		m := j.mins * j.people
		l.Minutes += m
		l.ByRole[j.role] += m
		if j.t.Required() {
			required += m
		}
	}
	if l.Minutes > 0 {
		l.RequiredShare = float64(required) / float64(l.Minutes)
	}

	var roles []string
	for role, n := range crew.Jobs {
		for range n {
			roles = append(roles, role)
		}
	}
	slices.Sort(roles)
	booked := make([][]span, len(roles))
	var passed []job
	for _, j := range jobs {
		why := book(j, roles, booked, begin, end, as, alone)
		switch {
		case why == "":
		case j.due.After(end):
			passed = append(passed, j)
		default:
			l.Conflicts = append(l.Conflicts, Conflict{Key: j.t.Key, Title: j.t.Title, At: j.at, Why: why, Required: j.t.Required()})
		}
	}
	l.Passed = len(passed)
	slices.SortStableFunc(l.Conflicts, func(a, b Conflict) int { return a.At.Compare(b.At) })
	return l, passed
}

// book finds people and a time for one round, or says why there is none.
func book(j job, roles []string, booked [][]span, begin, end time.Time, as Assumptions, alone bool) string {
	var may, pool []int
	for i, r := range roles {
		if can(r, j.role, roles) {
			may = append(may, i)
		}
	}
	switch {
	case len(roles) == 0:
		return "nobody is planned for this shift"
	case len(roles) < j.people:
		return fmt.Sprintf("needs %d people and %d work this shift", j.people, len(roles))
	case len(may) == 0:
		return "nobody on this shift has the job " + j.role
	case j.t.Away && len(roles) == 1:
		return "takes the only person away from the counter"
	case alone && j.t.lonely():
		return "is not safe for one person alone at night"
	}
	// Someone with the job first. A helper need not hold it.
	pool = may
	if j.people > 1 {
		for i := range roles {
			if !slices.Contains(may, i) {
				pool = append(slices.Clone(pool), i)
			}
		}
	}
	need := time.Duration(j.mins) * time.Minute
	if !j.t.focused() {
		need = time.Duration(float64(j.mins)/as.FreeShare) * time.Minute
	}
	from, last := j.at, j.due
	if from.Before(begin) {
		from = begin
	}
	if last.After(end) {
		last = end
	}
	for at := from; !at.Add(need).After(last); at = at.Add(step) {
		to := at.Add(need)
		var free []int
		for _, i := range pool {
			if len(free) < j.people && !clash(booked[i], at, to, false) {
				free = append(free, i)
			}
		}
		if len(free) < j.people || !slices.Contains(may, free[0]) {
			continue
		}
		if j.t.Away && !slices.ContainsFunc(indexes(len(roles)), func(i int) bool {
			return !slices.Contains(free, i) && !clash(booked[i], at, to, true)
		}) {
			continue // somebody stays with the customers
		}
		for _, i := range free {
			booked[i] = append(booked[i], span{at, to, j.t.Away})
		}
		return ""
	}
	return "no one free before it is due"
}

func indexes(n int) []int {
	out := make([]int, n)
	for i := range out {
		out[i] = i
	}
	return out
}

// focused is work with no customers in between: away from the counter, in
// the office, counting cash, or before the kitchen opens and after it closes.
func (t Template) focused() bool {
	return t.Away || t.Category == "cash" || t.Department == "management" || strings.Contains(t.Cadence, "at kitchen")
}

// can follows the rule rounds are shown by: the job, or anyone when the
// round is for anyone or nobody on the shift holds that job. A lead or
// manager may do any round.
func can(have, want string, crew []string) bool {
	covers := func(h string) bool { return strings.Contains(strings.ToLower(h), strings.ToLower(want)) }
	if covers(have) || strings.EqualFold(want, AnyoneOnShift) || strings.EqualFold(have, "Manager") {
		return true
	}
	if strings.EqualFold(want, "Manager") || strings.EqualFold(want, "Owner") {
		return false
	}
	return !slices.ContainsFunc(crew, covers)
}

// shiftAt is the shift a time of day falls in.
func shiftAt(starts []int, min int) int {
	at := len(starts) - 1
	for i, m := range starts {
		if min >= m {
			at = i
		}
	}
	return at
}

// SentAway reports whether t, done at minute at of the day, would send one
// person alone at night outside, into the kitchen or away from the counter.
func SentAway(t Template, set Settings, at int) bool {
	return t.lonely() && intoNight(set, at, t.Due())
}

// lonely is work that takes a person outside or away from the counter, or
// into the kitchen: what one person alone at night never gets. Work outside
// is marked Away; a forecourt round without it is one the library made safe
// for one person, such as checking the pumps by camera.
func (t Template) lonely() bool {
	return t.Away || t.Department == "kitchen" || t.Category == "kitchen"
}

// NightIndex is the shift that covers the night: see Settings.NightShift.
func NightIndex(set Settings) int {
	if len(set.ShiftStarts) == 0 {
		return -1
	}
	return shiftAt(set.ShiftStarts, set.NightShift().From)
}

// intoNight reports whether a round that comes up at minute m of the day,
// and may take until due, comes up in the night shift or is still waiting
// when it starts. What has half a day or more to be done waits for
// daylight, as Alone has it, unless it comes up in the night itself.
func intoNight(set Settings, m int, due time.Duration) bool {
	night := set.NightShift()
	untilNight := (night.From - m + 24*60) % (24 * 60)
	return inside(night, m) || due < 12*time.Hour && int(due.Minutes()) > untilNight
}

// Move is a better time for a routine that does not fit.
type Move struct {
	Key, Title, From, To string
}

// Suggest finds quieter times for daily, weekly and monthly routines that
// cannot be done when planned. It never moves what a rule or standard asks
// for, and never makes anything rarer. It changes nothing: the owner does.
// When ctx ends it returns what it found so far; ctx.Err says so.
func Suggest(ctx context.Context, list []Template, set Settings, crews []Crew, from time.Time, loc *time.Location, as Assumptions) ([]Template, []Move, error) {
	return SuggestPlan(ctx, list, set, Same(crews), from, 7, loc, as)
}

// SuggestPlan is Suggest for a plan whose crew can differ each day. When
// one person works a night of it alone, or as.Alone says so, nothing that
// sends them outside, into the kitchen or away from the counter is moved
// into that night (#1429).
func SuggestPlan(ctx context.Context, list []Template, set Settings, plan CrewPlan, from time.Time, days int, loc *time.Location, as Assumptions) ([]Template, []Move, error) {
	list = slices.Clone(list)
	seen := times{}
	alone := as.Alone
	if night := NightIndex(set); night >= 0 {
		for d := range days {
			alone = alone || plan(d, night).People() < 2
		}
	}
	// score is the number of conflicts, what is in conflict, and how loaded
	// each shift is.
	score := func() (int, map[string]bool, []ShiftLoad, error) {
		loads, err := walk(ctx, list, set, plan, from, days, loc, as, seen, nil)
		n, bad := 0, map[string]bool{}
		for _, l := range loads {
			for _, c := range l.Conflicts {
				n++
				bad[c.Key] = true
			}
		}
		return n, bad, loads, err
	}
	best, bad, _, err := score()
	if err != nil && ctx.Err() != nil {
		return list, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	var moves []Move
	for i := range list {
		t := list[i]
		c, err := ParseCadence(t.Cadence)
		if err != nil {
			return nil, nil, err
		}
		if !bad[t.Key] || t.Required() || c.AtKitchen != "" || c.BeforeNight != 0 || (c.Unit != Days && c.Unit != Weeks && c.Unit != Months) {
			continue
		}
		was, pick, quiet := t.Cadence, "", 0.0
		for h := range 24 {
			c.At = h * 60
			if alone && SentAway(t, set, c.At) {
				continue // never for one person alone at night
			}
			list[i].Cadence = c.String()
			n, now, loads, err := score()
			if err != nil && ctx.Err() != nil {
				list[i].Cadence = was
				return list, moves, nil
			}
			if err != nil {
				return nil, nil, err
			}
			// Fewer conflicts first, then the least loaded shift.
			load := loads[shiftAt(set.ShiftStarts, c.At)].Load()
			if !now[t.Key] && (n < best || n == best && pick != "" && load < quiet-0.001) {
				best, pick, quiet = n, list[i].Cadence, load
			}
		}
		if pick == "" {
			list[i].Cadence = was
			continue
		}
		list[i].Cadence = pick
		moves = append(moves, Move{Key: t.Key, Title: t.Title, From: was, To: pick})
		_, now, _, err := score()
		if err != nil && ctx.Err() != nil {
			return list, moves, nil
		}
		if err != nil {
			return nil, nil, err
		}
		bad = now
	}
	return list, moves, nil
}

// ErrNotMovable says a routine may not be moved for the owner: a rule or
// safety asks for its time, or it is not one that comes at a time of day.
var ErrNotMovable = errors.New("this routine's time may not be moved for you")

// Retime checks that to is t's cadence at another time of day and nothing
// else, as Suggest moves it, and returns it as saved. What a rule or safety
// asks for is never moved; the same days and how often stay, so nothing
// becomes rarer.
func Retime(t Template, to string) (string, error) {
	if t.Required() {
		return "", ErrNotMovable
	}
	was, err := ParseCadence(t.Cadence)
	if err != nil {
		return "", err
	}
	now, err := ParseCadence(to)
	if err != nil {
		return "", err
	}
	if was.AtKitchen != "" || was.BeforeNight != 0 || (was.Unit != Days && was.Unit != Weeks && was.Unit != Months) {
		return "", ErrNotMovable
	}
	same := now
	same.At = was.At
	if now.AtKitchen != "" || now.BeforeNight != 0 || same.String() != was.String() {
		return "", ErrNotMovable
	}
	return now.String(), nil
}
