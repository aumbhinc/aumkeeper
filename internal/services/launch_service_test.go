package services

import (
	"context"
	"errors"
	"testing"
	"time"

	"aumkeeper/internal/config"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
)

func day(y int, m time.Month, d int) time.Time { return time.Date(y, m, d, 0, 0, 0, 0, time.UTC) }

func dp(t time.Time) *time.Time { return &t }

// stepsFrom builds seven steps due from start, with the first done days done.
func stepsFrom(start time.Time, done int) []domain.LaunchStep {
	var out []domain.LaunchStep
	for d := 1; d <= domain.LaunchDays; d++ {
		st := domain.TaskTodo
		if d <= done {
			st = domain.TaskDone
		}
		out = append(out, domain.LaunchStep{Day: d, TaskID: 100 + d, Status: st, Due: dp(domain.LaunchDueDate(start, d))})
	}
	return out
}

type fakeLaunchRepo struct {
	guide       domain.LaunchGuide
	steps       []domain.LaunchStep
	none        bool
	started     int
	seeds       []repository.LaunchSeed
	rescheduled time.Time
	notes       map[int]string
	reviewed    *repository.LaunchFollowUp
	reviewCalls int
}

func (f *fakeLaunchRepo) Start(_ context.Context, _, _ int, _ time.Time, seeds []repository.LaunchSeed) (domain.LaunchGuide, error) {
	f.started++
	f.seeds = seeds
	return f.guide, nil
}
func (f *fakeLaunchRepo) Latest(context.Context, int) (domain.LaunchGuide, []domain.LaunchStep, error) {
	if f.none {
		return domain.LaunchGuide{}, nil, repository.ErrNotFound
	}
	return f.guide, f.steps, nil
}
func (f *fakeLaunchRepo) SetNotes(_ context.Context, _, _, d int, n string) error {
	if f.notes == nil {
		f.notes = map[int]string{}
	}
	f.notes[d] = n
	return nil
}
func (f *fakeLaunchRepo) Reschedule(_ context.Context, _, _ int, today time.Time) (int, error) {
	f.rescheduled = today
	return 3, nil
}
func (f *fakeLaunchRepo) Review(_ context.Context, _, _, _ int, _, _, _ string, fu *repository.LaunchFollowUp) error {
	f.reviewCalls++
	f.reviewed = fu
	return nil
}

type fakeLaunchTasks struct{ calls []string }

func (f *fakeLaunchTasks) ApplyAction(_ context.Context, ws, id int, action string) error {
	f.calls = append(f.calls, action+":"+string(rune('0'+id-100)))
	return nil
}

func newLaunchSvc(t *testing.T, repo *fakeLaunchRepo, now time.Time, zone string) (*LaunchService, *fakeLaunchTasks, context.Context) {
	t.Helper()
	loc, err := time.LoadLocation(zone)
	if err != nil {
		t.Skip("no tzdata:", err)
	}
	tasks := &fakeLaunchTasks{}
	s := NewLaunchService(repo, tasks, loc)
	s.now = func() time.Time { return now }
	return s, tasks, context.Background()
}

func TestLaunchStepsAreTheSevenAcceptedSteps(t *testing.T) {
	want := []string{"audience", "promise", "sample", "feedback", "revision", "price", "results"}
	for i, info := range domain.LaunchSteps {
		if info.Key != want[i] || info.Day != i+1 {
			t.Errorf("step %d = %q day %d, want %q", i+1, info.Key, info.Day, want[i])
		}
	}
}

func TestLaunchStartSeedsSevenTasksAndSendsNothing(t *testing.T) {
	repo := &fakeLaunchRepo{guide: domain.LaunchGuide{ID: 1}}
	s, tasks, ctx := newLaunchSvc(t, repo, time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC), "UTC")
	if err := s.Start(ctx, 1, 9); err != nil {
		t.Fatal(err)
	}
	if len(repo.seeds) != 7 || repo.seeds[0].Day != 1 || repo.seeds[6].Day != 7 {
		t.Fatalf("seeds: %+v", repo.seeds)
	}
	// Starting twice asks the repository twice; it is the repository's
	// job to keep one task per day (see the integration test).
	if err := s.Start(ctx, 1, 9); err != nil || repo.started != 2 || len(tasks.calls) != 0 {
		t.Fatalf("restart: %v started=%d calls=%v", err, repo.started, tasks.calls)
	}
}

