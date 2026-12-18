package aum

// Recurring objectives (#647): a plan that Aum submits on a schedule, daily
// or weekly on chosen weekdays at a local time in the business's time zone.
// A schedule adds no engine: each due run goes through Engine.Submit as the
// person who set the schedule up, so every check an objective has (member,
// tool authorization, the plan rechecked before each step) applies to it.
//
// What the scheduler promises:
//
//   - Each due run is submitted once. The run is claimed with the schedule's
//     row lock (FOR UPDATE SKIP LOCKED), so a second worker skips it, and
//     it is submitted under the key aumsched-<schedule>-<run time>, so a
//     run submitted again after a crash, before next_run_at moved, returns
//     the objective already made.
//   - A run that was missed (the worker was down) is submitted once, late;
//     the runs missed in between are not made up, and the next run is the
//     first one after now.
//   - Times are local wall-clock times. A time that does not exist on a day
//     the clocks go forward runs that much later (2:30 becomes 3:30, as in
//     RFC 5545); a time that happens twice when they go back runs the first
//     time only.
//   - Only an owner or admin sets up, lists, pauses, resumes or deletes a
//     business's schedules. A schedule whose creator is no longer an owner
//     or admin there does not run: it is paused, with a note saying why.

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strconv"
	"strings"
	"time"

	"aumkeeper/internal/config"
)

// Schedule frequencies.
const (
	FrequencyDaily  = "daily"
	FrequencyWeekly = "weekly"
)

// MaxSchedules bounds the schedules one business keeps.
const MaxSchedules = 25

const scheduleBatch = 100

// Notes the scheduler leaves on a schedule it paused or whose run it
// skipped. They are shown to the business as they are.
const (
	noteCreatorGone = "The person who set this up is no longer an owner or admin of this business, so it was paused."
	noteDenied      = "The person who set this up may no longer run one of its steps, so it was paused."
	notePlanBroken  = "This schedule's plan can no longer be started, so it was paused."
	noteNoAum       = "This business's plan does not include Aum, so this run was skipped."
)

// Recurrence says when a schedule runs.
type Recurrence struct {
	// Frequency is FrequencyDaily or FrequencyWeekly.
	Frequency string `json:"frequency"`
	// Weekdays are the days a weekly schedule runs (0 is Sunday). A daily
	// schedule takes none.
	Weekdays []time.Weekday `json:"weekdays,omitempty"`
	// At is the local time of day, "HH:MM" on a 24-hour clock.
	At string `json:"at"`
}

// rule is a recurrence in the form it is stored and computed in.
type rule struct {
	weekly bool
	mask   int // bit d set: runs on weekday d
	minute int // minutes after local midnight
}

func (r rule) recurrence() Recurrence {
	out := Recurrence{Frequency: FrequencyDaily, At: fmt.Sprintf("%02d:%02d", r.minute/60, r.minute%60)}
	if r.weekly {
		out.Frequency = FrequencyWeekly
		for d := time.Sunday; d <= time.Saturday; d++ {
			if r.mask&(1<<d) != 0 {
				out.Weekdays = append(out.Weekdays, d)
			}
		}
	}
	return out
}

// parse checks a recurrence.
func (r Recurrence) parse() (rule, error) {
	bad := func(msg string) (rule, error) { return rule{}, &PlanError{Message: msg} }
	var out rule
	at := strings.TrimSpace(r.At)
	hh, mm, ok := strings.Cut(at, ":")
	h, errH := strconv.Atoi(hh)
	m, errM := strconv.Atoi(mm)
	if !ok || len(hh) != 2 || len(mm) != 2 || errH != nil || errM != nil || h < 0 || h > 23 || m < 0 || m > 59 {
		return bad("Give the time of day as HH:MM on a 24-hour clock, such as 07:30.")
	}
	out.minute = h*60 + m
	switch r.Frequency {
	case FrequencyDaily:
		if len(r.Weekdays) > 0 {
			return bad("A daily schedule runs every day; choose weekly to pick days.")
		}
	case FrequencyWeekly:
		out.weekly = true
		if len(r.Weekdays) == 0 {
			return bad("Choose at least one day for a weekly schedule.")
		}
		for _, d := range r.Weekdays {
			if d < time.Sunday || d > time.Saturday {
				return bad("Days of the week run from 0 (Sunday) to 6 (Saturday).")
			}
			out.mask |= 1 << d
		}
	default:
		return bad("A schedule runs daily or weekly.")
	}
	return out, nil
}

