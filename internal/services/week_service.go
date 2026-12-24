package services

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"time"

	"aumkeeper/internal/config"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/routines"
)

// Week is the owner's weekly report: seven full days, next to the four
// weeks before the routines started.
type Week struct {
	Started time.Time // zero: nothing is turned on
	Before  domain.ResultPeriod
	Week    domain.ResultPeriod
	// Compare is false until all seven days came after the start.
	Compare               bool
	LaborBefore, LaborNow domain.LaborCost
	Problems              domain.WeekProblems
}

// Week reads the last seven full days.
func (s *ResultsService) Week(ctx context.Context, acct domain.Account) (Week, error) {
	var out Week
	if err := manager(acct); err != nil {
		return out, err
	}
	ws, loc := acct.Workspace.ID, config.BusinessLocation(ctx, s.loc)
	today := config.BusinessDate(s.now(), loc)
	from, to := today.AddDate(0, 0, -7), today.AddDate(0, 0, -1)
	start, end := config.BusinessDayStart(from, loc), config.BusinessDayStart(today, loc)
	var err error
	if out.Week, err = s.period(ctx, ws, from, to, loc); err != nil {
		return out, err
	}
	if out.Problems, err = s.routines.WeekProblems(ctx, ws, start, end); err != nil {
		return out, err
	}
	if out.LaborNow, err = s.routines.LaborCost(ctx, ws, start, end); err != nil {
		return out, err
	}
	at, err := s.routines.RoutinesStarted(ctx, ws)
	if err != nil || at.IsZero() {
		return out, err
	}
	out.Started = config.BusinessDate(at, loc)
	if out.Compare = from.After(out.Started); !out.Compare {
		return out, nil
	}
	first := out.Started.AddDate(0, 0, -ResultDays)
	if out.Before, err = s.period(ctx, ws, first, out.Started.AddDate(0, 0, -1), loc); err != nil {
		return out, err
	}
	out.LaborBefore, err = s.routines.LaborCost(ctx, ws, config.BusinessDayStart(first, loc), config.BusinessDayStart(out.Started, loc))
	return out, err
}

// PlannedCrew is who the published schedule puts on each shift, on the day
// of the coming week with the fewest people on it.
type PlannedCrew struct {
	Found bool // the schedule has at least one published shift
	Crews []routines.Crew
	Days  []time.Time // the day each crew is from
}

// PlannedCrew reads the crew from the schedule. Somebody counts for a shift
// when they work at least half of it. jobs are the titles to sort people
// into; anyone who fits none counts as the first.
func (s *RoutineService) PlannedCrew(ctx context.Context, acct domain.Account, set routines.Settings, jobs []string) (PlannedCrew, error) {
	var out PlannedCrew
	if err := manager(acct); err != nil {
		return out, err
	}
	starts := set.ShiftStarts
	if len(starts) == 0 || len(jobs) == 0 {
		return out, nil
	}
	loc := config.BusinessLocation(ctx, s.loc)
	first := config.BusinessDate(s.now(), loc).AddDate(0, 0, 1)
	list, err := s.repo.Scheduled(ctx, acct.Workspace.ID, config.BusinessDayStart(first, loc), config.BusinessDayStart(first.AddDate(0, 0, 9), loc))
	if err != nil || len(list) == 0 {
		return out, err
	}
	out.Found = true
	clock := func(day time.Time, m int) time.Time {
		return time.Date(day.Year(), day.Month(), day.Day(), m/60, m%60, 0, 0, loc)
	}
	// Only days up to the last one published: past it nobody is planned yet.
	last := config.BusinessDate(list[len(list)-1].Start, loc)
	for i, m := range starts {
		var best routines.Crew
		var on time.Time
		for d := range 7 {
			day := first.AddDate(0, 0, d)
			if day.After(last) {
				break
			}
			from, to := clock(day, m), clock(day, starts[(i+1)%len(starts)])
			if !to.After(from) {
				to = clock(day.AddDate(0, 0, 1), starts[(i+1)%len(starts)])
			}
			c := crewOf(list, i, from, to, jobs)
			if on.IsZero() || c.People() < best.People() {
				best, on = c, day
			}
		}
		if best.Jobs == nil {
			best = routines.Crew{Shift: i, Jobs: map[string]int{}}
		}
		out.Crews, out.Days = append(out.Crews, best), append(out.Days, on)
	}
	return out, nil
}

func crewOf(list []repository.ScheduledShift, shift int, from, to time.Time, jobs []string) routines.Crew {
	c := routines.Crew{Shift: shift, Jobs: map[string]int{}}
	seen := map[int]time.Duration{}
	for _, x := range list {
		a, b := x.Start, x.End
		if a.Before(from) {
			a = from
		}
		if b.After(to) {
			b = to
		}
		if !b.After(a) {
			continue
		}
		before := seen[x.StaffID]
		seen[x.StaffID] = before + b.Sub(a)
		half := to.Sub(from) / 2
		if before >= half || seen[x.StaffID] < half {
			continue
		}
		job := jobs[0]
		for _, j := range jobs {
			if strings.Contains(strings.ToLower(x.Job), strings.ToLower(j)) {
				job = j
				break
			}
		}
		c.Jobs[job]++
	}
	return c
}

