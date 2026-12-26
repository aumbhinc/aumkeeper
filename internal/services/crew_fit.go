package services

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"

	"aumkeeper/internal/config"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/routines"
)

// CrewJobs are the job titles a published schedule is sorted into, as the
// workload page asks about them. Anyone whose title fits none counts as the
// first.
var CrewJobs = []string{"Cashier", "Kitchen", "Shift lead", "Manager"}

// FitFreeShare is the part of a shift the week check counts as free for
// routines, the workload page's starting guess. It is shown with the result.
const FitFreeShare = 0.4

// CrewFit is whether a published week's crew can do the routines that are
// on (#1429). It is worked out when it is asked for, so there is one for
// each published week, never one per routine.
type CrewFit struct {
	Week time.Time // the Monday, a business date
	// Checked is false when there is nothing to check: no routine is on,
	// the shift times are missing or nothing of the week is published.
	Checked bool
	Shifts  []FitShift // the shifts with something that doesn't fit, in time order
	// More is set when work a rule or safety asks for doesn't fit: that is
	// never moved, so more people are needed.
	More bool
	// Alone is set when one person works a night of the week, or the owner
	// said one does: suggestions then keep them at the counter.
	Alone bool
	Moves []FitMove
	Cut   bool // time ran out before every time was tried
	Free  float64
}

// Fits reports whether everything fits.
func (f CrewFit) Fits() bool { return len(f.Shifts) == 0 }

// FitShift is one shift of one day that cannot do its work.
type FitShift struct {
	Begin, End time.Time
	People     int // 0: nobody is planned
	Conflicts  []routines.Conflict
}

// FitMove is a suggested time for a routine, by its ID.
type FitMove struct {
	ID              int
	Title, From, To string
}

// weekPlan is who the published schedule puts on each shift of each day of
// a week, counting someone for a shift when they work at least half of it.
// A shift nobody is planned for is empty.
func weekPlan(list []repository.ScheduledShift, set routines.Settings, first time.Time, loc *time.Location) [][]routines.Crew {
	starts := set.ShiftStarts
	clock := func(day time.Time, m int) time.Time {
		return time.Date(day.Year(), day.Month(), day.Day(), m/60, m%60, 0, 0, loc)
	}
	out := make([][]routines.Crew, 7)
	for d := range out {
		day := first.AddDate(0, 0, d)
		for i, m := range starts {
			from, to := clock(day, m), clock(day, starts[(i+1)%len(starts)])
			if !to.After(from) {
				to = clock(day.AddDate(0, 0, 1), starts[(i+1)%len(starts)])
			}
			out[d] = append(out[d], crewOf(list, i, from, to, CrewJobs))
		}
	}
	return out
}

// running is what the routines that are on ask for.
func running(list []domain.Routine) []routines.Template {
	var out []routines.Template
	for _, r := range list {
		if r.Status == domain.RoutineActive {
			out = append(out, r.Template)
		}
	}
	return out
}

// fitWeek reads the published week that has the business date week in it.
func (s *RoutineService) fitWeek(ctx context.Context, acct domain.Account, week time.Time) (Setup, CrewFit, routines.CrewPlan, []routines.Template, error) {
	var out CrewFit
	setup, err := s.Setup(ctx, acct)
	if err != nil {
		return setup, out, nil, nil, err
	}
	loc := config.BusinessLocation(ctx, s.loc)
	// week is a business date: its day, wherever the business is.
	start := WeekStart(time.Date(week.Year(), week.Month(), week.Day(), 12, 0, 0, 0, loc), loc)
	out.Week, out.Free = config.BusinessDate(start, loc), FitFreeShare
	list := running(setup.Routines)
	if len(list) == 0 || len(setup.Settings.ShiftStarts) == 0 {
		return setup, out, nil, nil, nil
	}
	// The last night of the week ends the next morning.
	shifts, err := s.repo.Scheduled(ctx, acct.Workspace.ID, start, config.BusinessDayStart(out.Week.AddDate(0, 0, 8), loc))
	if err != nil {
		return setup, out, nil, nil, err
	}
	end := config.BusinessDayStart(out.Week.AddDate(0, 0, 7), loc)
	if !slices.ContainsFunc(shifts, func(x repository.ScheduledShift) bool { return !x.Start.Before(start) && x.Start.Before(end) }) {
		return setup, out, nil, nil, nil // not a published week
	}
	out.Checked = true
	crews := weekPlan(shifts, setup.Settings, out.Week, loc)
	plan := func(day, shift int) routines.Crew {
		if day < 0 || day >= len(crews) || shift < 0 || shift >= len(crews[day]) {
			return routines.Crew{Shift: shift}
		}
		return crews[day][shift]
	}
	if night := routines.NightIndex(setup.Settings); night >= 0 {
		for d := range crews {
			out.Alone = out.Alone || plan(d, night).People() < 2
		}
	}
	out.Alone = out.Alone || setup.Site.Night() == routines.NightOne
	return setup, out, plan, list, nil
}