// Next returns the first run strictly after after, in loc.
func (r Recurrence) Next(after time.Time, loc *time.Location) (time.Time, error) {
	ru, err := r.parse()
	if err != nil {
		return time.Time{}, err
	}
	return ru.next(after, loc), nil
}

func (r rule) next(after time.Time, loc *time.Location) time.Time {
	y, m, d := after.In(loc).Date()
	// A week and a day covers every weekly pattern, and the day before
	// covers a time pushed past midnight by a clock change.
	for i := -1; i <= 8; i++ {
		day := time.Date(y, m, d+i, 12, 0, 0, 0, time.UTC)
		if r.weekly && r.mask&(1<<day.Weekday()) == 0 {
			continue
		}
		t := wallTime(day.Year(), day.Month(), day.Day(), r.minute/60, r.minute%60, loc)
		if t.After(after) {
			return t
		}
	}
	// Unreachable for a valid rule; a week later keeps the worker moving.
	return after.Add(7 * 24 * time.Hour)
}

// wallTime is the instant a local clock in loc shows the given date and
// time. When the clock shows it twice (the hour repeated when clocks go
// back) it is the first time. When it never shows it (the hour skipped when
// clocks go forward) it is read with the offset in force before the change,
// which moves it later by the length of the gap, as RFC 5545 does.
func wallTime(y int, mo time.Month, d, h, mi int, loc *time.Location) time.Time {
	civil := time.Date(y, mo, d, h, mi, 0, 0, time.UTC)
	// A local time is within 14 hours of the same reading in UTC, so the
	// offsets in force 30 hours either side bracket any change around it.
	_, before := civil.Add(-30 * time.Hour).In(loc).Zone()
	_, at := civil.In(loc).Zone()
	_, after := civil.Add(30 * time.Hour).In(loc).Zone()
	var first time.Time
	for _, off := range []int{before, at, after} {
		t := civil.Add(-time.Duration(off) * time.Second)
		lt := t.In(loc)
		ly, lm, ld := lt.Date()
		if ly == y && lm == mo && ld == d && lt.Hour() == h && lt.Minute() == mi && (first.IsZero() || t.Before(first)) {
			first = t
		}
	}
	if first.IsZero() {
		first = civil.Add(-time.Duration(before) * time.Second)
	}
	return first.In(loc)
}

// businessLocation is a business's time zone, or fallback when it has none
// or an unusable one.
func businessLocation(name string, fallback *time.Location) *time.Location {
	if name != "" {
		if loc, err := config.ParseBusinessLocation(name); err == nil {
			return loc
		}
	}
	if fallback != nil {
		return fallback
	}
	return time.UTC
}

