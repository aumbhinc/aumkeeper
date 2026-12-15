package repository

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5/pgxpool"
)

func launchSeeds() []LaunchSeed {
	var out []LaunchSeed
	for _, info := range domain.LaunchSteps {
		out = append(out, LaunchSeed{Day: info.Day, Title: info.Title})
	}
	return out
}

// Integration test: runs only when TEST_DATABASE_URL points at a disposable
// database with migrations applied.
func TestLaunchRepositoryIntegration(t *testing.T) {
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		t.Fatal(err)
	}
	// A session time zone far from UTC must not shift the dates.
	cfg.ConnConfig.RuntimeParams["timezone"] = "Pacific/Kiritimati"
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if _, err := pool.Exec(ctx, "TRUNCATE launch_guide_steps, launch_guides, tasks, users, workspaces RESTART IDENTITY CASCADE"); err != nil {
		t.Fatal(err)
	}
	repos := New(pool)
	repo := NewLaunchRepository(repos)
	tasks := NewTaskRepository(repos)
	ws := newWorkspace(t, ctx, pool, "launch@example.com")
	other := newWorkspace(t, ctx, pool, "launch-other@example.com")
	member, err := NewAccountRepository(repos).UpsertUser(ctx, "launch-member@example.com")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "INSERT INTO workspace_members (workspace_id, user_id, role) VALUES ($1, $2, 'member')", ws.ID, member.ID); err != nil {
		t.Fatal(err)
	}
	start := time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC)
	count := func(q string, args ...any) int {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx, q, args...).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	// A member cannot start it; nothing is created.
	if _, err := repo.Start(ctx, ws.ID, member.ID, start, launchSeeds()); !errors.Is(err, ErrLaunchForbidden) {
		t.Fatalf("member start: %v", err)
	}
	if n := count("SELECT count(*) FROM tasks"); n != 0 {
		t.Fatalf("member start made %d tasks", n)
	}

	g, err := repo.Start(ctx, ws.ID, ws.CreatedBy, start, launchSeeds())
	if err != nil {
		t.Fatal(err)
	}
	// Retry: the same guide, still seven tasks, none duplicated.
	g2, err := repo.Start(ctx, ws.ID, ws.CreatedBy, start.AddDate(0, 0, 3), launchSeeds())
	if err != nil || g2.ID != g.ID || !g2.StartDate.Equal(start) {
		t.Fatalf("restart: %+v %v", g2, err)
	}
	if n := count("SELECT count(*) FROM tasks WHERE workspace_id = $1", ws.ID); n != 7 {
		t.Fatalf("tasks after retry: %d", n)
	}
	_, steps, err := repo.Latest(ctx, ws.ID)
	if err != nil || len(steps) != 7 {
		t.Fatalf("steps: %d %v", len(steps), err)
	}
	for i, s := range steps {
		want := start.AddDate(0, 0, i)
		if s.Day != i+1 || s.Due == nil || !s.Due.Equal(want) {
			t.Fatalf("step %d: %+v want due %v", i+1, s, want)
		}
	}

	// Another workspace sees nothing, and cannot touch these days.
	if _, _, err := repo.Latest(ctx, other.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("other workspace latest: %v", err)
	}
	if err := repo.SetNotes(ctx, other.ID, g.ID, 1, "stolen"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("other workspace notes: %v", err)
	}
	if n, err := repo.Reschedule(ctx, other.ID, g.ID, start); err != nil || n != 0 {
		t.Fatalf("other workspace resume: %d %v", n, err)
	}
	if err := repo.Review(ctx, other.ID, g.ID, other.CreatedBy, "x", "stop", "", nil); !errors.Is(err, ErrNotFound) {
		t.Fatalf("other workspace review: %v", err)
	}

	// Notes live on the task, so the board shows them.
	if err := repo.SetNotes(ctx, ws.ID, g.ID, 2, "Bakers within 5 miles"); err != nil {
		t.Fatal(err)
	}
	task, err := tasks.Get(ctx, ws.ID, steps[1].TaskID)
	if err != nil || task.Notes != "Bakers within 5 miles" {
		t.Fatalf("task notes: %+v %v", task, err)
	}

	// Days 1 and 2 done; then it is Dec 20. Resume moves days 3 to 7 to
	// Dec 20 to 24, creates nothing and is stable when repeated.
	for _, d := range []int{0, 1} {
		if err := tasks.SetStatus(ctx, ws.ID, steps[d].TaskID, domain.TaskDone, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	today := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	if n, err := repo.Reschedule(ctx, ws.ID, g.ID, today); err != nil || n != 5 {
		t.Fatalf("resume: %d %v", n, err)
	}
	if n, err := repo.Reschedule(ctx, ws.ID, g.ID, today); err != nil || n != 0 {
		t.Fatalf("second resume: %d %v", n, err)
	}
	_, steps, _ = repo.Latest(ctx, ws.ID)
	if !steps[0].Due.Equal(start) || !steps[2].Due.Equal(today) || !steps[6].Due.Equal(today.AddDate(0, 0, 4)) {
		t.Fatalf("dates after resume: %v %v %v", steps[0].Due, steps[2].Due, steps[6].Due)
	}
	// Resume never re-dates a submitted or cancelled day.
	if err := tasks.SetStatus(ctx, ws.ID, steps[5].TaskID, domain.TaskSubmitted, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := tasks.SetStatus(ctx, ws.ID, steps[6].TaskID, domain.TaskCancelled, time.Now()); err != nil {
		t.Fatal(err)
	}
	later := today.AddDate(0, 0, 3)
	if _, err := repo.Reschedule(ctx, ws.ID, g.ID, later); err != nil {
		t.Fatal(err)
	}
	_, steps2, _ := repo.Latest(ctx, ws.ID)
	if !steps2[2].Due.Equal(later) || !steps2[5].Due.Equal(*steps[5].Due) || !steps2[6].Due.Equal(*steps[6].Due) {
		t.Fatalf("closed days were re-dated: %v %v %v", steps2[2].Due, steps2[5].Due, steps2[6].Due)
	}
	if _, err := pool.Exec(ctx, "UPDATE tasks SET status = 'todo' WHERE workspace_id = $1 AND id = ANY($2)", ws.ID, []int{steps[5].TaskID, steps[6].TaskID}); err != nil {
		t.Fatal(err)
	}
	if n := count("SELECT count(*) FROM tasks WHERE workspace_id = $1", ws.ID); n != 7 {
		t.Fatalf("resume changed the task count to %d", n)
	}

	// A day deleted from the board is restored by starting again, with its
	// own date, and nothing else is duplicated.
	if err := tasks.Delete(ctx, ws.ID, steps[4].TaskID); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.Start(ctx, ws.ID, ws.CreatedBy, today, launchSeeds()); err != nil {
		t.Fatal(err)
	}
	_, steps, _ = repo.Latest(ctx, ws.ID)
	if len(steps) != 7 || count("SELECT count(*) FROM tasks WHERE workspace_id = $1", ws.ID) != 7 {
		t.Fatalf("after restore: %d steps", len(steps))
	}

	// The review needs all seven days done.
	if err := repo.Review(ctx, ws.ID, g.ID, ws.CreatedBy, "Two orders", "continue", "", nil); !errors.Is(err, ErrLaunchUnfinished) {
		t.Fatalf("early review: %v", err)
	}
	for _, s := range steps[2:] {
		if err := tasks.SetStatus(ctx, ws.ID, s.TaskID, domain.TaskDone, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	if err := repo.Review(ctx, ws.ID, g.ID, member.ID, "Two orders", "continue", "", nil); !errors.Is(err, ErrLaunchForbidden) {
		t.Fatalf("member review: %v", err)
	}
	follow := &LaunchFollowUp{Title: "Weekly review: next week", Notes: "Decision: continue.", Due: today.AddDate(0, 0, 7)}
	if err := repo.Review(ctx, ws.ID, g.ID, ws.CreatedBy, "Two orders", "continue", "Good start", follow); err != nil {
		t.Fatal(err)
	}
	// A retry records nothing and makes no second follow-up task.
	if err := repo.Review(ctx, ws.ID, g.ID, ws.CreatedBy, "Changed my mind", "stop", "", follow); !errors.Is(err, ErrLaunchReviewed) {
		t.Fatalf("second review: %v", err)
	}
	if n := count("SELECT count(*) FROM tasks WHERE workspace_id = $1", ws.ID); n != 8 {
		t.Fatalf("tasks after review: %d", n)
	}
	done, _, err := repo.Latest(ctx, ws.ID)
	if err != nil || done.Decision != "continue" || done.Outcome != "Two orders" || done.ReviewTaskID == 0 || done.ReviewedAt == nil {
		t.Fatalf("recorded review: %+v %v", done, err)
	}

	// A finished guide lets the next week start fresh.
	g3, err := repo.Start(ctx, ws.ID, ws.CreatedBy, today.AddDate(0, 0, 8), launchSeeds())
	if err != nil || g3.ID == g.ID {
		t.Fatalf("new guide: %+v %v", g3, err)
	}
}
