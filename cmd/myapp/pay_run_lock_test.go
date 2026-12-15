package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"aumkeeper/api/handlers"
	"aumkeeper/db"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

// TestPayRunLocksHours traces a cashier's hours from the time clock to a
// paid pay run (#541): an overnight shift is punched once even when the
// buttons are pressed twice, a manager's correction is what payroll prep
// pays, and once a pay run is saved the hours under it can no longer be
// corrected or added to, so the timesheet and the pay run keep matching.
// Deleting a draft unlocks the hours; a paid run never does. Pay periods
// are cut in the business time zone, and one business's pay run does not
// lock another's shifts.
func TestPayRunLocksHours(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ny, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_pay_run_lock")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	repos := repository.New(pool)
	entries := repository.NewTimeEntryRepository(repos)
	payroll := services.NewPayrollService(repository.NewPayrollRepository(repos), entries, ny)

	owner := newAccount(t, ctx, pool, "owner@example.com")
	owner.Role = domain.RoleOwner
	other := newAccount(t, ctx, pool, "other-owner@example.com")
	other.Role = domain.RoleOwner

	num := func(q string, args ...any) int {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx, q, args...).Scan(&n); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		return n
	}
	staff := func(ws int, first string) int {
		return num(`INSERT INTO staff (workspace_id, first_name, last_name, job_role, email, status, wage, payment_frequency)
			VALUES ($1, $2, 'Test', 'Cashier', $2 || '@x.test', 'active', 20, 'hourly') RETURNING id`, ws, first)
	}
	ana := staff(owner.Workspace.ID, "Ana")
	sam := staff(other.Workspace.ID, "Sam")

	// The most recent week that has ended, Monday through Sunday in New York.
	start := payroll.LastFullWeek(ctx)
	local := func(dayOffset, hour, minute int) time.Time {
		return time.Date(start.Year(), start.Month(), start.Day()+dayOffset, hour, minute, 0, 0, ny)
	}
	form := func(v time.Time) string { return v.In(ny).Format("2006-01-02T15:04") }

	h := handlers.NewShiftReviewHandler(render.NewRenderer(loadTemplates(t), false), pool,
		services.NewTimeClockService(repository.NewStaffRepository(repos), entries), ny)
	mux := http.NewServeMux()
	for _, p := range []string{"GET /timesheet/review", "GET /timesheet/shifts/new", "POST /timesheet/shifts/new", "GET /timesheet/shifts/{id}", "POST /timesheet/shifts/{id}"} {
		mux.Handle(p, h)
	}
	post := func(acct domain.Account, path string, f url.Values) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(f.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		asAccount(acct, mux).ServeHTTP(rec, req)
		return rec
	}
	shift := func(id int) (in time.Time, out *time.Time, version int) {
		t.Helper()
		if err := pool.QueryRow(ctx, `SELECT clock_in, clock_out, version FROM time_entries WHERE id = $1`, id).Scan(&in, &out, &version); err != nil {
			t.Fatal(err)
		}
		return
	}
	correct := func(acct domain.Account, id int, in, out time.Time, reason string) *httptest.ResponseRecorder {
		t.Helper()
		_, _, version := shift(id)
		return post(acct, fmt.Sprintf("/timesheet/shifts/%d", id), url.Values{"action": {"correct"}, "version": {fmt.Sprint(version)},
			"clock_in": {form(in)}, "clock_out": {form(out)}, "reason": {reason}})
	}
	add := func(acct domain.Account, staffID int, in, out time.Time) *httptest.ResponseRecorder {
		t.Helper()
		return post(acct, "/timesheet/shifts/new", url.Values{"staff": {fmt.Sprint(staffID)},
			"clock_in": {form(in)}, "clock_out": {form(out)}, "reason": {"Forgot to punch"}})
	}
	anaLine := func(lines []domain.PayrollLine) domain.PayrollLine {
		t.Helper()
		for _, l := range lines {
			if l.StaffID == ana {
				return l
			}
		}
		t.Fatalf("no pay line for Ana in %+v", lines)
		return domain.PayrollLine{}
	}
	preview := func() services.PayPreview {
		t.Helper()
		p, err := payroll.Preview(ctx, owner.Workspace.ID, start, 1)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}

	// Tuesday 10 PM to Wednesday 6:30 AM. Pressing each button twice
	// leaves one shift.
	clockIn, clockOut := local(1, 22, 0), local(2, 6, 30)
	e, err := entries.ClockIn(ctx, owner.Workspace.ID, ana, clockIn)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := entries.ClockIn(ctx, owner.Workspace.ID, ana, clockIn.Add(time.Minute)); !errors.Is(err, repository.ErrAlreadyClockedIn) {
		t.Fatalf("second clock-in: got %v, want ErrAlreadyClockedIn", err)
	}
	if _, err := entries.ClockOut(ctx, owner.Workspace.ID, ana, clockOut); err != nil {
		t.Fatal(err)
	}
	if _, err := entries.ClockOut(ctx, owner.Workspace.ID, ana, clockOut.Add(time.Minute)); !errors.Is(err, repository.ErrNotClockedIn) {
		t.Fatalf("second clock-out: got %v, want ErrNotClockedIn", err)
	}
	if n := num(`SELECT count(*) FROM time_entries WHERE staff_id = $1`, ana); n != 1 {
		t.Fatalf("Ana has %d shifts after repeated punches, want 1", n)
	}
	if p := preview(); anaLine(p.Run.Lines).RegularHours != 8.5 || p.Unreviewed != 1 {
		t.Fatalf("before review: hours %v unreviewed %d, want 8.5 and 1", anaLine(p.Run.Lines).RegularHours, p.Unreviewed)
	}

	// The manager corrects the clock-out to 6:00 AM: payroll prep pays the
	// approved 8 hours at $20.
	if rec := correct(owner, e.ID, clockIn, local(2, 6, 0), "Left at 6, clocked out late"); rec.Code != http.StatusSeeOther {
		t.Fatalf("correction before the pay run: got %d: %s", rec.Code, rec.Body.String())
	}
	p := preview()
	if l := anaLine(p.Run.Lines); l.RegularHours != 8 || l.OvertimeHours != 0 || l.Gross != 160 || p.Unreviewed != 0 || len(p.OpenShifts) != 0 {
		t.Fatalf("preview after correction: %+v unreviewed %d open %v, want 8h, $160, nothing to review", l, p.Unreviewed, p.OpenShifts)
	}

	run, err := payroll.Save(ctx, owner.Workspace.ID, start, 1, owner.User.ID)
	if err != nil {
		t.Fatal(err)
	}
	if run.TotalGross != 160 {
		t.Fatalf("saved run total %v, want 160", run.TotalGross)
	}

	unchanged := func(wantOut time.Time, wantChanges int) {
		t.Helper()
		in, out, _ := shift(e.ID)
		if !in.Equal(clockIn) || out == nil || !out.Equal(wantOut) {
			t.Errorf("shift is %v to %v, want %v to %v", in, out, clockIn, wantOut)
		}
		if n := num(`SELECT count(*) FROM time_entry_changes WHERE entry_id = $1`, e.ID); n != wantChanges {
			t.Errorf("%d change records, want %d", n, wantChanges)
		}
		if n := num(`SELECT count(*) FROM time_entries WHERE staff_id = $1 AND clock_in >= $2`, ana, local(0, 0, 0)); n != 1 {
			t.Errorf("Ana has %d shifts in the period, want 1", n)
		}
	}

	t.Run("a draft pay run locks the hours under it", func(t *testing.T) {
		rec := correct(owner, e.ID, clockIn, local(2, 7, 0), "Stayed an extra hour")
		if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "draft pay run") {
			t.Errorf("correction under a draft: got %d, want 409 naming the draft pay run", rec.Code)
		}
		rec = add(owner, ana, local(3, 9, 0), local(3, 17, 0))
		if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "draft pay run") {
			t.Errorf("missed shift under a draft: got %d, want 409 naming the draft pay run", rec.Code)
		}
		unchanged(local(2, 6, 0), 1)
		if l := anaLine(preview().Run.Lines); l.RegularHours != 8 || l.Gross != 160 {
			t.Errorf("timesheet no longer matches the saved run: %+v", l)
		}
	})

	t.Run("the period is cut in the business time zone", func(t *testing.T) {
		// Sunday 10 PM to midnight New York is Monday morning in UTC, but
		// it belongs to the week before the pay run.
		before := add(owner, ana, local(-1, 22, 0), local(0, 0, 0))
		if before.Code != http.StatusSeeOther {
			t.Fatalf("shift ending as the period starts: got %d: %s", before.Code, before.Body.String())
		}
		id := num(`SELECT id FROM time_entries WHERE staff_id = $1 AND clock_in = $2`, ana, local(-1, 22, 0))
		// Stretching it half an hour into the period is refused.
		if rec := correct(owner, id, local(-1, 22, 0), local(0, 0, 30), "Stayed past midnight"); rec.Code != http.StatusConflict {
			t.Errorf("correction reaching into the period: got %d, want 409", rec.Code)
		}
		if _, out, _ := shift(id); out == nil || !out.Equal(local(0, 0, 0)) {
			t.Errorf("refused correction changed the shift: out %v", out)
		}
	})

	t.Run("another business's shifts are not locked by this pay run", func(t *testing.T) {
		if rec := add(other, sam, local(3, 9, 0), local(3, 17, 0)); rec.Code != http.StatusSeeOther {
			t.Errorf("other business adding a shift in the same week: got %d: %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("deleting the draft unlocks the hours", func(t *testing.T) {
		if err := payroll.DeleteDraft(ctx, owner.Workspace.ID, run.ID); err != nil {
			t.Fatal(err)
		}
		if rec := correct(owner, e.ID, clockIn, local(2, 6, 15), "Left at 6:15"); rec.Code != http.StatusSeeOther {
			t.Fatalf("correction after deleting the draft: got %d: %s", rec.Code, rec.Body.String())
		}
		unchanged(local(2, 6, 15), 2)
	})

	t.Run("a paid pay run locks the hours for good", func(t *testing.T) {
		run, err := payroll.Save(ctx, owner.Workspace.ID, start, 1, owner.User.ID)
		if err != nil {
			t.Fatal(err)
		}
		if run.TotalGross != 165 {
			t.Fatalf("saved run total %v, want 165 for 8.25 hours", run.TotalGross)
		}
		if err := payroll.MarkPaid(ctx, owner.Workspace.ID, run.ID); err != nil {
			t.Fatal(err)
		}
		rec := correct(owner, e.ID, clockIn, local(2, 9, 0), "Padding hours after payday")
		if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "already paid") {
			t.Errorf("correction under a paid run: got %d, want 409 saying it is already paid", rec.Code)
		}
		rec = add(owner, ana, local(4, 9, 0), local(4, 17, 0))
		if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "already paid") {
			t.Errorf("missed shift under a paid run: got %d, want 409 saying it is already paid", rec.Code)
		}
		unchanged(local(2, 6, 15), 2)
		if err := payroll.DeleteDraft(ctx, owner.Workspace.ID, run.ID); !errors.Is(err, services.ErrPayRunPaid) {
			t.Errorf("deleting a paid run: got %v, want ErrPayRunPaid", err)
		}

		// The paid record and the timesheet still agree.
		runs, err := payroll.Runs(ctx, owner.Workspace.ID)
		if err != nil {
			t.Fatal(err)
		}
		if len(runs) != 1 || runs[0].Status != domain.PayrollPaid {
			t.Fatalf("runs %+v, want one paid run", runs)
		}
		paid, now := anaLine(runs[0].Lines), anaLine(preview().Run.Lines)
		if paid.RegularHours != 8.25 || paid.Gross != 165 || now.RegularHours != paid.RegularHours || now.Gross != paid.Gross {
			t.Errorf("paid line %+v, timesheet now %+v: want both 8.25h and $165", paid, now)
		}
	})
}

