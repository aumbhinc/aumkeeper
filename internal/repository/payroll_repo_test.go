package repository

import (
	"context"
	"errors"
	"os"
	"sync"
	"testing"
	"time"

	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Integration test: runs only when TEST_DATABASE_URL points at a disposable
// database with migrations applied. Never point it at production.
func TestPayrollRepositoryIntegration(t *testing.T) {
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if _, err := pool.Exec(ctx, "TRUNCATE payroll_lines, payroll_runs, ledger_entries, staff, users, workspaces RESTART IDENTITY CASCADE"); err != nil {
		t.Fatal(err)
	}
	ws := newWorkspace(t, ctx, pool, "a@example.com")
	other := newWorkspace(t, ctx, pool, "b@example.com")

	var annID int
	if err := pool.QueryRow(ctx, `INSERT INTO staff (workspace_id, first_name, last_name, job_role, email, wage, payment_frequency, status)
		VALUES ($1, 'Ann', 'Lee', 'Cashier', 'ann@x.co', 18.50, 'hourly', 'active') RETURNING id`, ws.ID).Scan(&annID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO staff (workspace_id, first_name, last_name, job_role, email, status)
		VALUES ($1, 'Zed', 'X', 'Cook', 'z@x.co', 'active')`, other.ID); err != nil {
		t.Fatal(err)
	}

	repo := NewPayrollRepository(New(pool))
	staff, err := repo.StaffPay(ctx, ws.ID)
	if err != nil || len(staff) != 1 || staff[0] != (domain.StaffPay{ID: annID, Name: "Ann Lee", Status: "active", Wage: 18.5, Frequency: "hourly"}) {
		t.Fatalf("staff pay: %v %+v", err, staff)
	}

	d := func(day int) time.Time { return time.Date(2026, 12, day, 0, 0, 0, 0, time.UTC) }
	run := domain.PayrollRun{WorkspaceID: ws.ID, PeriodStart: d(7), PeriodEnd: d(13), TotalGross: 795.5, Lines: []domain.PayrollLine{
		{StaffID: annID, Name: "Ann Lee", PayType: "hourly", Rate: 18.5, RegularHours: 40, OvertimeHours: 2, Gross: 795.5},
	}}
	saved, err := repo.Create(ctx, run, 0)
	if err != nil || saved.ID == 0 || saved.Status != "draft" {
		t.Fatalf("create: %v %+v", err, saved)
	}
	if _, err := repo.Create(ctx, run, 0); !errors.Is(err, ErrDuplicate) {
		t.Fatalf("same period twice: %v", err)
	}

	list, err := repo.List(ctx, ws.ID, 10)
	if err != nil || len(list) != 1 || len(list[0].Lines) != 1 || list[0].Lines[0] != run.Lines[0] || list[0].Weeks() != 1 {
		t.Fatalf("list: %v %+v", err, list)
	}
	if l, _ := repo.List(ctx, other.ID, 10); len(l) != 0 {
		t.Fatal("other workspace must not see the run")
	}

	if err := repo.MarkPaid(ctx, other.ID, saved.ID, d(14)); !errors.Is(err, ErrNotFound) {
		t.Fatalf("other workspace mark paid: %v", err)
	}
	if err := repo.DeleteDraft(ctx, other.ID, saved.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("foreign draft deletion: %v", err)
	}
	if foreign, err := repo.StaffPay(ctx, other.ID); err != nil || len(foreign) != 1 || foreign[0].ID == annID {
		t.Fatal("foreign payroll staff list is not isolated")
	}
	if own, err := repo.List(ctx, ws.ID, 10); err != nil || len(own) != 1 || own[0].Status != "draft" || own[0].TotalGross != 795.5 {
		t.Fatal("foreign mutation changed owner payroll")
	}
	if err := repo.MarkPaid(ctx, ws.ID, saved.ID, d(14)); err != nil {
		t.Fatal(err)
	}
	if err := repo.MarkPaid(ctx, ws.ID, saved.ID, d(14)); !errors.Is(err, ErrStatusChange) {
		t.Fatalf("mark paid twice: %v", err)
	}
	if err := repo.DeleteDraft(ctx, ws.ID, saved.ID); !errors.Is(err, ErrStatusChange) {
		t.Fatalf("delete paid run: %v", err)
	}

	// The paid run is a Payroll expense in the ledger.
	entries, err := NewLedgerRepository(New(pool)).List(ctx, ws.ID, d(1), d(31))
	if err != nil || len(entries) != 1 {
		t.Fatalf("ledger: %v %+v", err, entries)
	}
	e := entries[0]
	if !e.FromPayroll() || e.Kind != "expense" || e.Category != "Payroll" || e.Amount != 795.5 || !e.Date.Equal(d(14)) ||
		e.Description != "Pay run Dec 7 – Dec 13, 2026" {
		t.Fatalf("ledger entry: %+v", e)
	}

	// Deleting staff keeps the run's lines.
	if _, err := pool.Exec(ctx, "DELETE FROM staff WHERE id = $1", annID); err != nil {
		t.Fatal(err)
	}
	if list, _ := repo.List(ctx, ws.ID, 10); len(list[0].Lines) != 1 || list[0].Lines[0].StaffID != 0 || list[0].Lines[0].Name != "Ann Lee" {
		t.Fatalf("after deleting staff: %+v", list[0].Lines)
	}

	// Drafts can be deleted.
	run.PeriodStart, run.PeriodEnd = d(14), d(20)
	run.Lines[0].StaffID = 0 // Ann was deleted above
	draft, err := repo.Create(ctx, run, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.DeleteDraft(ctx, ws.ID, draft.ID); err != nil {
		t.Fatal(err)
	}
	if list, _ := repo.List(ctx, ws.ID, 10); len(list) != 1 {
		t.Fatalf("after delete: %d runs", len(list))
	}
}

func payrollTestPool(t *testing.T) (context.Context, *pgxpool.Pool) {
	t.Helper()
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if _, err := pool.Exec(ctx, "TRUNCATE payroll_lines, payroll_runs, ledger_entries, staff, users, workspaces RESTART IDENTITY CASCADE"); err != nil {
		t.Fatal(err)
	}
	return ctx, pool
}

func TestPayrollCreateRejectsOverlappingRuns(t *testing.T) {
	ctx, pool := payrollTestPool(t)
	ws := newWorkspace(t, ctx, pool, "a@example.com")
	other := newWorkspace(t, ctx, pool, "b@example.com")
	repo := NewPayrollRepository(New(pool))

	d := func(year int, month time.Month, day int) time.Time {
		return time.Date(year, month, day, 0, 0, 0, 0, time.UTC)
	}
	run := func(workspaceID int, start, end time.Time) domain.PayrollRun {
		return domain.PayrollRun{WorkspaceID: workspaceID, PeriodStart: start, PeriodEnd: end}
	}

	if _, err := repo.Create(ctx, run(ws.ID, d(2026, 1, 5), d(2026, 1, 18)), 0); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name       string
		start, end time.Time
		want       error
	}{
		{"second week of the run", d(2026, 1, 12), d(2026, 1, 18), ErrPayRunOverlap},
		{"week before, running into the run", d(2025, 12, 29), d(2026, 1, 11), ErrPayRunOverlap},
		{"same start", d(2026, 1, 5), d(2026, 1, 11), ErrDuplicate},
	} {
		if _, err := repo.Create(ctx, run(ws.ID, c.start, c.end), 0); !errors.Is(err, c.want) {
			t.Errorf("%s: got %v, want %v", c.name, err, c.want)
		}
	}
	if _, err := repo.Create(ctx, run(ws.ID, d(2026, 1, 19), d(2026, 1, 25)), 0); err != nil {
		t.Errorf("adjacent run: %v", err)
	}
	if _, err := repo.Create(ctx, run(other.ID, d(2026, 1, 12), d(2026, 1, 18)), 0); err != nil {
		t.Errorf("same dates in another workspace: %v", err)
	}

	for id, want := range map[int]int{ws.ID: 2, other.ID: 1} {
		list, err := repo.List(ctx, id, 10)
		if err != nil || len(list) != want {
			t.Errorf("workspace %d: %d runs, %v; want %d", id, len(list), err, want)
		}
	}
}

func TestPayrollCreateConcurrentOverlap(t *testing.T) {
	ctx, pool := payrollTestPool(t)
	ws := newWorkspace(t, ctx, pool, "a@example.com")
	repo := NewPayrollRepository(New(pool))

	runs := []domain.PayrollRun{
		{WorkspaceID: ws.ID, PeriodStart: time.Date(2026, 1, 5, 0, 0, 0, 0, time.UTC), PeriodEnd: time.Date(2026, 1, 18, 0, 0, 0, 0, time.UTC)},
		{WorkspaceID: ws.ID, PeriodStart: time.Date(2026, 1, 12, 0, 0, 0, 0, time.UTC), PeriodEnd: time.Date(2026, 1, 18, 0, 0, 0, 0, time.UTC)},
	}
	var wg sync.WaitGroup
	results := make([]error, len(runs))
	for i := range runs {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, results[i] = repo.Create(ctx, runs[i], 0)
		}(i)
	}
	wg.Wait()
	if (results[0] == nil) == (results[1] == nil) || !(errors.Is(results[0], ErrPayRunOverlap) || errors.Is(results[1], ErrPayRunOverlap)) {
		t.Errorf("racing saves: %v, %v; want exactly one success and one ErrPayRunOverlap", results[0], results[1])
	}
	if list, err := repo.List(ctx, ws.ID, 10); err != nil || len(list) != 1 {
		t.Errorf("after the race: %d runs, %v; want 1", len(list), err)
	}
}

// TestPayrollCreateOverlapUnderPayPeriodLock queues two overlapping Creates
// behind the pay period lock (#541) and releases them together: the overlap
// check (#582) runs under that one lock, so exactly one run is stored.
func TestPayrollCreateOverlapUnderPayPeriodLock(t *testing.T) {
	ctx, pool := payrollTestPool(t)
	ws := newWorkspace(t, ctx, pool, "a@example.com")
	other := newWorkspace(t, ctx, pool, "b@example.com")
	repo := NewPayrollRepository(New(pool))
	d := func(day int) time.Time { return time.Date(2026, 2, day, 0, 0, 0, 0, time.UTC) }

	hold, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer hold.Rollback(ctx)
	if _, err := hold.Exec(ctx, `SELECT pg_advisory_xact_lock($1, $2)`, PayPeriodLock, ws.ID); err != nil {
		t.Fatal(err)
	}

	// Another workspace's lock is separate: its save does not wait.
	if _, err := repo.Create(ctx, domain.PayrollRun{WorkspaceID: other.ID, PeriodStart: d(2), PeriodEnd: d(15)}, 0); err != nil {
		t.Fatalf("other workspace while the lock is held: %v", err)
	}

	runs := []domain.PayrollRun{
		{WorkspaceID: ws.ID, PeriodStart: d(2), PeriodEnd: d(15)},
		{WorkspaceID: ws.ID, PeriodStart: d(9), PeriodEnd: d(22)},
	}
	done := make(chan error, len(runs))
	for _, run := range runs {
		go func(run domain.PayrollRun) {
			_, err := repo.Create(ctx, run, 0)
			done <- err
		}(run)
	}
	// Wait until both Creates are queued on the lock, and check neither got past it.
	deadline := time.Now().Add(10 * time.Second)
	for {
		var waiting int
		if err := pool.QueryRow(ctx, `
			SELECT count(*) FROM pg_locks
			WHERE locktype = 'advisory' AND NOT granted AND classid::bigint = $1 AND objid::bigint = $2`,
			PayPeriodLock, ws.ID).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting == 2 {
			break
		}
		select {
		case err := <-done:
			t.Fatalf("a Create finished while the pay period lock was held: %v", err)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d Creates waiting on the pay period lock, want 2", waiting)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err := hold.Rollback(ctx); err != nil {
		t.Fatal(err)
	}

	var ok, overlap int
	for range runs {
		select {
		case err := <-done:
			switch {
			case err == nil:
				ok++
			case errors.Is(err, ErrPayRunOverlap):
				overlap++
			default:
				t.Errorf("unexpected error: %v", err)
			}
		case <-time.After(15 * time.Second):
			t.Fatal("a Create still waiting after the lock was released")
		}
	}
	if ok != 1 || overlap != 1 {
		t.Errorf("%d saved, %d refused as overlapping; want 1 and 1", ok, overlap)
	}
	for id, want := range map[int]int{ws.ID: 1, other.ID: 1} {
		if list, err := repo.List(ctx, id, 10); err != nil || len(list) != want {
			t.Errorf("workspace %d: %d runs, %v; want %d", id, len(list), err, want)
		}
	}
}

// MarkPaid refuses any draft with a line that has hours and no pay, however
// old the draft is, and still pays a good old draft (#582).
func TestPayrollMarkPaidRefusesUnpaidHoursOnOldDraft(t *testing.T) {
	ctx, pool := payrollTestPool(t)
	ws := newWorkspace(t, ctx, pool, "a@example.com")
	repo := NewPayrollRepository(New(pool))
	day := func(y int, m time.Month, d int) time.Time { return time.Date(y, m, d, 0, 0, 0, 0, time.UTC) }
	create := func(start time.Time, line domain.PayrollLine) domain.PayrollRun {
		t.Helper()
		run, err := repo.Create(ctx, domain.PayrollRun{WorkspaceID: ws.ID, PeriodStart: start, PeriodEnd: start.AddDate(0, 0, 6),
			TotalGross: line.Gross, Lines: []domain.PayrollLine{line}}, 0)
		if err != nil {
			t.Fatalf("create %v: %v", start, err)
		}
		return run
	}
	unpaid := domain.PayrollLine{Name: "Eve", PayType: "hourly", RegularHours: 8, Note: "No wage set"}
	paid := domain.PayrollLine{Name: "Ann", PayType: "hourly", Rate: 20, RegularHours: 8, Gross: 160}

	bad := create(day(2025, 1, 6), unpaid)
	good := create(day(2025, 1, 13), paid)
	// More than 52 newer runs, so neither old draft is in the newest 52.
	for i := 0; i < 53; i++ {
		create(day(2026, 1, 5).AddDate(0, 0, 7*i), paid)
	}
	if list, _ := repo.List(ctx, ws.ID, 52); len(list) != 52 {
		t.Fatalf("list: %d", len(list))
	}

	if err := repo.MarkPaid(ctx, ws.ID, bad.ID, day(2026, 12, 16)); !errors.Is(err, ErrUnpaidHours) {
		t.Fatalf("old bad draft: want ErrUnpaidHours, got %v", err)
	}
	var status string
	if err := pool.QueryRow(ctx, `SELECT status FROM payroll_runs WHERE id = $1`, bad.ID).Scan(&status); err != nil || status != "draft" {
		t.Fatalf("bad draft status %q, %v", status, err)
	}
	if err := repo.MarkPaid(ctx, ws.ID, good.ID, day(2026, 12, 16)); err != nil {
		t.Fatalf("old good draft: %v", err)
	}
	if err := repo.MarkPaid(ctx, ws.ID, good.ID, day(2026, 12, 17)); !errors.Is(err, ErrStatusChange) {
		t.Fatalf("already paid: want ErrStatusChange, got %v", err)
	}
	if err := repo.MarkPaid(ctx, ws.ID, 999999, day(2026, 12, 16)); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing: want ErrNotFound, got %v", err)
	}
	other := newWorkspace(t, ctx, pool, "b@example.com")
	if err := repo.MarkPaid(ctx, other.ID, bad.ID, day(2026, 12, 16)); !errors.Is(err, ErrNotFound) {
		t.Fatalf("other workspace: want ErrNotFound, got %v", err)
	}
}
