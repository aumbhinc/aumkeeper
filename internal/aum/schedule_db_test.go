package aum

// Recurring objectives on Postgres (#647): each due run submitted once
// across workers and restarts, pause and resume, a creator who lost
// authority, the business's clock across daylight saving, and who may see
// or change a schedule. Skipped without TEST_DATABASE_URL; CI sets it.

import (
	"context"
	"errors"
	"strconv"
	"sync"
	"testing"
	"time"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
)

// testClock is a clock a test moves by hand.
type testClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *testClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *testClock) Set(s string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = utc(s)
}

type schedFixture struct {
	*fixture
	eng   *Engine
	store *PGSchedules
	clock *testClock
}

func newSchedFixture(t *testing.T, schema string) *schedFixture {
	t.Helper()
	f := newFixture(t, schema)
	tally := &sideEffect{}
	eng := f.engine(t, nil, tally.tool("tally", TierRead, true))
	// Objectives the scheduler submits are driven in the background; let
	// them finish before the schema goes.
	t.Cleanup(eng.Wait)
	sf := &schedFixture{fixture: f, eng: eng, store: NewPGSchedules(f.pool, mustLoc(t, "America/New_York")), clock: &testClock{}}
	for _, ws := range []int{f.a.ws} {
		if _, err := f.pool.Exec(context.Background(), `UPDATE workspaces SET time_zone = 'America/Chicago' WHERE id = $1`, ws); err != nil {
			t.Fatal(err)
		}
	}
	return sf
}

func (sf *schedFixture) scheduler() *Scheduler {
	return &Scheduler{Engine: sf.eng, Store: sf.store, Now: sf.clock.Now}
}

var tallyPlan = Plan{Title: "Morning stock check", Steps: []Step{{Ref: "count", Tool: "tally"}}}

func daily(at string) Recurrence { return Recurrence{Frequency: FrequencyDaily, At: at} }

func (sf *schedFixture) create(t *testing.T, actor Actor, r Recurrence) Schedule {
	t.Helper()
	sc, err := sf.scheduler().Create(context.Background(), actor, tallyPlan, r)
	if err != nil {
		t.Fatal(err)
	}
	return sc
}