func TestBuildLaunchViewNextAndBlocked(t *testing.T) {
	start := day(2026, 12, 15)
	v := BuildLaunchView(domain.LaunchGuide{ID: 1, StartDate: start}, stepsFrom(start, 2), start.AddDate(0, 0, 2))
	if v.Done != 2 || v.Next != 3 || v.Late != 0 || v.ReviewReady {
		t.Fatalf("view: %+v", v)
	}
	states := []string{"done", "done", "next", "blocked", "blocked", "blocked", "blocked"}
	for i, d := range v.Days {
		if d.State != states[i] {
			t.Errorf("day %d state %q, want %q", i+1, d.State, states[i])
		}
	}
	if v.Days[5].BlockedBy != 3 || !v.Days[2].IsToday {
		t.Errorf("blocked-by %d today %v", v.Days[5].BlockedBy, v.Days[2].IsToday)
	}
}

func TestReopeningAPrerequisiteMovesNext(t *testing.T) {
	start := day(2026, 12, 15)
	steps := stepsFrom(start, 4)
	steps[1].Status = domain.TaskTodo // day 2 reopened
	v := BuildLaunchView(domain.LaunchGuide{StartDate: start}, steps, start)
	if v.Next != 2 || v.Days[3].State != LaunchDayDone || v.Days[4].State != LaunchDayBlocked {
		t.Fatalf("next %d states %q %q", v.Next, v.Days[3].State, v.Days[4].State)
	}
}

func TestLaunchFinishRefusesBlockedDay(t *testing.T) {
	start := day(2026, 12, 15)
	repo := &fakeLaunchRepo{guide: domain.LaunchGuide{ID: 1, StartDate: start}, steps: stepsFrom(start, 1)}
	s, tasks, ctx := newLaunchSvc(t, repo, time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC), "UTC")
	if err := s.Finish(ctx, 1, 4); !errors.Is(err, ErrLaunchBlocked) {
		t.Fatalf("day 4 while day 2 open: %v", err)
	}
	if len(tasks.calls) != 0 {
		t.Fatalf("a blocked day touched a task: %v", tasks.calls)
	}
	if err := s.Finish(ctx, 1, 2); err != nil || len(tasks.calls) != 1 || tasks.calls[0] != "done:2" {
		t.Fatalf("day 2: %v %v", err, tasks.calls)
	}
	// Finishing a day that is already done changes nothing.
	if err := s.Finish(ctx, 1, 1); err != nil || len(tasks.calls) != 1 {
		t.Fatalf("day 1 again: %v %v", err, tasks.calls)
	}
	if err := s.Finish(ctx, 1, 8); !errors.Is(err, repository.ErrNotFound) {
		t.Fatalf("day 8: %v", err)
	}
}

func TestLaunchMissingTaskBlocksLaterDays(t *testing.T) {
	start := day(2026, 12, 15)
	steps := stepsFrom(start, 0)
	steps = append(steps[:1], steps[2:]...) // day 2's task was deleted
	repo := &fakeLaunchRepo{guide: domain.LaunchGuide{ID: 1, StartDate: start}, steps: steps}
	s, _, ctx := newLaunchSvc(t, repo, time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC), "UTC")
	v, _ := s.Overview(ctx, 1)
	if v.Missing != 1 || v.Days[1].State != LaunchDayBlocked || v.Next != 1 {
		t.Fatalf("view: missing=%d day2=%q next=%d", v.Missing, v.Days[1].State, v.Next)
	}
	if err := s.Finish(ctx, 1, 2); !errors.Is(err, ErrLaunchBlocked) {
		t.Fatalf("finish missing: %v", err)
	}
}

// The workspace time zone decides the day, not UTC: at 23:30 in Los Angeles
// on Dec 15 it is already Dec 16 in UTC.
func TestLaunchDayBoundaryUsesWorkspaceZone(t *testing.T) {
	start := day(2026, 12, 15)
	la, err := time.LoadLocation("America/Los_Angeles")
	if err != nil {
		t.Skip("no tzdata:", err)
	}
	repo := &fakeLaunchRepo{guide: domain.LaunchGuide{ID: 1, StartDate: start}, steps: stepsFrom(start, 0)}
	for _, tc := range []struct {
		name     string
		now      time.Time
		today    time.Time
		late     int
		dayOneIs string
	}{
		{"just before local midnight", time.Date(2026, 12, 16, 7, 59, 0, 0, time.UTC), day(2026, 12, 15), 0, "today"},
		{"local midnight", time.Date(2026, 12, 16, 8, 0, 0, 0, time.UTC), day(2026, 12, 16), 1, "behind"},
		{"two days on", time.Date(2026, 12, 17, 20, 0, 0, 0, time.UTC), day(2026, 12, 17), 2, "behind"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _, _ := newLaunchSvc(t, repo, tc.now, "UTC")                                 // service fallback is UTC...
			ctx := config.WithBusinessLocation(context.Background(), "America/Los_Angeles") // ...the workspace zone wins
			v, err := s.Overview(ctx, 1)
			if err != nil {
				t.Fatal(err)
			}
			if !v.Today.Equal(tc.today) || v.Late != tc.late {
				t.Fatalf("today %v late %d, want %v %d", v.Today, v.Late, tc.today, tc.late)
			}
			if tc.dayOneIs == "today" && !v.Days[0].IsToday || tc.dayOneIs == "behind" && !v.Days[0].Late {
				t.Fatalf("day 1: %+v", v.Days[0])
			}
		})
	}
	_ = la
}

