package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"aumkeeper/api/handlers"
	"aumkeeper/db"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

// My Day must not say "No shift scheduled today" to someone who is working an
// overnight shift after midnight, or who has already finished today's shift.
func TestMyDayShiftToday(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_myday_shift")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	repos := repository.New(pool)
	staffRepo := repository.NewStaffRepository(repos)
	clock := services.NewTimeClockService(staffRepo, repository.NewTimeEntryRepository(repos))
	tasks := services.NewTaskService(repository.NewTaskRepository(repos))
	schedule := services.NewScheduleService(repository.NewShiftRepository(repos), repository.NewPayrollRepository(repos))
	r := render.NewRenderer(loadTemplates(t), false)

	owner := newAccount(t, ctx, pool, "owner@example.com")
	ws := owner.Workspace.ID
	var staffID int
	if err := pool.QueryRow(ctx, `INSERT INTO staff (workspace_id, employee_code, first_name, last_name, job_role, email, status)
		VALUES ($1,'E1','Sam','Lee','clerk','owner@example.com','active') RETURNING id`, ws).Scan(&staffID); err != nil {
		t.Fatal(err)
	}

	// Each case picks a zone in which it is now about `hour` o'clock, so the
	// result does not depend on when the test runs. Shift times are hours from
	// that day's midnight.
	for _, tc := range []struct {
		name       string
		hour       int
		start, end int
		note       bool
	}{
		{"overnight shift, after midnight", 2, -2, 6, false},
		{"overnight shift, ended this morning", 7, -2, 6, false},
		{"day shift, finished", 20, 9, 17, false},
		{"shift later today", 2, 9, 17, false},
		{"shift ended yesterday", 7, -15, -7, true},
		{"shift ending exactly at midnight", 7, -8, 0, true},
		{"shift tomorrow", 20, 33, 41, true},
	} {
		now := time.Now().UTC()
		loc := time.FixedZone("test", (tc.hour-now.Hour())*3600)
		y, m, d := now.In(loc).Date()
		midnight := time.Date(y, m, d, 0, 0, 0, 0, loc)
		if _, err := pool.Exec(ctx, `DELETE FROM shifts WHERE workspace_id = $1`, ws); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `INSERT INTO shifts (workspace_id, staff_id, starts_at, ends_at, published_at)
			VALUES ($1, $2, $3, $4, NOW())`, ws, staffID,
			midnight.Add(time.Duration(tc.start)*time.Hour), midnight.Add(time.Duration(tc.end)*time.Hour)); err != nil {
			t.Fatal(err)
		}
		myday := services.NewMyDayService(repository.NewMyDayRepository(repos), tasks, clock, loc)
		h := handlers.NewMyDayHandler(r, myday, tasks, loc).WithSchedule(schedule)
		rec := httptest.NewRecorder()
		asAccount(owner, h).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/myday", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: status %d", tc.name, rec.Code)
		}
		if got := strings.Contains(rec.Body.String(), "No shift scheduled today."); got != tc.note {
			t.Errorf("%s: \"No shift scheduled today\" shown = %v, want %v", tc.name, got, tc.note)
		}
	}
}