func (sf *schedFixture) get(t *testing.T, sc Schedule) Schedule {
	t.Helper()
	got, err := sf.store.Get(context.Background(), sc.WorkspaceID, sc.ID)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func (sf *schedFixture) runs(t *testing.T, ws int) int {
	t.Helper()
	return sf.count(t, `SELECT count(*) FROM aum_objectives WHERE workspace_id = $1 AND idempotency_key LIKE 'aumsched-%'`, ws)
}

func (sf *schedFixture) tick(t *testing.T, s *Scheduler) int {
	t.Helper()
	n, err := s.Tick(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func wantTime(t *testing.T, what string, got time.Time, want string) {
	t.Helper()
	if !got.Equal(utc(want)) {
		t.Errorf("%s = %s, want %s", what, got.UTC().Format(time.RFC3339), want)
	}
}

// Two workers ticking at once, again and again, submit one objective per
// due run; a run missed while no worker ran is submitted once, late.
func TestScheduleSubmitsEachDueRunOnce(t *testing.T) {
	sf := newSchedFixture(t, "aum_schedule_once")
	ctx := context.Background()
	sf.clock.Set("2026-12-17T12:00:00Z")
	sc := sf.create(t, sf.a.asOwner(), daily("07:00"))
	if sc.TimeZone != "America/Chicago" || sc.Paused || sc.Title != tallyPlan.Title {
		t.Fatalf("created %+v", sc)
	}
	wantTime(t, "first run", sc.NextRunAt, "2026-12-17T13:00:00Z")

	// A business that has not set a time zone runs on the default one.
	other := sf.create(t, sf.b.asOwner(), daily("08:00"))
	if other.TimeZone != "America/New_York" {
		t.Errorf("default zone %q", other.TimeZone)
	}
	wantTime(t, "default-zone first run", other.NextRunAt, "2026-12-17T13:00:00Z")
	if err := sf.scheduler().Delete(ctx, sf.b.asOwner(), other.ID); err != nil {
		t.Fatal(err)
	}

	// Not due yet: nothing happens.
	if n := sf.tick(t, sf.scheduler()); n != 0 || sf.runs(t, sf.a.ws) != 0 {
		t.Fatalf("ran %d before it was due", n)
	}

	sf.clock.Set("2026-12-17T13:00:30Z")
	// One worker holds the run while it submits; the other skips it.
	holding, release := make(chan struct{}), make(chan struct{})
	slow := sf.scheduler()
	slow.beforeSubmit = func(Schedule) {
		close(holding)
		<-release
	}
	var wg sync.WaitGroup
	slowRan := 0
	wg.Add(1)
	go func() {
		defer wg.Done()
		n, err := slow.Tick(ctx)
		if err != nil {
			t.Error(err)
		}
		slowRan = n
	}()
	<-holding
	if n := sf.tick(t, sf.scheduler()); n != 0 {
		t.Errorf("a second worker ran a claimed schedule (%d)", n)
	}
	close(release)
	wg.Wait()
	if slowRan != 1 {
		t.Errorf("the first worker ran %d", slowRan)
	}
	// Then many workers at once.
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s := sf.scheduler()
			for range 3 {
				if _, err := s.Tick(ctx); err != nil {
					t.Error(err)
				}
			}
		}()
	}
	wg.Wait()
	if n := sf.runs(t, sf.a.ws); n != 1 {
		t.Fatalf("%d objectives for one due run", n)
	}
	got := sf.get(t, sc)
	wantTime(t, "next run", got.NextRunAt, "2026-12-18T13:00:00Z")
	if got.LastObjectiveID == nil || got.LastRunAt == nil || got.Note != "" {
		t.Fatalf("after the run: %+v", got)
	}
	obj, _, err := sf.eng.Status(ctx, sf.a.asOwner(), *got.LastObjectiveID)
	if err != nil || obj.RequestedBy != sf.a.owner.ID || obj.Title != tallyPlan.Title || obj.Key != "aumsched-"+itoa(sc.ID)+"-"+itoa(utc("2026-12-17T13:00:00Z").Unix()) {
		t.Fatalf("objective %+v, %v", obj, err)
	}

	// The next day's run is a new objective.
	sf.clock.Set("2026-12-18T13:05:00Z")
	if n := sf.tick(t, sf.scheduler()); n != 1 || sf.runs(t, sf.a.ws) != 2 {
		t.Fatalf("second day: ran %d, %d objectives", n, sf.runs(t, sf.a.ws))
	}

	// Three days with no worker: one late run, not three.
	sf.clock.Set("2026-12-21T20:00:00Z")
	sf.tick(t, sf.scheduler())
	sf.tick(t, sf.scheduler())
	if n := sf.runs(t, sf.a.ws); n != 3 {
		t.Fatalf("after a gap: %d objectives, want 3", n)
	}
	wantTime(t, "next run after the gap", sf.get(t, sc).NextRunAt, "2026-12-22T13:00:00Z")
}

func itoa(v int64) string { return strconv.FormatInt(v, 10) }

// A worker that stops after submitting a run but before moving the
// schedule on leaves the run due; the next worker gets the objective
// already made instead of making another.
func TestScheduleRestartAfterSubmitDoesNotResubmit(t *testing.T) {
	sf := newSchedFixture(t, "aum_schedule_restart")
	sf.clock.Set("2026-12-17T12:00:00Z")
	sc := sf.create(t, sf.a.asOwner(), daily("07:00"))
	sf.clock.Set("2026-12-17T13:01:00Z")

	crashing := sf.scheduler()
	var made Objective
	crashing.afterSubmit = func(_ Schedule, o Objective) error {
		made = o
		return errors.New("worker stopped")
	}
	if n := sf.tick(t, crashing); n != 0 {
		t.Fatalf("a crashed run counted as handled (%d)", n)
	}
	if made.ID == 0 || sf.runs(t, sf.a.ws) != 1 {
		t.Fatalf("the run was not submitted before the crash: %+v", made)
	}
	got := sf.get(t, sc)
	wantTime(t, "next run after the crash", got.NextRunAt, "2026-12-17T13:00:00Z")
	if got.LastObjectiveID != nil {
		t.Fatalf("the crashed run was stored: %+v", got)
	}

	// The restarted worker.
	if n := sf.tick(t, sf.scheduler()); n != 1 {
		t.Fatalf("restart ran %d", n)
	}
	if n := sf.runs(t, sf.a.ws); n != 1 {
		t.Fatalf("%d objectives after the restart, want 1", n)
	}
	got = sf.get(t, sc)
	if got.LastObjectiveID == nil || *got.LastObjectiveID != made.ID {
		t.Fatalf("last objective %v, want %d", got.LastObjectiveID, made.ID)
	}
	wantTime(t, "next run", got.NextRunAt, "2026-12-18T13:00:00Z")
}

func TestSchedulePauseAndResume(t *testing.T) {
	sf := newSchedFixture(t, "aum_schedule_pause")
	ctx := context.Background()
	s := sf.scheduler()
	sf.clock.Set("2026-12-17T12:00:00Z")
	sc := sf.create(t, sf.a.asOwner(), daily("07:00"))
	p, err := s.Pause(ctx, sf.a.asOwner(), sc.ID)
	if err != nil || !p.Paused {
		t.Fatalf("pause: %+v %v", p, err)
	}
	if p, err = s.Pause(ctx, sf.a.asOwner(), sc.ID); err != nil || !p.Paused {
		t.Fatalf("pause again: %+v %v", p, err)
	}

	sf.clock.Set("2026-12-17T13:30:00Z")
	if n := sf.tick(t, s); n != 0 || sf.runs(t, sf.a.ws) != 0 {
		t.Fatalf("a paused schedule ran (%d)", n)
	}

	// Resumed after the time it would have run: the missed run is not made
	// up; the next is tomorrow's.
	sf.clock.Set("2026-12-17T15:00:00Z")
	r, err := s.Resume(ctx, sf.a.asOwner(), sc.ID)
	if err != nil || r.Paused {
		t.Fatalf("resume: %+v %v", r, err)
	}
	wantTime(t, "next run after resuming", r.NextRunAt, "2026-12-18T13:00:00Z")
	if n := sf.tick(t, s); n != 0 || sf.runs(t, sf.a.ws) != 0 {
		t.Fatalf("resuming ran the missed run (%d)", n)
	}
	sf.clock.Set("2026-12-18T13:00:00Z")
	if n := sf.tick(t, s); n != 1 || sf.runs(t, sf.a.ws) != 1 {
		t.Fatalf("resumed schedule ran %d", n)
	}
}

// A schedule runs as the person who set it up. Once they are no longer an
// owner or admin, it does not run and is paused with a note.
func TestScheduleCreatorWithoutAuthorityIsPaused(t *testing.T) {
	sf := newSchedFixture(t, "aum_schedule_creator")
	ctx := context.Background()
	accounts := repository.NewAccountRepository(repository.New(sf.pool))
	admin := func(email string) Actor {
		u, err := accounts.UpsertUser(ctx, email)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := sf.pool.Exec(ctx, `INSERT INTO workspace_members (workspace_id, user_id, role) VALUES ($1, $2, 'admin')`, sf.a.ws, u.ID); err != nil {
			t.Fatal(err)
		}
		return Actor{WorkspaceID: sf.a.ws, UserID: u.ID, Role: domain.RoleAdmin}
	}
	removed, demoted := admin("removed@shop-a.example"), admin("demoted@shop-a.example")
	sf.clock.Set("2026-12-17T12:00:00Z")
	gone := sf.create(t, removed, daily("07:00"))
	down := sf.create(t, demoted, daily("07:00"))
	kept := sf.create(t, sf.a.asOwner(), daily("07:00"))

	if _, err := sf.pool.Exec(ctx, `DELETE FROM workspace_members WHERE workspace_id = $1 AND user_id = $2`, sf.a.ws, removed.UserID); err != nil {
		t.Fatal(err)
	}
	if _, err := sf.pool.Exec(ctx, `UPDATE workspace_members SET role = 'member' WHERE workspace_id = $1 AND user_id = $2`, sf.a.ws, demoted.UserID); err != nil {
		t.Fatal(err)
	}
	sf.clock.Set("2026-12-17T13:00:00Z")
	if n := sf.tick(t, sf.scheduler()); n != 3 {
		t.Fatalf("handled %d of 3 due runs", n)
	}
	if n := sf.runs(t, sf.a.ws); n != 1 {
		t.Fatalf("%d objectives, want only the owner's", n)
	}
	if n := sf.count(t, `SELECT count(*) FROM aum_objectives WHERE workspace_id = $1 AND requested_by <> $2`, sf.a.ws, sf.a.owner.ID); n != 0 {
		t.Fatalf("%d objectives ran for someone without authority", n)
	}
	for _, sc := range []Schedule{gone, down} {
		got := sf.get(t, sc)
		if !got.Paused || got.Note != noteCreatorGone || got.LastObjectiveID != nil {
			t.Errorf("schedule %d: %+v", sc.ID, got)
		}
		wantTime(t, "paused schedule's run", got.NextRunAt, "2026-12-17T13:00:00Z")
	}
	if got := sf.get(t, kept); got.Paused || got.LastObjectiveID == nil {
		t.Errorf("owner's schedule: %+v", got)
	}

	// An owner can resume it, but it pauses again rather than run.
	if _, err := sf.scheduler().Resume(ctx, sf.a.asOwner(), down.ID); err != nil {
		t.Fatal(err)
	}
	sf.clock.Set("2026-12-18T13:00:00Z")
	sf.tick(t, sf.scheduler())
	if got := sf.get(t, down); !got.Paused || got.Note != noteCreatorGone {
		t.Errorf("resumed schedule of a demoted admin: %+v", got)
	}
	if n := sf.count(t, `SELECT count(*) FROM aum_objectives WHERE workspace_id = $1 AND requested_by <> $2`, sf.a.ws, sf.a.owner.ID); n != 0 {
		t.Fatalf("%d objectives ran for someone without authority", n)
	}
}

// A business whose plan does not include Aum skips its runs; the schedule
// keeps its place and is not paused.
func TestScheduleSkipsRunsWithoutAum(t *testing.T) {
	sf := newSchedFixture(t, "aum_schedule_noaum")
	sf.clock.Set("2026-12-17T12:00:00Z")
	sc := sf.create(t, sf.a.asOwner(), daily("07:00"))
	sf.eng.Plans = noPlans{}
	sf.clock.Set("2026-12-17T13:00:00Z")
	if n := sf.tick(t, sf.scheduler()); n != 1 || sf.runs(t, sf.a.ws) != 0 {
		t.Fatalf("handled %d, %d objectives", n, sf.runs(t, sf.a.ws))
	}
	got := sf.get(t, sc)
	if got.Paused || got.Note != noteNoAum || got.LastObjectiveID != nil {
		t.Fatalf("%+v", got)
	}
	wantTime(t, "next run", got.NextRunAt, "2026-12-18T13:00:00Z")

	sf.eng.Plans = allPlans{}
	sf.clock.Set("2026-12-18T13:00:00Z")
	if n := sf.tick(t, sf.scheduler()); n != 1 || sf.runs(t, sf.a.ws) != 1 {
		t.Fatalf("after the plan came back: %d objectives", sf.runs(t, sf.a.ws))
	}
	if got := sf.get(t, sc); got.Note != "" {
		t.Errorf("note kept after a good run: %q", got.Note)
	}
}

type noPlans struct{}

func (noPlans) AllowsAum(context.Context, int) (bool, error) { return false, nil }

// The stored schedule follows the business's wall clock across both
// daylight-saving changes in Chicago.
func TestScheduleFollowsBusinessClockAcrossDST(t *testing.T) {
	sf := newSchedFixture(t, "aum_schedule_dst")
	s := sf.scheduler()

	// 02:30 does not exist on 8 March 2026: it runs at 03:30 CDT.
	sf.clock.Set("2026-03-07T12:00:00Z")
	spring := sf.create(t, sf.a.asOwner(), daily("02:30"))
	wantTime(t, "spring run", spring.NextRunAt, "2026-03-08T08:30:00Z")
	sf.clock.Set("2026-03-08T08:31:00Z")
	if n := sf.tick(t, s); n != 1 {
		t.Fatalf("spring: ran %d", n)
	}
	wantTime(t, "the day after", sf.get(t, spring).NextRunAt, "2026-03-09T07:30:00Z")
	if err := s.Delete(context.Background(), sf.a.asOwner(), spring.ID); err != nil {
		t.Fatal(err)
	}

	// 01:30 happens twice on 1 November 2026: it runs at the first only.
	sf.clock.Set("2026-10-31T12:00:00Z")
	autumn := sf.create(t, sf.a.asOwner(), daily("01:30"))
	wantTime(t, "autumn run", autumn.NextRunAt, "2026-11-01T06:30:00Z")
	sf.clock.Set("2026-11-01T06:31:00Z")
	if n := sf.tick(t, s); n != 1 {
		t.Fatalf("autumn: ran %d", n)
	}
	wantTime(t, "after the first 01:30", sf.get(t, autumn).NextRunAt, "2026-11-02T07:30:00Z")
	sf.clock.Set("2026-11-01T07:31:00Z") // the second 01:30
	if n := sf.tick(t, s); n != 0 {
		t.Fatalf("ran again in the repeated hour (%d)", n)
	}
	if n := sf.runs(t, sf.a.ws); n != 2 {
		t.Fatalf("%d objectives, want 2", n)
	}

	// A weekly schedule keeps its local time across the change.
	sf.clock.Set("2026-10-26T12:00:00Z") // Monday
	weekly := Recurrence{Frequency: FrequencyWeekly, Weekdays: []time.Weekday{time.Monday}, At: "09:00"}
	w := sf.create(t, sf.a.asOwner(), weekly)
	wantTime(t, "Monday before the change", w.NextRunAt, "2026-10-26T14:00:00Z")
	sf.clock.Set("2026-10-26T14:00:00Z")
	sf.tick(t, s)
	wantTime(t, "Monday after the change", sf.get(t, w).NextRunAt, "2026-11-02T15:00:00Z")
}

// Only an owner or admin of the business sees or changes its schedules;
// another business cannot list, pause, resume or delete them.
func TestScheduleScopedToBusinessManagers(t *testing.T) {
	sf := newSchedFixture(t, "aum_schedule_scope")
	ctx := context.Background()
	s := sf.scheduler()
	sf.clock.Set("2026-12-17T12:00:00Z")
	sc := sf.create(t, sf.a.asOwner(), daily("07:00"))

	member := sf.a.asMember()
	if _, err := s.Create(ctx, member, tallyPlan, daily("07:00")); !errors.Is(err, ErrDenied) {
		t.Errorf("member create: %v", err)
	}
	if _, err := s.List(ctx, member); !errors.Is(err, ErrDenied) {
		t.Errorf("member list: %v", err)
	}
	if _, err := s.Pause(ctx, member, sc.ID); !errors.Is(err, ErrDenied) {
		t.Errorf("member pause: %v", err)
	}
	if err := s.Delete(ctx, member, sc.ID); !errors.Is(err, ErrDenied) {
		t.Errorf("member delete: %v", err)
	}

	otherOwner := sf.b.asOwner()
	list, err := s.List(ctx, otherOwner)
	if err != nil || len(list) != 0 {
		t.Errorf("other business lists %+v, %v", list, err)
	}
	if _, err := s.Pause(ctx, otherOwner, sc.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("other business pause: %v", err)
	}
	if _, err := s.Resume(ctx, otherOwner, sc.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("other business resume: %v", err)
	}
	if err := s.Delete(ctx, otherOwner, sc.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("other business delete: %v", err)
	}
	// Naming the other business does not make them a member of it.
	intruder := Actor{WorkspaceID: sf.a.ws, UserID: sf.b.owner.ID, Role: domain.RoleOwner}
	if _, err := s.List(ctx, intruder); !errors.Is(err, ErrDenied) {
		t.Errorf("intruder list: %v", err)
	}
	if _, err := s.Create(ctx, intruder, tallyPlan, daily("07:00")); !errors.Is(err, ErrDenied) {
		t.Errorf("intruder create: %v", err)
	}
	if got := sf.get(t, sc); got.Paused {
		t.Fatalf("another business paused it: %+v", got)
	}

	// The owner's own list, and plans and times that are refused.
	list, err = s.List(ctx, sf.a.asOwner())
	if err != nil || len(list) != 1 || list[0].ID != sc.ID || len(list[0].Plan.Steps) != 1 || list[0].Recurrence.At != "07:00" {
		t.Fatalf("owner list %+v, %v", list, err)
	}
	var pe *PlanError
	if _, err := s.Create(ctx, sf.a.asOwner(), tallyPlan, Recurrence{Frequency: FrequencyWeekly, At: "07:00"}); !errors.As(err, &pe) {
		t.Errorf("weekly with no days: %v", err)
	}
	bad := Plan{Title: "Bad", Steps: []Step{{Ref: "x", Tool: "no_such_tool"}}}
	if _, err := s.Create(ctx, sf.a.asOwner(), bad, daily("07:00")); !errors.As(err, &pe) {
		t.Errorf("unknown tool: %v", err)
	}
	for range MaxSchedules - 1 {
		sf.create(t, sf.a.asOwner(), daily("08:00"))
	}
	if _, err := s.Create(ctx, sf.a.asOwner(), tallyPlan, daily("08:00")); !errors.As(err, &pe) {
		t.Errorf("schedule over the limit: %v", err)
	}

	if err := s.Delete(ctx, sf.a.asOwner(), sc.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.Delete(ctx, sf.a.asOwner(), sc.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("delete twice: %v", err)
	}
}

// Deleting a business deletes its schedules, also while one of its runs
// is being submitted: the deletion waits for the run instead of the two
// waiting on each other.
func TestScheduleDeletedWithBusiness(t *testing.T) {
	sf := newSchedFixture(t, "aum_schedule_delete")
	ctx := context.Background()
	// The submitted objectives are not driven here. A step that runs while
	// its business is being deleted can deadlock with the deletion in the
	// executor (membership share lock against the cascade), which Postgres
	// resolves by aborting one of them; that is the executor's concern, not
	// the scheduler's, and would make this test fail at random.
	stopped, stop := context.WithCancel(ctx)
	stop()
	sf.eng.BaseContext = stopped
	repos := repository.New(sf.pool)
	sf.clock.Set("2026-12-17T12:00:00Z")
	sf.create(t, sf.a.asOwner(), daily("07:00"))
	sf.create(t, sf.b.asOwner(), daily("08:00")) // New York: the same instant

	sf.clock.Set("2026-12-17T13:00:00Z")
	s := sf.scheduler()
	deleted := make(chan error, 1)
	s.beforeSubmit = func(sc Schedule) {
		if sc.WorkspaceID != sf.a.ws {
			return
		}
		go func() { deleted <- repository.DeleteWorkspace(ctx, repos, sf.a.ws, "test") }()
		// Let the deletion reach the business row and wait on it.
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			if sf.count(t, `SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock' AND query LIKE '%FOR UPDATE OF w%'`) > 0 {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Error("the deletion never waited on the run")
	}
	tickCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	n, err := s.Tick(tickCtx)
	if err != nil || n != 2 {
		t.Fatalf("tick: %d, %v", n, err)
	}
	select {
	case err := <-deleted:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("the deletion did not finish")
	}
	if n := sf.count(t, `SELECT count(*) FROM aum_objective_schedules WHERE workspace_id = $1`, sf.a.ws); n != 0 {
		t.Errorf("%d schedules outlived their business", n)
	}
	if n := sf.count(t, `SELECT count(*) FROM aum_objective_schedules WHERE workspace_id = $1`, sf.b.ws); n != 1 {
		t.Errorf("the other business has %d schedules", n)
	}
	if n := sf.runs(t, sf.b.ws); n != 1 {
		t.Errorf("the other business's run: %d objectives", n)
	}
}
