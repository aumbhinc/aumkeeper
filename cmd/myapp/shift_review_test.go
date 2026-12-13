package main

import (
	"context"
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

// TestShiftReview covers reviewing and correcting punches before payroll
// (#428): only owners and admins can do it; corrections keep the original
// punches, the reason, the actor and the time; repeated submissions change
// nothing twice; overnight shifts are paid once; and another workspace's
// shifts are invisible.
func TestShiftReview(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_shift_review")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	id := func(q string, args ...any) int {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx, q, args...).Scan(&n); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		return n
	}

	owner := newAccount(t, ctx, pool, "owner@example.com")
	owner.Role = domain.RoleOwner
	member := owner
	member.Role = domain.RoleMember
	stranger := newAccount(t, ctx, pool, "stranger@example.com")
	stranger.Role = domain.RoleOwner

	staff := func(ws int, first string) int {
		return id(`INSERT INTO staff (workspace_id, first_name, last_name, job_role, email, status, wage, payment_frequency)
			VALUES ($1, $2, 'Test', 'Cashier', $2 || '@x.test', 'active', 20, 'hourly') RETURNING id`, ws, first)
	}
	ana, ben := staff(owner.Workspace.ID, "Ana"), staff(owner.Workspace.ID, "Ben")

	// Wednesday Dec 9, 2026, noon UTC. The review week starts Monday Dec 7.
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	at := func(s string) time.Time {
		v, err := time.Parse(time.DateTime, s)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	entry := func(staffID int, in string, out string) int {
		if out == "" {
			return id(`INSERT INTO time_entries (staff_id, clock_in) VALUES ($1, $2) RETURNING id`, staffID, at(in))
		}
		return id(`INSERT INTO time_entries (staff_id, clock_in, clock_out) VALUES ($1, $2, $3) RETURNING id`, staffID, at(in), at(out))
	}
	// Ana forgot to clock out on Tuesday morning: still open 27 hours later.
	missed := entry(ana, "2026-12-08 09:00:00", "")
	// Ben worked a normal Monday shift.
	normal := entry(ben, "2026-12-07 09:00:00", "2026-12-07 17:00:00")

	h := handlers.NewShiftReviewHandler(render.NewRenderer(loadTemplates(t), false), pool, services.NewTimeClockService(
		repository.NewStaffRepository(repository.New(pool)), repository.NewTimeEntryRepository(repository.New(pool))), time.UTC)
	h.Now = func() time.Time { return now }
	mux := http.NewServeMux()
	for _, p := range []string{"GET /timesheet/review", "GET /timesheet/shifts/new", "POST /timesheet/shifts/new", "GET /timesheet/shifts/{id}", "POST /timesheet/shifts/{id}"} {
		mux.Handle(p, h)
	}
	do := func(acct domain.Account, method, path string, form url.Values) *httptest.ResponseRecorder {
		t.Helper()
		var req *http.Request
		if form != nil {
			req = httptest.NewRequest(method, path, strings.NewReader(form.Encode()))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		} else {
			req = httptest.NewRequest(method, path, nil)
		}
		rec := httptest.NewRecorder()
		asAccount(acct, mux).ServeHTTP(rec, req)
		return rec
	}
	count := func(q string, args ...any) int { t.Helper(); return id(q, args...) }
	shift := func(entryID int) (in time.Time, out *time.Time, version int, reviewed bool) {
		t.Helper()
		if err := pool.QueryRow(ctx, `SELECT clock_in, clock_out, version, reviewed_at IS NOT NULL FROM time_entries WHERE id = $1`, entryID).
			Scan(&in, &out, &version, &reviewed); err != nil {
			t.Fatal(err)
		}
		return
	}

	t.Run("members cannot review or correct hours", func(t *testing.T) {
		for _, r := range []struct{ method, path string }{
			{"GET", "/timesheet/review"}, {"GET", fmt.Sprintf("/timesheet/shifts/%d", missed)},
			{"POST", fmt.Sprintf("/timesheet/shifts/%d", missed)}, {"POST", "/timesheet/shifts/new"},
		} {
			if rec := do(member, r.method, r.path, url.Values{}); rec.Code != http.StatusForbidden {
				t.Errorf("%s %s: member got %d, want 403", r.method, r.path, rec.Code)
			}
		}
	})

	t.Run("the week shows the missed clock-out", func(t *testing.T) {
		rec := do(owner, "GET", "/timesheet/review?week=2026-12-09", nil)
		body := rec.Body.String()
		if rec.Code != http.StatusOK || !strings.Contains(body, services.IssueStillOpen) || !strings.Contains(body, "<h1>Review hours</h1>") {
			t.Fatalf("status %d; want the missed clock-out flagged:\n%s", rec.Code, body)
		}
		if !strings.Contains(body, "<strong>2</strong> shifts to check") {
			t.Errorf("want 2 shifts to check (the open one and Ben's unreviewed one)")
		}
	})

	fix := url.Values{"action": {"correct"}, "version": {"1"}, "week": {"2026-12-07"},
		"clock_in": {"2026-12-08T09:00"}, "clock_out": {"2026-12-08T17:30"}, "reason": {"Forgot to clock out, left at 5:30 PM"}}

	t.Run("a correction needs a reason", func(t *testing.T) {
		bad := url.Values{}
		for k, v := range fix {
			bad[k] = v
		}
		bad.Set("reason", "")
		if rec := do(owner, "POST", fmt.Sprintf("/timesheet/shifts/%d", missed), bad); rec.Code != http.StatusBadRequest {
			t.Errorf("no reason: got %d, want 400", rec.Code)
		}
		if _, out, _, _ := shift(missed); out != nil {
			t.Error("a refused correction must not change the shift")
		}
	})

	t.Run("correcting keeps the original punches and is applied once", func(t *testing.T) {
		rec := do(owner, "POST", fmt.Sprintf("/timesheet/shifts/%d", missed), fix)
		if rec.Code != http.StatusSeeOther {
			t.Fatalf("correct: got %d: %s", rec.Code, rec.Body.String())
		}
		in, out, version, reviewed := shift(missed)
		if !in.Equal(at("2026-12-08 09:00:00")) || out == nil || !out.Equal(at("2026-12-08 17:30:00")) || version != 2 || !reviewed {
			t.Fatalf("after correction: in %v out %v version %d reviewed %v", in, out, version, reviewed)
		}
		var oldIn time.Time
		var oldOut *time.Time
		var reason, actor string
		if err := pool.QueryRow(ctx, `SELECT old_clock_in, old_clock_out, reason, actor_email FROM time_entry_changes WHERE entry_id = $1`, missed).
			Scan(&oldIn, &oldOut, &reason, &actor); err != nil {
			t.Fatal(err)
		}
		if !oldIn.Equal(at("2026-12-08 09:00:00")) || oldOut != nil || reason != fix.Get("reason") || actor != "owner@example.com" {
			t.Errorf("change record: in %v out %v reason %q actor %q", oldIn, oldOut, reason, actor)
		}
		// The same form again (a double tap or the back button) is refused.
		if rec := do(owner, "POST", fmt.Sprintf("/timesheet/shifts/%d", missed), fix); rec.Code != http.StatusConflict {
			t.Errorf("repeat: got %d, want 409", rec.Code)
		}
		if n := count(`SELECT count(*) FROM time_entry_changes WHERE entry_id = $1`, missed); n != 1 {
			t.Errorf("repeat recorded %d changes, want 1", n)
		}
		page := do(owner, "GET", fmt.Sprintf("/timesheet/shifts/%d", missed), nil).Body.String()
		if !strings.Contains(page, "Original punches: Tue Dec 8, 9:00 AM – still clocked in") {
			t.Errorf("history should show the original punches:\n%s", page)
		}
		if _, err := pool.Exec(ctx, `UPDATE time_entry_changes SET reason = 'edited' WHERE entry_id = $1`, missed); err == nil {
			t.Error("the change record must be append-only")
		}
	})

	t.Run("an overnight missed shift is added once", func(t *testing.T) {
		add := url.Values{"staff": {fmt.Sprint(ben)}, "week": {"2026-12-07"},
			"clock_in": {"2026-12-08T22:00"}, "clock_out": {"2026-12-09T06:00"}, "reason": {"Overnight stock count, phone was dead"}}
		if rec := do(owner, "POST", "/timesheet/shifts/new", add); rec.Code != http.StatusSeeOther {
			t.Fatalf("add: got %d: %s", rec.Code, rec.Body.String())
		}
		if rec := do(owner, "POST", "/timesheet/shifts/new", add); rec.Code != http.StatusConflict {
			t.Errorf("repeat add: got %d, want 409", rec.Code)
		}
		if n := count(`SELECT count(*) FROM time_entries WHERE staff_id = $1`, ben); n != 2 {
			t.Errorf("Ben has %d shifts, want 2", n)
		}
		// Ana's corrected shift can't be stretched over another shift of hers.
		other := entry(ana, "2026-12-07 09:00:00", "2026-12-07 12:00:00")
		over := url.Values{"action": {"correct"}, "version": {"1"}, "clock_in": {"2026-12-07T11:00"},
			"clock_out": {"2026-12-07T14:00"}, "reason": {"Testing overlap"}}
		if rec := do(owner, "POST", fmt.Sprintf("/timesheet/shifts/%d", other), over); rec.Code != http.StatusOK && rec.Code != http.StatusSeeOther {
			t.Fatalf("non-overlapping correction: got %d: %s", rec.Code, rec.Body.String())
		}
		over.Set("version", "2")
		over.Set("clock_out", "2026-12-08T10:00")
		if rec := do(owner, "POST", fmt.Sprintf("/timesheet/shifts/%d", other), over); rec.Code != http.StatusConflict {
			t.Errorf("overlapping correction: got %d, want 409", rec.Code)
		}
	})

	t.Run("marking reviewed is idempotent", func(t *testing.T) {
		review := url.Values{"action": {"review"}, "version": {"1"}, "week": {"2026-12-07"}}
		for i := 0; i < 2; i++ {
			if rec := do(owner, "POST", fmt.Sprintf("/timesheet/shifts/%d", normal), review); rec.Code != http.StatusSeeOther {
				t.Fatalf("review %d: got %d", i, rec.Code)
			}
		}
		if _, _, _, reviewed := shift(normal); !reviewed {
			t.Error("shift should be reviewed")
		}
		if n := count(`SELECT count(*) FROM time_entry_changes WHERE entry_id = $1 AND kind = 'reviewed'`, normal); n != 1 {
			t.Errorf("%d review records, want 1", n)
		}
	})

	t.Run("payroll prep counts reviewed hours once", func(t *testing.T) {
		payroll := services.NewPayrollService(repository.NewPayrollRepository(repository.New(pool)),
			repository.NewTimeEntryRepository(repository.New(pool)), time.UTC)
		monday := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
		p, err := payroll.Preview(ctx, owner.Workspace.ID, monday, 1)
		if err != nil {
			t.Fatal(err)
		}
		hoursFor := map[string]float64{}
		for _, l := range p.Run.Lines {
			hoursFor[strings.Fields(l.Name)[0]] = l.RegularHours + l.OvertimeHours
		}
		// Ana: Monday 11–14 (3h) + Tuesday 9–17:30 (8.5h). Ben: Monday 8h + overnight 8h.
		if hoursFor["Ana"] != 11.5 || hoursFor["Ben"] != 16 {
			t.Errorf("hours %v, want Ana 11.5 and Ben 16", hoursFor)
		}
		if len(p.OpenShifts) != 0 || p.Unreviewed != 0 {
			t.Errorf("open %v unreviewed %d, want none", p.OpenShifts, p.Unreviewed)
		}
		// An unreviewed overnight shift from Sunday into Monday of a
		// two-week run is counted once, and its hours split by week.
		entry(ana, "2026-12-13 22:00:00", "2026-12-14 06:00:00")
		two, err := payroll.Preview(ctx, owner.Workspace.ID, monday, 2)
		if err != nil {
			t.Fatal(err)
		}
		if two.Unreviewed != 1 {
			t.Errorf("unreviewed %d, want 1 for the shift that crosses the week", two.Unreviewed)
		}
		for _, l := range two.Run.Lines {
			if strings.HasPrefix(l.Name, "Ana") && l.RegularHours+l.OvertimeHours != 19.5 {
				t.Errorf("Ana two-week hours %v, want 19.5", l.RegularHours+l.OvertimeHours)
			}
		}
	})

	t.Run("another workspace cannot see or change these shifts", func(t *testing.T) {
		if rec := do(stranger, "GET", fmt.Sprintf("/timesheet/shifts/%d", normal), nil); rec.Code != http.StatusNotFound {
			t.Errorf("view: got %d, want 404", rec.Code)
		}
		review := url.Values{"action": {"review"}, "version": {"2"}}
		if rec := do(stranger, "POST", fmt.Sprintf("/timesheet/shifts/%d", missed), review); rec.Code != http.StatusNotFound {
			t.Errorf("review: got %d, want 404", rec.Code)
		}
		add := url.Values{"staff": {fmt.Sprint(ana)}, "clock_in": {"2026-12-01T09:00"}, "clock_out": {"2026-12-01T10:00"}, "reason": {"Not mine"}}
		if rec := do(stranger, "POST", "/timesheet/shifts/new", add); rec.Code != http.StatusBadRequest {
			t.Errorf("add for another workspace's staff: got %d, want 400", rec.Code)
		}
		if body := do(stranger, "GET", "/timesheet/review?week=2026-12-07", nil).Body.String(); strings.Contains(body, "Ana") || strings.Contains(body, "Ben") {
			t.Error("another workspace's review page lists these shifts")
		}
	})
}