func TestLaunchResumeOnlyWhenBehindAndNeverCreates(t *testing.T) {
	start := day(2026, 12, 15)
	repo := &fakeLaunchRepo{guide: domain.LaunchGuide{ID: 4, StartDate: start}, steps: stepsFrom(start, 1)}
	// On time: nothing to move.
	s, _, ctx := newLaunchSvc(t, repo, time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC), "UTC")
	if n, err := s.Resume(ctx, 1); err != nil || n != 0 || !repo.rescheduled.IsZero() {
		t.Fatalf("on time: %d %v %v", n, err, repo.rescheduled)
	}
	// Three days behind: unfinished days restart at today.
	s, _, ctx = newLaunchSvc(t, repo, time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC), "UTC")
	if n, err := s.Resume(ctx, 1); err != nil || n != 3 || !repo.rescheduled.Equal(day(2026, 12, 20)) {
		t.Fatalf("behind: %d %v %v", n, err, repo.rescheduled)
	}
	if repo.started != 0 {
		t.Fatalf("resume must not start or create tasks, started=%d", repo.started)
	}
}

func TestLaunchNotesLimits(t *testing.T) {
	start := day(2026, 12, 15)
	repo := &fakeLaunchRepo{guide: domain.LaunchGuide{ID: 1, StartDate: start}, steps: stepsFrom(start, 0)}
	s, _, ctx := newLaunchSvc(t, repo, time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC), "UTC")
	if err := s.SaveNotes(ctx, 1, 1, "  Bakers near me  "); err != nil || repo.notes[1] != "Bakers near me" {
		t.Fatalf("save: %v %q", err, repo.notes[1])
	}
	long := make([]rune, TaskNotesMax+1)
	for i := range long {
		long[i] = 'x'
	}
	if err := s.SaveNotes(ctx, 1, 1, string(long)); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("long notes: %v", err)
	}
	if err := s.SaveNotes(ctx, 1, 0, "x"); !errors.Is(err, repository.ErrNotFound) {
		t.Fatalf("day 0: %v", err)
	}
}

func TestLaunchReviewHandoff(t *testing.T) {
	start := day(2026, 12, 15)
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	repo := &fakeLaunchRepo{guide: domain.LaunchGuide{ID: 1, StartDate: start}, steps: stepsFrom(start, 6)}
	s, _, ctx := newLaunchSvc(t, repo, now, "UTC")

	if err := s.Review(ctx, 1, 9, "Two orders", domain.LaunchContinue, ""); !errors.Is(err, repository.ErrLaunchUnfinished) {
		t.Fatalf("before day seven: %v", err)
	}
	repo.steps = stepsFrom(start, 7)
	for _, bad := range [][3]string{{"", "continue", ""}, {"x", "maybe", ""}, {"x", "", ""}} {
		if err := s.Review(ctx, 1, 9, bad[0], bad[1], bad[2]); !errors.Is(err, ErrInvalidInput) {
			t.Errorf("review %v: %v", bad, err)
		}
	}
	if repo.reviewCalls != 0 {
		t.Fatal("invalid reviews reached the repository")
	}
	for decision, wantFollowUp := range map[string]bool{"continue": true, "change": true, "stop": false} {
		repo.reviewed = nil
		if err := s.Review(ctx, 1, 9, "Two orders, one reply", decision, "why"); err != nil {
			t.Fatalf("%s: %v", decision, err)
		}
		if got := repo.reviewed != nil; got != wantFollowUp {
			t.Errorf("%s: follow-up task = %v, want %v", decision, got, wantFollowUp)
		}
		if repo.reviewed != nil && !repo.reviewed.Due.Equal(day(2026, 12, 29)) {
			t.Errorf("%s: follow-up due %v", decision, repo.reviewed.Due)
		}
	}
	// A recorded review cannot be recorded or reopened again.
	repo.guide.Decision = domain.LaunchStop
	if err := s.Review(ctx, 1, 9, "again", domain.LaunchContinue, ""); !errors.Is(err, repository.ErrLaunchReviewed) {
		t.Fatalf("second review: %v", err)
	}
	if err := s.Reopen(ctx, 1, 7); !errors.Is(err, ErrLaunchClosed) {
		t.Fatalf("reopen after review: %v", err)
	}
}