// Schedule is a stored recurring objective.
type Schedule struct {
	ID          int64      `json:"id"`
	WorkspaceID int        `json:"-"`
	CreatedBy   int        `json:"created_by"`
	Title       string     `json:"title"`
	Plan        Plan       `json:"plan"`
	Recurrence  Recurrence `json:"recurrence"`
	// TimeZone is the zone NextRunAt was computed in: the business's.
	TimeZone        string     `json:"time_zone"`
	NextRunAt       time.Time  `json:"next_run_at"`
	LastRunAt       *time.Time `json:"last_run_at,omitempty"`
	LastObjectiveID *int64     `json:"last_objective_id,omitempty"`
	Paused          bool       `json:"paused"`
	// Note says why the scheduler paused the schedule or skipped its last
	// run; empty when nothing went wrong.
	Note      string    `json:"note,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// RunKey is the objective key of the run due at the schedule's NextRunAt.
func (s Schedule) RunKey() string {
	return "aumsched-" + strconv.FormatInt(s.ID, 10) + "-" + strconv.FormatInt(s.NextRunAt.Unix(), 10)
}

// ScheduleRef names a schedule that is due.
type ScheduleRef struct {
	WorkspaceID int
	ID          int64
}

// RunOutcome is what came of one due run.
type RunOutcome struct {
	// ObjectiveID is the objective submitted for the run, if any.
	ObjectiveID int64
	// Pause stops the schedule until an owner or admin resumes it.
	Pause bool
	// Note is shown on the schedule: why it paused or the run was skipped.
	Note string
}

// ScheduleStore keeps schedules. Every method is scoped to one workspace,
// except Due, which only names schedules for a worker to run.
//
// Create checks, holding the creator's membership row, that they are an
// owner or admin, and computes the first run in the business's time zone.
//
// RunDue takes the schedule's row lock without waiting (another worker has
// it: ran is false), checks it is still due and not paused, calls run, and
// in the same transaction stores the outcome: a submitted or skipped run
// moves next_run_at past now; a pause keeps it. When run returns an error
// nothing is stored and the run stays due.
type ScheduleStore interface {
	Create(ctx context.Context, workspaceID, actorID int, p Plan, r Recurrence, now time.Time) (Schedule, error)
	Get(ctx context.Context, workspaceID int, id int64) (Schedule, error)
	List(ctx context.Context, workspaceID int) ([]Schedule, error)
	SetPaused(ctx context.Context, workspaceID int, id int64, paused bool, now time.Time) (Schedule, error)
	Delete(ctx context.Context, workspaceID int, id int64) error
	Due(ctx context.Context, now time.Time, limit int) ([]ScheduleRef, error)
	RunDue(ctx context.Context, workspaceID int, id int64, now time.Time,
		run func(context.Context, Schedule) (RunOutcome, error)) (ran bool, err error)
}

// Scheduler sets up recurring objectives and submits their runs.
type Scheduler struct {
	Engine *Engine
	Store  ScheduleStore
	// Now is the clock; nil means the real one.
	Now func() time.Time

	// beforeSubmit and afterSubmit, in tests, run while the run is
	// claimed, just before and just after it is submitted; an error from
	// afterSubmit stands for a crash before the outcome is stored.
	beforeSubmit func(Schedule)
	afterSubmit  func(Schedule, Objective) error
}

func (s *Scheduler) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

// manager checks the actor is an owner or admin of the business.
func (s *Scheduler) manager(ctx context.Context, actor Actor) (Actor, error) {
	actor, err := s.Engine.member(ctx, actor)
	if err != nil {
		return Actor{}, err
	}
	if !isManager(actor.Role) {
		return Actor{}, ErrDenied
	}
	return actor, nil
}

// Create sets up a recurring objective. Only an owner or admin may, and
// only with steps they could run themselves now.
func (s *Scheduler) Create(ctx context.Context, actor Actor, p Plan, r Recurrence) (Schedule, error) {
	actor, err := s.manager(ctx, actor)
	if err != nil {
		return Schedule{}, err
	}
	p, err = p.Normalize(s.Engine.Tools)
	if err != nil {
		return Schedule{}, err
	}
	if _, err := r.parse(); err != nil {
		return Schedule{}, err
	}
	for _, st := range p.Steps {
		if st.Tool == "" {
			continue
		}
		tool, _ := s.Engine.Tools.Lookup(st.Tool)
		if err := tool.Authorize(ctx, actor); err != nil {
			return Schedule{}, ErrDenied
		}
	}
	return s.Store.Create(ctx, actor.WorkspaceID, actor.UserID, p, r, s.now())
}

// List returns a business's schedules, for an owner or admin.
func (s *Scheduler) List(ctx context.Context, actor Actor) ([]Schedule, error) {
	actor, err := s.manager(ctx, actor)
	if err != nil {
		return nil, err
	}
	return s.Store.List(ctx, actor.WorkspaceID)
}

// Pause stops a schedule's runs until it is resumed.
func (s *Scheduler) Pause(ctx context.Context, actor Actor, id int64) (Schedule, error) {
	return s.setPaused(ctx, actor, id, true)
}

// Resume starts a paused schedule again from its next run after now; runs
// missed while it was paused are not made up.
func (s *Scheduler) Resume(ctx context.Context, actor Actor, id int64) (Schedule, error) {
	return s.setPaused(ctx, actor, id, false)
}

func (s *Scheduler) setPaused(ctx context.Context, actor Actor, id int64, paused bool) (Schedule, error) {
	actor, err := s.manager(ctx, actor)
	if err != nil {
		return Schedule{}, err
	}
	return s.Store.SetPaused(ctx, actor.WorkspaceID, id, paused, s.now())
}

// Delete removes a schedule. Objectives it already submitted stay.
func (s *Scheduler) Delete(ctx context.Context, actor Actor, id int64) error {
	actor, err := s.manager(ctx, actor)
	if err != nil {
		return err
	}
	return s.Store.Delete(ctx, actor.WorkspaceID, id)
}

// Tick submits every run that is due now and returns how many it handled
// (submitted, skipped or paused). A run that fails for a reason that may
// pass, such as the database, stays due for the next tick.
func (s *Scheduler) Tick(ctx context.Context) (int, error) {
	now := s.now()
	refs, err := s.Store.Due(ctx, now, scheduleBatch)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, ref := range refs {
		ran, err := s.Store.RunDue(ctx, ref.WorkspaceID, ref.ID, now, s.run)
		if err != nil {
			if ctx.Err() != nil {
				return n, ctx.Err()
			}
			log.Printf("⚠️ aum schedule %d: %v", ref.ID, err)
			continue
		}
		if ran {
			n++
		}
	}
	return n, nil
}

// run submits one due run as the schedule's creator.
func (s *Scheduler) run(ctx context.Context, sc Schedule) (RunOutcome, error) {
	role, err := s.Engine.Roles.MemberRole(ctx, sc.WorkspaceID, sc.CreatedBy)
	if err != nil {
		return RunOutcome{}, err
	}
	if !isManager(role) {
		return RunOutcome{Pause: true, Note: noteCreatorGone}, nil
	}
	// The engine checks the plan again before each step; checking here too
	// keeps a business without Aum from piling up objectives that cannot
	// run. A nil check fails closed, as the engine does.
	if s.Engine.Plans == nil {
		return RunOutcome{Note: noteNoAum}, nil
	}
	allowed, err := s.Engine.Plans.AllowsAum(ctx, sc.WorkspaceID)
	if err != nil {
		return RunOutcome{}, err
	}
	if !allowed {
		return RunOutcome{Note: noteNoAum}, nil
	}
	if s.beforeSubmit != nil {
		s.beforeSubmit(sc)
	}
	actor := Actor{WorkspaceID: sc.WorkspaceID, UserID: sc.CreatedBy}
	obj, _, _, err := s.Engine.Submit(ctx, actor, sc.RunKey(), sc.Plan)
	var pe *PlanError
	switch {
	case errors.Is(err, ErrDenied):
		return RunOutcome{Pause: true, Note: noteDenied}, nil
	case errors.As(err, &pe), errors.Is(err, ErrKeyReused), errors.Is(err, ErrBadKey):
		return RunOutcome{Pause: true, Note: notePlanBroken}, nil
	case err != nil:
		return RunOutcome{}, err
	}
	if s.afterSubmit != nil {
		if err := s.afterSubmit(sc, obj); err != nil {
			return RunOutcome{}, err
		}
	}
	return RunOutcome{ObjectiveID: obj.ID}, nil
}

// Run is the worker: it submits due runs now and then every interval,
// until ctx ends. Every machine may run it; the schedule's row lock and the
// run's key keep a run from being submitted twice.
func (s *Scheduler) Run(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		interval = time.Minute
	}
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		if _, err := s.Tick(ctx); err != nil && ctx.Err() == nil {
			log.Printf("⚠️ aum schedules: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
