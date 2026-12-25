package main

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"aumkeeper/api/handlers"
	"aumkeeper/db"
	"aumkeeper/internal/config"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"

	"github.com/jackc/pgx/v5/pgxpool"
)

// reviewOwner is a signed-in owner of a new business, using the real router.
func reviewOwner(t *testing.T, schema string) (*browser, *pgxpool.Pool, int) {
	t.Helper()
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, schema)
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	owner := newAccount(t, ctx, pool, "owner@review.test")
	raw := sha256.Sum256([]byte(schema))
	token := base64.RawURLEncoding.EncodeToString(raw[:])
	hash := sha256.Sum256([]byte(token))
	if err := repository.NewAccountRepository(repository.New(pool)).CreateSession(ctx, owner.User.ID, hash[:], time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	app := secureHandler(buildRoutesWithMailer(render.NewRenderer(loadTemplates(t), false), pool, &captureMailer{}), false)
	return &browser{t: t, app: app, cookies: map[string]string{handlers.SessionCookie: token}}, pool, owner.Workspace.ID
}

// The review says work is waiting for the owner's check, and its Open button
// must lead to where they can approve it. It led to the edit form, which
// refuses finished work.
func TestStaffReviewOpensWorkToCheck(t *testing.T) {
	owner, _, _ := reviewOwner(t, "e2e_review_check")
	owner.expect(http.MethodPost, "/addstaff", url.Values{"firstName": {"Ana"}}, "/staffs", "msg", "added")
	owner.expect(http.MethodPost, "/addtask", url.Values{"title": {"Clean the fryer"}, "staff": {"1"}, "priority": {"medium"}, "needsCheck": {"1"}}, "/tasks", "msg", "task_added")
	owner.expect(http.MethodPost, "/tasks/1/action", url.Values{"action": {"done"}}, "/tasks", "msg", "task_done")

	page := owner.page("/staff/review")
	m := regexp.MustCompile(`(?s)“Clean the fryer” is marked done.*?href="([^"]+)"`).FindStringSubmatch(page)
	if m == nil {
		t.Fatal("the review doesn't mention the work waiting for a check")
	}
	path, id, _ := strings.Cut(m[1], "#")
	rec := owner.do(http.MethodGet, path, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("Open goes to %s, which answers %d %s", m[1], rec.Code, rec.Header().Get("Location"))
	}
	body := rec.Body.String()
	if !strings.Contains(body, `id="`+id+`"`) || !strings.Contains(body, `value="approve"`) {
		t.Errorf("%s has no task to approve", m[1])
	}
}

// A checklist made today was not missed on the days before it existed.
func TestStaffReviewNewChecklistWasNotMissed(t *testing.T) {
	owner, pool, _ := reviewOwner(t, "e2e_review_new_list")
	owner.expect(http.MethodPost, "/checklists", url.Values{"name": {"Opening"}, "items": {"Lights on"}}, "/checklists", "msg", "saved")
	lastWeek := "/staff/review?week=" + time.Now().In(config.Location()).AddDate(0, 0, -7).Format(time.DateOnly)
	if page := owner.page(lastWeek); strings.Contains(page, "Opening checklist: 0 of 1") || !strings.Contains(page, "Nothing to fix this week") || strings.Count(page, "No checklists yet") != 7 {
		t.Error("last week's review says a checklist made today was missed")
	}

	// Made long ago, it was missed on every one of those days.
	if _, err := pool.Exec(context.Background(), `UPDATE checklists SET created_at = NOW() - interval '30 days'`); err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(owner.page(lastWeek), "Opening checklist: 0 of 1 done on"); n != 7 {
		t.Errorf("an old checklist nobody ticked shows as missed on %d days, want 7", n)
	}
}

// From the dashboard an owner reaches one list that says who isn't at work.
func TestDashboardLeadsToWhoIsLate(t *testing.T) {
	owner, pool, _ := reviewOwner(t, "e2e_review_late")
	owner.expect(http.MethodPost, "/addstaff", url.Values{"firstName": {"Ana"}}, "/staffs", "msg", "added")
	if _, err := pool.Exec(context.Background(), `INSERT INTO shifts (workspace_id, staff_id, starts_at, ends_at, published_at)
		SELECT workspace_id, id, NOW() - interval '1 hour', NOW() + interval '4 hours', NOW() FROM staff`); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(owner.page("/dashboard"), `href="/staff/review#fix"`) {
		t.Error("the dashboard doesn't lead to what needs fixing")
	}
	week := time.Now().Add(-time.Hour).In(config.Location()).Format(time.DateOnly)
	page := owner.page("/staff/review?week=" + week)
	if !strings.Contains(page, "hasn&#39;t clocked in yet") || !strings.Contains(page, `href="/timeclock?staff=1"`) {
		t.Error("the review doesn't say Ana is an hour late")
	}
}