// WeekFit checks a published week against the routines that are on. With
// suggest it also looks for better times for recommended work, which takes
// longer. It changes nothing.
func (s *RoutineService) WeekFit(ctx context.Context, acct domain.Account, week time.Time, suggest bool) (CrewFit, error) {
	if err := manager(acct); err != nil {
		return CrewFit{}, err
	}
	setup, out, plan, list, err := s.fitWeek(ctx, acct, week)
	if err != nil || !out.Checked {
		return out, err
	}
	loc := config.BusinessLocation(ctx, s.loc)
	as := routines.Assumptions{FreeShare: out.Free, Alone: setup.Site.Night() == routines.NightOne}
	// A check must not tie up a machine; the suggestions stop when time is up.
	ctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	days, err := routines.PlanDays(ctx, list, setup.Settings, plan, out.Week, 7, loc, as)
	if err != nil {
		if errors.Is(err, routines.ErrNoShifts) {
			return CrewFit{Week: out.Week}, nil
		}
		return out, err
	}
	for _, d := range days {
		if len(d.Conflicts) == 0 {
			continue
		}
		out.Shifts = append(out.Shifts, FitShift{Begin: d.Begin, End: d.End, People: d.People, Conflicts: d.Conflicts})
		out.More = out.More || slices.ContainsFunc(d.Conflicts, func(c routines.Conflict) bool { return c.Required })
	}
	if !suggest || out.Fits() {
		return out, nil
	}
	_, moves, err := routines.SuggestPlan(ctx, list, setup.Settings, plan, out.Week, 7, loc, as)
	if err != nil {
		return out, err
	}
	out.Cut = ctx.Err() != nil
	ids := map[string]int{}
	for _, r := range setup.Routines {
		if r.Status == domain.RoutineActive {
			ids[r.Key] = r.ID
		}
	}
	for _, m := range moves {
		if id := ids[m.Key]; id != 0 {
			out.Moves = append(out.Moves, FitMove{ID: id, Title: m.Title, From: m.From, To: m.To})
		}
	}
	return out, nil
}

// ErrNoMoves means none of the suggested times could be applied: each
// routine was changed since, or may not be moved.
var ErrNoMoves = RoutineError("Nothing was changed: these routines were changed since you looked. Check the week again.")

// FitPick is one suggested time the owner applies: the routine, the time it
// had when they looked and the suggested one.
type FitPick struct {
	ID       int
	From, To string
}

// ParseFitPick reads "id|from|to", as the page sends it.
func ParseFitPick(v string) (FitPick, bool) {
	parts := strings.SplitN(v, "|", 3)
	if len(parts) != 3 {
		return FitPick{}, false
	}
	id, err := strconv.Atoi(parts[0])
	if err != nil || id <= 0 {
		return FitPick{}, false
	}
	return FitPick{ID: id, From: parts[1], To: parts[2]}, true
}

// String is the form value ParseFitPick reads.
func (p FitPick) String() string { return strconv.Itoa(p.ID) + "|" + p.From + "|" + p.To }