func TestLaunchOverviewWithoutGuide(t *testing.T) {
	repo := &fakeLaunchRepo{none: true}
	s, _, ctx := newLaunchSvc(t, repo, time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC), "UTC")
	v, err := s.Overview(ctx, 1)
	if err != nil || v.Started {
		t.Fatalf("overview: %+v %v", v, err)
	}
	if _, err := s.Overview(ctx, 0); !errors.Is(err, ErrNoWorkspace) {
		t.Fatalf("no workspace: %v", err)
	}
}

func TestLaunchCancelledDayHasItsOwnStateAndRestores(t *testing.T) {
	start := day(2026, 12, 15)
	steps := stepsFrom(start, 1)
	steps[1].Status = domain.TaskCancelled
	repo := &fakeLaunchRepo{guide: domain.LaunchGuide{ID: 1, StartDate: start}, steps: steps}
	s, tasks, ctx := newLaunchSvc(t, repo, time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC), "UTC")
	v, _ := s.Overview(ctx, 1)
	if v.Next != 2 || v.Days[1].State != LaunchDayCancelled || v.Days[2].State != LaunchDayBlocked {
		t.Fatalf("view: next=%d %q %q", v.Next, v.Days[1].State, v.Days[2].State)
	}
	if err := s.Finish(ctx, 1, 2); !errors.Is(err, ErrLaunchCancelled) || len(tasks.calls) != 0 {
		t.Fatalf("finish cancelled: %v %v", err, tasks.calls)
	}
	// Restoring is a reopen, which the board allows for a cancelled task.
	if err := s.Reopen(ctx, 1, 2); err != nil || len(tasks.calls) != 1 || tasks.calls[0] != "reopen:2" {
		t.Fatalf("restore: %v %v", err, tasks.calls)
	}
}

func TestLaunchSubmittedDayIsNotReportedDone(t *testing.T) {
	start := day(2026, 12, 15)
	steps := stepsFrom(start, 0)
	repo := &fakeLaunchRepo{guide: domain.LaunchGuide{ID: 1, StartDate: start}, steps: steps}
	s, _, ctx := newLaunchSvc(t, repo, time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC), "UTC")

	// Finishing a task that needs a check leaves it "submitted".
	s.tasks = submitOnDone{repo: repo}
	if err := s.Finish(ctx, 1, 1); !errors.Is(err, ErrLaunchSubmitted) {
		t.Fatalf("finish needing a check: %v", err)
	}
	v, _ := s.Overview(ctx, 1)
	if v.Done != 0 || v.Next != 1 || v.Days[0].State != LaunchDaySubmitted || v.Days[1].State != LaunchDayBlocked {
		t.Fatalf("view: done=%d next=%d %q %q", v.Done, v.Next, v.Days[0].State, v.Days[1].State)
	}
	// Retrying while it waits does not touch the task again.
	if err := s.Finish(ctx, 1, 1); !errors.Is(err, ErrLaunchSubmitted) {
		t.Fatalf("retry: %v", err)
	}
	// Reopening while it waits for a manager says so, and touches nothing.
	if err := s.Reopen(ctx, 1, 1); !errors.Is(err, ErrLaunchSubmitted) || errors.Is(err, ErrTaskClosed) {
		t.Fatalf("reopen submitted: %v", err)
	}
	// Once a manager approves it, the week moves on.
	repo.steps[0].Status = domain.TaskDone
	if v, _ = s.Overview(ctx, 1); v.Done != 1 || v.Next != 2 {
		t.Fatalf("after approval: done=%d next=%d", v.Done, v.Next)
	}
}

type submitOnDone struct{ repo *fakeLaunchRepo }

func (f submitOnDone) ApplyAction(_ context.Context, _, id int, _ string) error {
	for i := range f.repo.steps {
		if f.repo.steps[i].TaskID == id {
			f.repo.steps[i].Status = domain.TaskSubmitted
		}
	}
	return nil
}