// At 12:30 AM on Monday the people at work are on Sunday's shifts, so the
// review that opens from the dashboard must still say who isn't there.
func TestStaffReviewSundayNightShift(t *testing.T) {
	owner, pool, ws := reviewOwner(t, "e2e_review_sunday_night")
	for _, name := range []string{"Ana", "Ben", "Cy"} {
		owner.expect(http.MethodPost, "/addstaff", url.Values{"firstName": {name}}, "/staffs", "msg", "added")
	}
	loc := config.Location()
	sunday := time.Date(2026, 12, 13, 22, 0, 0, 0, loc)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(context.Background(), sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	// Ana never came, Ben is at work, and Cy's shift was never published.
	exec(`INSERT INTO shifts (workspace_id, staff_id, starts_at, ends_at, published_at)
		SELECT workspace_id, id, $1::timestamptz, $1::timestamptz + interval '8 hours', CASE WHEN first_name <> 'Cy' THEN NOW() END FROM staff`, sunday)
	exec(`INSERT INTO time_entries (staff_id, clock_in) SELECT id, $1 FROM staff WHERE first_name = 'Ben'`, sunday)

	repos := repository.New(pool)
	h := handlers.NewStaffReviewHandler(render.NewRenderer(loadTemplates(t), false),
		services.NewScheduleService(repository.NewShiftRepository(repos), repository.NewPayrollRepository(repos)),
		services.NewTimeClockService(repository.NewStaffRepository(repos), repository.NewTimeEntryRepository(repos)), nil, nil, loc)
	page := func(now time.Time, week string) string {
		t.Helper()
		h.Now = func() time.Time { return now }
		r := httptest.NewRequest(http.MethodGet, "/staff/review"+week, nil)
		r = r.WithContext(handlers.WithAccount(r.Context(), domain.Account{Workspace: &domain.Workspace{ID: ws}, Role: domain.RoleOwner}))
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != http.StatusOK {
			t.Fatalf("review answers %d", w.Code)
		}
		return w.Body.String()
	}

	got := page(sunday.Add(150*time.Minute), "")
	if !strings.Contains(got, "<strong>Ana:</strong> Scheduled Sun Dec 13, 10:00 PM – 6:00 AM and hasn&#39;t clocked in yet") ||
		!strings.Contains(got, "<strong>Cy:</strong>") || !strings.Contains(got, `href="/schedule?week=2026-12-07"`) ||
		strings.Contains(got, "<strong>Ben:</strong>") {
		t.Errorf("12:30 AM on Monday, want Ana missing and Cy's shift not published")
	}
	if !strings.Contains(got, "No schedule") {
		t.Error("Sunday's shift was counted in the new week's hours")
	}
	// Once the shift is over it belongs to last week's review alone.
	if got := page(sunday.Add(9*time.Hour), ""); strings.Contains(got, "<strong>Ana:</strong>") {
		t.Error("7 AM on Monday still lists Sunday night")
	}
	if got := page(sunday.Add(9*time.Hour), "?week=2026-12-07"); !strings.Contains(got, "but never clocked in") {
		t.Error("last week's review forgot Sunday night")
	}

	// Ana came after all, but clocked in after midnight: last week's review
	// must not say otherwise, nor count Monday's hours as last week's.
	exec(`INSERT INTO time_entries (staff_id, clock_in, clock_out) SELECT id, $1::timestamptz, $1::timestamptz + interval '5 hours' FROM staff WHERE first_name = 'Ana'`, sunday.Add(150*time.Minute))
	exec(`UPDATE time_entries SET clock_out = $1 WHERE clock_out IS NULL`, sunday.Add(8*time.Hour))
	if got := page(sunday.Add(9*time.Hour), "?week=2026-12-07"); strings.Contains(got, "never clocked in") ||
		!strings.Contains(got, "<b>2.00 h</b><span>Clocked</span>") {
		t.Error("last week's review, want Ana's late start seen and only Ben's 2 hours before midnight")
	}
}