// InZone gives an instant in the business's own time.
func (s *RoutineService) InZone(ctx context.Context, t time.Time) time.Time {
	return t.In(config.BusinessLocation(ctx, s.loc))
}

// OwnCSV lists the routines the business wrote itself, under the headings
// the import reads.
func (s *RoutineService) OwnCSV(ctx context.Context, acct domain.Account) ([][]string, error) {
	setup, err := s.Setup(ctx, acct)
	if err != nil {
		return nil, err
	}
	// The import splits steps on | and proof on : and |.
	plain := func(v string) string { return strings.NewReplacer("|", "/", ":", " ").Replace(v) }
	out := [][]string{CSVColumns}
	for _, r := range setup.Routines {
		if !Own(r) {
			continue
		}
		var steps, proof []string
		for _, x := range r.Steps {
			steps = append(steps, strings.ReplaceAll(x, "|", "/"))
		}
		for _, p := range r.Proof {
			item := p.Kind + ":" + plain(p.Label)
			if p.Min != nil || p.Max != nil {
				item += ":" + limitCell(p.Min) + ":" + limitCell(p.Max)
			}
			proof = append(proof, item)
		}
		due := ""
		if r.DueMinutes > 0 {
			due = strconv.Itoa(r.DueMinutes)
		}
		approval := "no"
		if r.Approval {
			approval = "yes"
		}
		out = append(out, []string{r.Title, routines.CategoryName(r.Category), r.Department, r.Role, r.Location, r.Priority, r.Cadence, due, strings.Join(steps, " | "), strings.Join(proof, " | "), approval})
	}
	return out, nil
}

// Own reports whether the business wrote a routine itself.
func Own(r domain.Routine) bool { return strings.HasPrefix(r.Key, "own:") }

func limitCell(v *float64) string {
	if v == nil {
		return "-"
	}
	return strconv.FormatFloat(*v, 'f', -1, 64)
}

// NightGap is a stretch of a night with fewer people than the owner said.
type NightGap struct {
	From, To time.Time
	People   int // 0: nobody
}

// NightCover is what the published schedule says about the nights ahead.
type NightCover struct {
	Asked bool // the owner said how many work at night, and somebody does
	Found bool // a published shift was there to check
	Until time.Time
	Gaps  []NightGap // the thinnest stretch of each night, soonest first
}

// NightCover checks every night from now on, minute by minute, against how
// many people the owner said work then. It is stricter than PlannedCrew on
// purpose: two people who each work half the night are never together.
func (s *RoutineService) NightCover(ctx context.Context, acct domain.Account, set routines.Settings, site routines.Site) (NightCover, error) {
	var out NightCover
	if err := manager(acct); err != nil {
		return out, err
	}
	need := map[string]int{"night_one": 1, "night_two": 2}[site.Night()]
	if out.Asked = need > 0; !out.Asked {
		return out, nil
	}
	loc, now := config.BusinessLocation(ctx, s.loc), s.now()
	today := config.BusinessDate(now, loc)
	list, err := s.repo.Scheduled(ctx, acct.Workspace.ID, now, config.BusinessDayStart(today.AddDate(0, 0, 9), loc))
	if err != nil || len(list) == 0 {
		return out, err
	}
	out.Found = true
	for _, x := range list {
		if x.End.After(out.Until) {
			out.Until = x.End.In(loc)
		}
	}
	w := routines.NightWindow(set)
	for d := -1; d < 8; d++ {
		at := func(plus, m int) time.Time {
			return time.Date(today.Year(), today.Month(), today.Day()+d+plus, m/60, m%60, 0, 0, loc)
		}
		from, to := at(0, w.From), at(0, w.To)
		if !to.After(from) {
			to = at(1, w.To)
		}
		if from.Before(now) {
			from = now.In(loc)
		}
		// Past the last published shift nobody is planned yet.
		if !to.After(from) || !from.Before(out.Until) {
			continue
		}
		if g, thin := thinnest(list, from, to, need); thin {
			out.Gaps = append(out.Gaps, g)
		}
	}
	return out, nil
}

// thinnest finds the stretch of [from, to) with the fewest people, if it is
// under need. Stretches with the same number that touch are one.
func thinnest(list []repository.ScheduledShift, from, to time.Time, need int) (worst NightGap, thin bool) {
	cuts := []time.Time{from, to}
	for _, x := range list {
		for _, t := range []time.Time{x.Start, x.End} {
			if t.After(from) && t.Before(to) {
				cuts = append(cuts, t)
			}
		}
	}
	slices.SortFunc(cuts, time.Time.Compare)
	var last NightGap
	for i := 1; i < len(cuts); i++ {
		a, b := cuts[i-1], cuts[i]
		if !b.After(a) {
			continue
		}
		on := map[int]bool{}
		for _, x := range list {
			if !x.Start.After(a) && !x.End.Before(b) {
				on[x.StaffID] = true
			}
		}
		if last.To.Equal(a) && last.People == len(on) {
			last.To = b.In(from.Location())
		} else {
			last = NightGap{From: a.In(from.Location()), To: b.In(from.Location()), People: len(on)}
		}
		if last.People < need && (!thin || last.People < worst.People || last.From.Equal(worst.From)) {
			worst, thin = last, true
		}
	}
	return worst, thin
}
