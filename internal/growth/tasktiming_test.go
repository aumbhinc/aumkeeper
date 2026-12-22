package growth_test

// Task timing for Operation Aum Direct (#1224): only allowed values are
// stored, medians come from finished runs, and learning pairs each
// participant's first and second attempts. The database test runs in a
// rolled-back transaction. Skipped without TEST_DATABASE_URL; CI sets it.

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	migrations "aumkeeper/db"
	"aumkeeper/internal/growth"
)

func TestTaskRunValidate(t *testing.T) {
	ok := growth.TaskRun{Participant: "P1", Task: "change-price", Method: "dashboard", Attempt: 1, Duration: time.Second}
	if err := ok.Validate(); err != nil {
		t.Fatalf("valid run: %v", err)
	}
	for name, mut := range map[string]func(*growth.TaskRun){
		"name as participant": func(r *growth.TaskRun) { r.Participant = "Maria" },
		"email":               func(r *growth.TaskRun) { r.Participant = "a@b.co" },
		"long code":           func(r *growth.TaskRun) { r.Participant = "P1234" },
		"unknown task":        func(r *growth.TaskRun) { r.Task = "delete-store" },
		"unknown method":      func(r *growth.TaskRun) { r.Method = "api" },
		"third attempt":       func(r *growth.TaskRun) { r.Attempt = 3 },
		"negative time":       func(r *growth.TaskRun) { r.Duration = -time.Second },
		"over an hour":        func(r *growth.TaskRun) { r.Duration = 2 * time.Hour },
		"negative taps":       func(r *growth.TaskRun) { r.Taps = -1 },
		"too many errors":     func(r *growth.TaskRun) { r.Errors = 1001 },
	} {
		r := ok
		mut(&r)
		if err := r.Validate(); !errors.Is(err, growth.ErrInvalidRun) {
			t.Errorf("%s: got %v, want ErrInvalidRun", name, err)
		}
	}
	if len(growth.Tasks) != 7 {
		t.Errorf("benchmark tasks = %d, want the seven in #1223", len(growth.Tasks))
	}
}

func TestTaskReportMedians(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if err := migrations.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `DELETE FROM task_timing_runs`); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 22, 16, 0, 0, 0, time.UTC)
	rec := func(p, task string, attempt int, finished bool, secs, taps, errs int) {
		t.Helper()
		if err := growth.RecordTaskRun(ctx, tx, now, growth.TaskRun{Participant: p, Task: task, Method: "dashboard",
			Attempt: attempt, Finished: finished, Duration: time.Duration(secs) * time.Second, Taps: taps, Errors: errs}); err != nil {
			t.Fatal(err)
		}
	}
	// Change a price: three people; P3 gives up. P1 and P2 try twice.
	rec("P1", "change-price", 1, true, 40, 12, 1)
	rec("P1", "change-price", 2, true, 20, 8, 0)
	rec("P2", "change-price", 1, true, 60, 14, 0)
	rec("P2", "change-price", 2, true, 45, 10, 0)
	rec("P3", "change-price", 1, false, 300, 50, 4)
	// Hide a sold-out item: one finished attempt.
	rec("P1", "hide-sold-out", 1, true, 15, 5, 0)
	// A refused run stores nothing.
	if err := growth.RecordTaskRun(ctx, tx, now, growth.TaskRun{Participant: "Ann", Task: "fix-name", Method: "dashboard", Attempt: 1}); !errors.Is(err, growth.ErrInvalidRun) {
		t.Fatalf("invalid run: %v", err)
	}

	rows, err := growth.TaskReport(ctx, tx)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 || rows[0].Task != "change-price" || rows[1].Task != "hide-sold-out" {
		t.Fatalf("rows = %+v", rows)
	}
	cp := rows[0]
	if cp.Runs != 5 || cp.Finished != 4 || cp.Abandoned != 1 || cp.Participants != 3 || cp.Errors != 5 || cp.Completion() != 80 {
		t.Errorf("counts = %+v", cp)
	}
	// Finished times 20, 40, 45, 60 → 42.5; taps 8, 10, 12, 14 → 11.
	if cp.MedianSeconds != 42.5 || cp.MedianTaps != 11 {
		t.Errorf("medians = %v s, %v taps", cp.MedianSeconds, cp.MedianTaps)
	}
	// Learning: P1 20/40 = 0.5, P2 45/60 = 0.75 → 0.625.
	if cp.Learning != 0.625 {
		t.Errorf("learning = %v", cp.Learning)
	}
	if h := rows[1]; h.MedianSeconds != 15 || h.Learning != 0 || h.Label != "Hide a sold-out item" {
		t.Errorf("hide row = %+v", h)
	}
	// Retention: a run older than TaskTimingRetentionDays is deleted when
	// the next run is recorded (review of #1284).
	old := now.AddDate(0, 0, -growth.TaskTimingRetentionDays-1)
	if _, err := tx.Exec(ctx, `UPDATE task_timing_runs SET recorded_at = $1 WHERE task = 'hide-sold-out'`, old); err != nil {
		t.Fatal(err)
	}
	rec("P4", "fix-name", 1, true, 10, 3, 0)
	var left int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM task_timing_runs WHERE task = 'hide-sold-out'`).Scan(&left); err != nil {
		t.Fatal(err)
	}
	if left != 0 {
		t.Errorf("runs older than %d days kept: %d", growth.TaskTimingRetentionDays, left)
	}
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM task_timing_runs`).Scan(&left); err != nil || left != 6 {
		t.Errorf("recent runs = %d, want 6 (%v)", left, err)
	}

	// Nothing that could name a person is stored.
	var cols []string
	r2, err := tx.Query(ctx, `SELECT column_name FROM information_schema.columns WHERE table_name = 'task_timing_runs' ORDER BY ordinal_position`)
	if err != nil {
		t.Fatal(err)
	}
	for r2.Next() {
		var c string
		if err := r2.Scan(&c); err != nil {
			t.Fatal(err)
		}
		cols = append(cols, c)
	}
	for _, c := range cols {
		switch c {
		case "id", "participant", "task", "method", "attempt", "outcome", "duration_ms", "taps", "errors", "recorded_at":
		default:
			t.Errorf("unexpected column %q in task_timing_runs", c)
		}
	}
}