// ApplyMoves gives routines the suggested times for a week in one step, and
// returns the batch to undo it with. Each time is checked again here, not
// taken from the page: only the time of day of recommended work changes, a
// routine changed since is left as it is, and nothing is moved where one
// person alone at night would have to leave the counter. A routine is never
// turned on, paused or made rarer.
func (s *RoutineService) ApplyMoves(ctx context.Context, acct domain.Account, week time.Time, picks []FitPick) (int, []repository.RoutineMove, error) {
	if err := manager(acct); err != nil {
		return 0, nil, err
	}
	setup, fit, _, _, err := s.fitWeek(ctx, acct, week)
	if err != nil {
		return 0, nil, err
	}
	var moves []repository.RoutineMove
	for _, p := range picks {
		i := slices.IndexFunc(setup.Routines, func(r domain.Routine) bool { return r.ID == p.ID })
		if i < 0 || slices.ContainsFunc(moves, func(m repository.RoutineMove) bool { return m.RoutineID == p.ID }) {
			continue
		}
		r := setup.Routines[i]
		if r.Status != domain.RoutineActive || r.Cadence != p.From {
			continue
		}
		to, err := routines.Retime(r.Template, p.To)
		if err != nil {
			continue
		}
		c, err := routines.ParseCadence(to)
		if err != nil || fit.Alone && routines.SentAway(r.Template, setup.Settings, c.At) {
			continue
		}
		moved := r.Template
		moved.Cadence = to
		if err := s.newlyAlone(ctx, acct, false, func(on []routines.Template, _ *routines.Settings) []routines.Template {
			on = slices.DeleteFunc(on, func(t routines.Template) bool { return t.Key == r.Key })
			return append(on, moved)
		}); err != nil {
			var re RoutineError
			if errors.As(err, &re) {
				continue
			}
			return 0, nil, err
		}
		moves = append(moves, repository.RoutineMove{RoutineID: r.ID, From: r.Cadence, To: to})
	}
	if len(moves) == 0 {
		return 0, nil, ErrNoMoves
	}
	batch, done, err := s.repo.MoveRoutines(ctx, acct.Workspace.ID, acct.User.ID, fit.Week, moves, s.now())
	if err == nil && batch == 0 {
		err = ErrNoMoves
	}
	return batch, done, err
}

// MoveBatch reads what one tap applied.
func (s *RoutineService) MoveBatch(ctx context.Context, acct domain.Account, id int) (repository.MoveBatch, error) {
	if err := manager(acct); err != nil {
		return repository.MoveBatch{}, err
	}
	b, err := s.repo.MoveBatch(ctx, acct.Workspace.ID, id)
	return b, movesMissing(err)
}

// ErrMovesMissing means the batch is not this business's, or is gone.
var ErrMovesMissing = errors.New("those times were not found")

func movesMissing(err error) error {
	if errors.Is(err, repository.ErrNotFound) {
		return ErrMovesMissing
	}
	return err
}

// UndoMoves puts back the times one tap changed. A routine changed again
// since keeps its new time; so does one whose old time would now send one
// person alone at night away from the counter. It returns how many were put
// back and how many were left.
func (s *RoutineService) UndoMoves(ctx context.Context, acct domain.Account, id int) (back, left int, err error) {
	b, err := s.MoveBatch(ctx, acct, id)
	if err != nil {
		return 0, 0, err
	}
	if b.Undone {
		return 0, 0, repository.ErrMovesUndone
	}
	var only []int
	for _, m := range b.Moves {
		was := domain.Routine{}
		if r, err := s.repo.Get(ctx, acct.Workspace.ID, m.RoutineID); err == nil {
			was = r
		} else if !errors.Is(err, repository.ErrNotFound) {
			return 0, 0, err
		}
		if was.ID == 0 || was.Cadence != m.To {
			continue
		}
		if was.Status == domain.RoutineActive {
			old := was.Template
			old.Cadence = m.From
			if err := s.newlyAlone(ctx, acct, false, func(on []routines.Template, _ *routines.Settings) []routines.Template {
				on = slices.DeleteFunc(on, func(t routines.Template) bool { return t.Key == was.Key })
				return append(on, old)
			}); err != nil {
				var re RoutineError
				if errors.As(err, &re) {
					continue
				}
				return 0, 0, err
			}
		}
		only = append(only, m.RoutineID)
	}
	n, err := s.repo.UndoMoves(ctx, acct.Workspace.ID, acct.User.ID, id, only, s.now())
	if err != nil {
		return 0, 0, movesMissing(err)
	}
	return n, len(b.Moves) - n, nil
}
