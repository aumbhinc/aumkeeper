package main

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"aumkeeper/api/handlers"
	"aumkeeper/db"
	"aumkeeper/internal/config"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"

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