// TestPayPeriodLockSerializesPayRunsAndCorrections is the race in #541: a
// shift correction and the saving of a pay run both hold one advisory lock
// per workspace, and the pay run keeps the hours the timesheet has.
func TestPayPeriodLockSerializesPayRunsAndCorrections(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ny, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_pay_period_lock")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	repos := repository.New(pool)
	entries := repository.NewTimeEntryRepository(repos)
	payRepo := repository.NewPayrollRepository(repos)
	payroll := services.NewPayrollService(payRepo, entries, ny)

	owner := newAccount(t, ctx, pool, "lock-owner@example.com")
	owner.Role = domain.RoleOwner
	ws := owner.Workspace.ID
	by := repository.ShiftActor{UserID: owner.User.ID, Email: owner.User.Email}

	var ana int
	if err := pool.QueryRow(ctx, `INSERT INTO staff (workspace_id, first_name, last_name, job_role, email, status, wage, payment_frequency)
		VALUES ($1, 'Ana', 'Test', 'Cashier', 'ana@x.test', 'active', 20, 'hourly') RETURNING id`, ws).Scan(&ana); err != nil {
		t.Fatal(err)
	}
	start := payroll.LastFullWeek(ctx)
	local := func(dayOffset, hour int) time.Time {
		return time.Date(start.Year(), start.Month(), start.Day()+dayOffset, hour, 0, 0, 0, ny)
	}
	shiftIn, shiftOut := local(1, 9), local(1, 17)
	e, err := entries.ClockIn(ctx, ws, ana, shiftIn)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := entries.ClockOut(ctx, ws, ana, shiftOut); err != nil {
		t.Fatal(err)
	}

	version := func() int {
		t.Helper()
		var v int
		if err := pool.QueryRow(ctx, `SELECT version FROM time_entries WHERE id = $1`, e.ID).Scan(&v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	correct := func(out time.Time) error {
		return repository.CorrectShift(ctx, pool, ws, e.ID, version(), shiftIn, &out, "Left early", by, ny)
	}
	runCount := func() int {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM payroll_runs WHERE workspace_id = $1`, ws).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	deleteRuns := func() {
		t.Helper()
		if _, err := pool.Exec(ctx, `DELETE FROM payroll_runs WHERE workspace_id = $1`, ws); err != nil {
			t.Fatal(err)
		}
	}
	ready := func(p services.PayPreview) float64 {
		t.Helper()
		for _, l := range p.Run.Lines {
			if l.StaffID == ana {
				return l.RegularHours
			}
		}
		t.Fatalf("no pay line for Ana in %+v", p.Run.Lines)
		return 0
	}

	// blocked holds the workspace's pay period lock from a second
	// connection, starts fn, checks that fn has not finished, releases the
	// lock and returns what fn returned.
	blocked := func(t *testing.T, fn func() error) error {
		t.Helper()
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		released := false
		release := func() {
			if !released {
				released = true
				tx.Rollback(ctx)
			}
		}
		defer release()
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1, $2)`, repository.PayPeriodLock, ws); err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() { done <- fn() }()
		select {
		case err := <-done:
			t.Fatalf("finished while another transaction held the pay period lock: %v", err)
		case <-time.After(500 * time.Millisecond):
		}
		release()
		select {
		case err := <-done:
			return err
		case <-time.After(15 * time.Second):
			t.Fatal("still waiting after the pay period lock was released")
		}
		return nil
	}

	t.Run("saving a pay run waits for the lock", func(t *testing.T) {
		err := blocked(t, func() error {
			_, err := payroll.Save(ctx, ws, start, 1, owner.User.ID)
			return err
		})
		if err != nil {
			t.Fatalf("save after the lock was released: %v", err)
		}
		if n := runCount(); n != 1 {
			t.Fatalf("%d pay runs, want 1", n)
		}
		deleteRuns()
	})

	t.Run("a shift correction waits for the lock", func(t *testing.T) {
		if err := blocked(t, func() error { return correct(local(1, 16)) }); err != nil {
			t.Fatalf("correction after the lock was released: %v", err)
		}
		if got := ready(mustPreview(t, ctx, payroll, ws, start)); got != 7 {
			t.Fatalf("hours after the correction: %v, want 7", got)
		}
	})

	t.Run("adding a missed shift waits for the lock", func(t *testing.T) {
		err := blocked(t, func() error {
			_, err := repository.AddMissedShift(ctx, pool, ws, ana, local(2, 9), local(2, 17), "Forgot to punch", by, ny)
			return err
		})
		if err != nil {
			t.Fatalf("missed shift after the lock was released: %v", err)
		}
		if got := ready(mustPreview(t, ctx, payroll, ws, start)); got != 15 {
			t.Fatalf("hours after the missed shift: %v, want 15", got)
		}
	})

	t.Run("a correction committed first is in the saved run", func(t *testing.T) {
		run, err := payroll.Save(ctx, ws, start, 1, owner.User.ID)
		if err != nil {
			t.Fatal(err)
		}
		if run.TotalGross != 300 || run.Lines[0].RegularHours != 15 {
			t.Fatalf("saved run %+v, want 15 hours and $300", run)
		}
	})

	t.Run("a run saved first refuses the correction", func(t *testing.T) {
		err := correct(local(1, 15))
		var locked *repository.ShiftInPayRunError
		if !errors.As(err, &locked) {
			t.Fatalf("correction under a saved run: got %v, want a *ShiftInPayRunError", err)
		}
		if got := ready(mustPreview(t, ctx, payroll, ws, start)); got != 15 {
			t.Fatalf("hours changed under the saved run: %v, want 15", got)
		}
		deleteRuns()
	})

	t.Run("a save refuses hours that changed after the preview", func(t *testing.T) {
		stamp, err := payRepo.HoursStamp(ctx, ws, start, start.AddDate(0, 0, 6))
		if err != nil {
			t.Fatal(err)
		}
		p := mustPreview(t, ctx, payroll, ws, start)
		if err := correct(local(1, 15)); err != nil {
			t.Fatal(err)
		}
		p.Run.HoursStamp = stamp
		if _, err := payRepo.Create(ctx, p.Run, owner.User.ID); !errors.Is(err, repository.ErrHoursChanged) {
			t.Fatalf("create with stale hours: got %v, want ErrHoursChanged", err)
		}
		if n := runCount(); n != 0 {
			t.Fatalf("%d pay runs saved from stale hours, want 0", n)
		}
		// Reviewing again gives the run the corrected hours.
		run, err := payroll.Save(ctx, ws, start, 1, owner.User.ID)
		if err != nil {
			t.Fatal(err)
		}
		if run.Lines[0].RegularHours != 14 {
			t.Fatalf("saved run has %v hours, want 14", run.Lines[0].RegularHours)
		}
	})
}

func mustPreview(t *testing.T, ctx context.Context, p *services.PayrollService, ws int, start time.Time) services.PayPreview {
	t.Helper()
	pv, err := p.Preview(ctx, ws, start, 1)
	if err != nil {
		t.Fatal(err)
	}
	return pv
}
