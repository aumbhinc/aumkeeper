package routines

import (
	"cmp"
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
	t         Template
	at, due   time.Time
	mins      int
	people    int
	role      string
	remaining int
}

// Workload walks days of a plan and reports each shift's worst day. Rounds
// started by an event are not in it: nobody can plan a robbery.
//
// It is a planning estimate. It places each round with someone who may do
// it, earliest deadline first, in five-minute steps, and never has one
// person in two places. Work that takes a clerk away from the counter
// cannot be placed when nobody else is there.
func Workload(list []Template, set Settings, crews []Crew, from time.Time, days int, loc *time.Location, as Assumptions) ([]ShiftLoad, error) {
	if len(set.ShiftStarts) == 0 {
		return nil, ErrNoShifts
	}
	if as.FreeShare <= 0 || as.FreeShare > 1 {
		return nil, fmt.Errorf("free share %g is not between 0 and 1", as.FreeShare)
	}
	worst := make([]*ShiftLoad, len(set.ShiftStarts))
	start := time.Date(from.Year(), from.Month(), from.Day(), 0, 0, 0, 0, time.UTC)
	for d := range days {
		day := start.AddDate(0, 0, d)
		for i, m := range set.ShiftStarts {
			at := func(d time.Time, min int) time.Time {
				return time.Date(d.Year(), d.Month(), d.Day(), min/60, min%60, 0, 0, loc)
			}
			begin, end := at(day, m), at(day.AddDate(0, 0, 1), set.ShiftStarts[0])
			if i+1 < len(set.ShiftStarts) {
				end = at(day, set.ShiftStarts[i+1])
			}
			jobs, err := due(list, set, begin, end, loc)
			if err != nil {
				return nil, err
			}
			var crew Crew
			for _, c := range crews {
				if c.Shift == i {
					crew = c
				}
			}
			l := place(jobs, crew, begin, end, as)
			l.Shift = i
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
func due(list []Template, set Settings, from, to time.Time, loc *time.Location) ([]job, error) {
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
		for at := from.Add(-time.Second); ; {
			next := c.Next(at, 1, loc, set)
			if len(next) == 0 || !next[0].Before(to) {
				break
			}
			at = next[0]
			out = append(out, job{t: t, at: at, due: at.Add(t.Due()), mins: max(t.Minutes, 1), people: max(t.People, 1), role: t.Role, remaining: max(t.Minutes, 1)})
		}
	}
	slices.SortStableFunc(out, func(a, b job) int {
		return cmp.Or(a.due.Compare(b.due), cmp.Compare(rank(b.t), rank(a.t)))
	})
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

func place(jobs []job, crew Crew, begin, end time.Time, as Assumptions) ShiftLoad {
	l := ShiftLoad{People: crew.People(), ByRole: map[string]int{}}
	length := end.Sub(begin)
	l.Capacity = int(float64(l.People) * length.Minutes() * as.FreeShare)
	required := 0
	for _, j := range jobs {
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

	// Everyone starts free. A person's time is booked in steps.
	var roles []string
	for role, n := range crew.Jobs {
		for range n {
			roles = append(roles, role)
		}
	}
	slices.Sort(roles)
	busy := make([]time.Time, len(roles)) // free again at
	away := make([]time.Time, len(roles)) // back at the counter at
	conflict := func(j job, why string) {
		l.Conflicts = append(l.Conflicts, Conflict{Key: j.t.Key, Title: j.t.Title, At: j.at, Why: why, Required: j.t.Required()})
	}
	for _, j := range jobs {
		var may []int
		for i, r := range roles {
			if can(r, j.role, roles) {
				may = append(may, i)
			}
		}
		if len(roles) < j.people {
			conflict(j, fmt.Sprintf("needs %d people and %d work this shift", j.people, len(roles)))
			continue
		}
		if len(may) == 0 {
			conflict(j, "nobody on this shift has the job "+j.role)
			continue
		}
		if j.t.Away && len(roles) == 1 {
			conflict(j, "takes the only person away from the counter")
			continue
		}
		// A helper need not hold the job, so any second person will do.
		pool := may
		if j.people > 1 {
			pool = nil
			for i := range roles {
				pool = append(pool, i)
			}
		}
		need := time.Duration(j.mins) * time.Minute
		if !j.t.focused() {
			need = time.Duration(float64(j.mins)/as.FreeShare) * time.Minute
		}
		// Work that may wait for the next shift is judged against its own
		// deadline, and staff leave when the shift ends.
		last := j.due
		if last.After(end) {
			last = end
		}
		placed := false
		for at := j.at; !at.Add(need).After(last); at = at.Add(step) {
			var free []int
			for _, i := range pool {
				if !busy[i].After(at) {
					free = append(free, i)
				}
			}
			if len(free) < j.people || !slices.ContainsFunc(free, func(i int) bool { return slices.Contains(may, i) }) {
				continue
			}
			slices.SortFunc(free, func(a, b int) int { // someone with the job first
				return cmp.Or(cmp.Compare(btoi(!slices.Contains(may, a)), btoi(!slices.Contains(may, b))), busy[a].Compare(busy[b]))
			})
			free = free[:j.people]
			if j.t.Away {
				here := 0
				for i := range roles {
					if !slices.Contains(free, i) && !away[i].After(at) {
						here++
					}
				}
				if here == 0 {
					continue // somebody stays with the customers
				}
			}
			for _, i := range free {
				busy[i] = at.Add(need)
				if j.t.Away {
					away[i] = busy[i]
				}
			}
			placed = true
			break
		}
		if !placed {
			if j.due.After(end) {
				continue // the next shift still has time for it
			}
			conflict(j, "no one free before it is due")
		}
	}
	slices.SortStableFunc(l.Conflicts, func(a, b Conflict) int { return a.At.Compare(b.At) })
	return l
}

// focused is work with no customers in between: away from the counter, in
// the office, or before the kitchen opens and after it closes.
func (t Template) focused() bool {
	return t.Away || t.Department == "management" || strings.Contains(t.Cadence, "at kitchen")
}

func btoi(b bool) int {
	if b {
		return 1
	}
	return 0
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

// Move is a better time for a routine that does not fit.
type Move struct {
	Key, Title, From, To string
}

// Suggest finds quieter times for daily, weekly and monthly routines that
// cannot be done when planned. It never moves what a rule or standard asks
// for, and never makes anything rarer. It changes nothing: the owner does.
func Suggest(list []Template, set Settings, crews []Crew, from time.Time, loc *time.Location, as Assumptions) ([]Template, []Move, error) {
	list = slices.Clone(list)
	// score is the number of conflicts, what is in conflict, and how loaded
	// each shift is.
	score := func() (int, map[string]bool, []ShiftLoad, error) {
		loads, err := Workload(list, set, crews, from, 7, loc, as)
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
		if !bad[t.Key] || t.Required() || c.AtKitchen != "" || (c.Unit != Days && c.Unit != Weeks && c.Unit != Months) {
			continue
		}
		was, pick, quiet := t.Cadence, "", 0.0
		for h := range 24 {
			c.At = h * 60
			list[i].Cadence = c.String()
			n, now, loads, err := score()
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
		if _, bad, _, err = score(); err != nil {
			return nil, nil, err
		}
	}
	return list, moves, nil
}
