package main

import (
	"context"
	"fmt"
	"html"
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
)

// An owner gives many open tasks another person, priority or due date, and
// can undo it (#1711).
func TestBulkEditTasks(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_bulk_edit_tasks")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	handlers.NewBulkEditHandler(render.NewRenderer(loadTemplates(t), false), repository.NewBulkEditRepository(repository.New(pool)), time.UTC).
		Register(mux, func(h http.Handler) http.Handler { return h })
	owner, other := newAccount(t, ctx, pool, "owner@tasks.test"), newAccount(t, ctx, pool, "other@tasks.test")
	owner.Role, other.Role = domain.RoleOwner, domain.RoleOwner
	ws := owner.Workspace.ID

	add := func(sql string, args ...any) (id int64) {
		t.Helper()
		if err := pool.QueryRow(ctx, sql+" RETURNING id", args...).Scan(&id); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
		return id
	}
	person := func(ws int, first, status string) int64 {
		return add(`INSERT INTO staff (workspace_id, first_name, last_name, job_role, email, status) VALUES ($1, $2, 'Test', 'Clerk', $3, $4)`,
			ws, first, fmt.Sprintf("%s%d@tasks.test", first, ws), status)
	}
	task := func(title, status string, staff any, due any) int64 {
		return add(`INSERT INTO tasks (workspace_id, title, status, staff_id, due_date) VALUES ($1, $2, $3, $4, $5::text::date)`, ws, title, status, staff, due)
	}
	value := func(column string, id int64) (v string) {
		t.Helper()
		if err := pool.QueryRow(ctx, "SELECT COALESCE("+column+"::text, '') FROM tasks WHERE id = $1", id).Scan(&v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	call := func(method, target string, form url.Values) (*httptest.ResponseRecorder, string) {
		req := httptest.NewRequest(method, target, strings.NewReader(form.Encode()))
		if method == http.MethodPost {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		rec := httptest.NewRecorder()
		asAccount(owner, mux).ServeHTTP(rec, req)
		return rec, html.UnescapeString(rec.Body.String())
	}
	check := func(form url.Values) string {
		t.Helper()
		rec, page := call(http.MethodPost, "/bulk-edit/tasks/check", form)
		if rec.Code != http.StatusSeeOther {
			t.Fatalf("check %v: %d %s", form, rec.Code, page)
		}
		return rec.Header().Get("Location")
	}
	do := func(at, what string) {
		t.Helper()
		if rec, page := call(http.MethodPost, at+"/"+what, nil); rec.Code != http.StatusSeeOther {
			t.Fatalf("%s: %d %s", what, rec.Code, page)
		}
	}
	has := func(at string, wants ...string) {
		t.Helper()
		_, page := call(http.MethodGet, at, nil)
		for _, w := range wants {
			if !strings.Contains(page, w) {
				t.Errorf("%s is missing %q", at, w)
			}
		}
	}

	ana, ben, gone := person(ws, "Ana", "active"), person(ws, "Ben", "active"), person(ws, "Gone", "inactive")
	zed := person(other.Workspace.ID, "Zed", "active")
	mop, sweep, done := task("Mop", "todo", ana, "2026-12-31"), task("Sweep", "in_progress", nil, nil), task("Old", "done", ana, "2026-12-01")

	// Only open tasks, and only this business's active staff to choose from.
	has("/bulk-edit/tasks", "Ana Test", "Ben Test", "All 2 tasks", "Nobody")
	if _, page := call(http.MethodGet, "/bulk-edit/tasks", nil); strings.Contains(page, "Zed") || strings.Contains(page, "Gone Test") || strings.Contains(page, ">Old<") {
		t.Error("the page offers someone else's staff, a former one, or a finished task")
	}
	for _, id := range []int64{zed, gone, 0} {
		if rec, _ := call(http.MethodPost, "/bulk-edit/tasks/check", url.Values{"field": {"person"}, "value": {fmt.Sprint(id)}, "scope": {"all"}}); rec.Code != http.StatusUnprocessableEntity {
			t.Errorf("person %d: %d", id, rec.Code)
		}
	}

	// Who: searched by name, checked, applied and undone.
	has("/bulk-edit/tasks?field=person&q=ana", "All 1 task in this search")
	at := check(url.Values{"field": {"person"}, "value": {fmt.Sprint(ben)}, "scope": {"all"}})
	has(at, "Assigned to set to “Ben Test”", "2 tasks will change", "Ana Test → Ben Test", "empty → Ben Test")
	do(at, "apply")
	if a, b, c := value("staff_id", mop), value("staff_id", sweep), value("staff_id", done); a != fmt.Sprint(ben) || b != a || c != fmt.Sprint(ana) {
		t.Errorf("after assigning: %q, %q, finished %q", a, b, c)
	}
	// Ana leaves the staff list before the undo: Mop is left with Ben.
	if _, err := pool.Exec(ctx, "DELETE FROM staff WHERE id = $1", ana); err != nil {
		t.Fatal(err)
	}
	do(at, "undo")
	has(at, "1 task back to the old value", "1 task left alone")
	if a, b := value("staff_id", mop), value("staff_id", sweep); a != fmt.Sprint(ben) || b != "" {
		t.Errorf("after undo: %q, %q", a, b)
	}
	at = check(url.Values{"field": {"person"}, "value": {"nobody"}, "scope": {"all"}})
	do(at, "apply")
	if a := value("staff_id", mop); a != "" {
		t.Errorf("still assigned to %q", a)
	}

	// Cal is set inactive between the check and the change: no task goes to
	// him. Set inactive after the change, he gets none back from an undo.
	status := func(id int64, to string) {
		t.Helper()
		if _, err := pool.Exec(ctx, "UPDATE staff SET status = $2 WHERE id = $1", id, to); err != nil {
			t.Fatal(err)
		}
	}
	cal := person(ws, "Cal", "active")
	at = check(url.Values{"field": {"person"}, "value": {fmt.Sprint(cal)}, "scope": {"all"}})
	status(cal, "inactive")
	do(at, "apply")
	has(at, "2 tasks left alone", "isn't active staff any more")
	if a, b := value("staff_id", mop), value("staff_id", sweep); a != "" || b != "" {
		t.Errorf("assigned to someone inactive: %q, %q", a, b)
	}
	status(cal, "active")
	do(check(url.Values{"field": {"person"}, "value": {fmt.Sprint(cal)}, "scope": {"all"}}), "apply")
	at = check(url.Values{"field": {"person"}, "value": {fmt.Sprint(ben)}, "scope": {"all"}})
	do(at, "apply")
	status(cal, "inactive")
	do(at, "undo")
	has(at, "2 tasks left alone", "isn't active staff any more")
	if a, b := value("staff_id", mop), value("staff_id", sweep); a != fmt.Sprint(ben) || b != a {
		t.Errorf("undo gave tasks to someone inactive: %q, %q", a, b)
	}
	do(check(url.Values{"field": {"person"}, "value": {"nobody"}, "scope": {"all"}}), "apply")

	// Two people with one name are told apart in the list and on the check.
	twin := func(email string) int64 {
		return add(`INSERT INTO staff (workspace_id, first_name, last_name, job_role, email, status) VALUES ($1, 'Dee', 'Twin', 'Clerk', $2, 'active')`, ws, email)
	}
	d1, d2 := twin("dee.one@tasks.test"), twin("dee.two@tasks.test")
	has("/bulk-edit/tasks", "Dee Twin (dee.one@tasks.test)", "Dee Twin (dee.two@tasks.test)", ">Ben Test<")
	do(check(url.Values{"field": {"person"}, "value": {fmt.Sprint(d1)}, "scope": {"all"}}), "apply")
	at = check(url.Values{"field": {"person"}, "value": {fmt.Sprint(d2)}, "scope": {"all"}})
	has(at, "Dee Twin (dee.one@tasks.test) → Dee Twin (dee.two@tasks.test)")
	do(check(url.Values{"field": {"person"}, "value": {"nobody"}, "scope": {"all"}}), "apply")

	// A move past the last year a date can have leaves the task out.
	late := task("Late", "todo", nil, "2100-12-31")
	at = check(url.Values{"field": {"due"}, "action": {"move"}, "days": {"1"}, "way": {"later"}, "scope": {"these"}, "id": {fmt.Sprint(late)}})
	has(at, "1 task left out: the new date would be before 2000 or after 2100")
	if _, err := pool.Exec(ctx, "DELETE FROM tasks WHERE id = $1", late); err != nil {
		t.Fatal(err)
	}

	// Due date: moved by days, over the new year, where there is one.
	at = check(url.Values{"field": {"due"}, "action": {"move"}, "days": {"7"}, "way": {"later"}, "scope": {"all"}})
	has(at, "Due date moved 7 days later", "1 task will change", "1 task with no due date, not changed", "Thu, Dec 31, 2026 → Thu, Jan 7, 2027")
	do(at, "apply")
	if a, b := value("due_date", mop), value("due_date", sweep); a != "2027-01-07" || b != "" {
		t.Errorf("after moving: %q, %q", a, b)
	}
	do(at, "undo")
	do(check(url.Values{"field": {"due"}, "action": {"set"}, "value": {"2026-12-30"}, "scope": {"all"}}), "apply")
	if a, b := value("due_date", mop), value("due_date", sweep); a != "2026-12-30" || b != a {
		t.Errorf("after setting: %q, %q", a, b)
	}
	do(check(url.Values{"field": {"due"}, "action": {"clear"}, "scope": {"all"}}), "apply")
	if a := value("due_date", mop); a != "" {
		t.Errorf("due date not cleared: %q", a)
	}
	for _, f := range []url.Values{
		{"field": {"due"}, "action": {"move"}, "days": {"0"}, "scope": {"all"}},
		{"field": {"due"}, "action": {"move"}, "days": {"900"}, "scope": {"all"}},
		{"field": {"due"}, "action": {"set"}, "value": {"2026-02-30"}, "scope": {"all"}},
		{"field": {"due"}, "action": {"set"}, "scope": {"all"}},
		{"field": {"priority"}, "value": {"urgent"}, "scope": {"all"}},
		{"field": {"priority"}, "action": {"clear"}, "scope": {"all"}},
	} {
		if rec, _ := call(http.MethodPost, "/bulk-edit/tasks/check", f); rec.Code != http.StatusUnprocessableEntity {
			t.Errorf("%v: %d", f, rec.Code)
		}
	}

	// A task finished between the check and the change stays as it is.
	at = check(url.Values{"field": {"priority"}, "value": {"high"}, "scope": {"all"}})
	if _, err := pool.Exec(ctx, "UPDATE tasks SET status = 'done' WHERE id = $1", sweep); err != nil {
		t.Fatal(err)
	}
	do(at, "apply")
	has(at, "1 task changed", "1 task left alone")
	if a, b := value("priority", mop), value("priority", sweep); a != "high" || b == "high" {
		t.Errorf("priority: %q, finished %q", a, b)
	}

	// 500 at once.
	if _, err := pool.Exec(ctx, `INSERT INTO tasks (workspace_id, title) SELECT $1, 'Job ' || n FROM generate_series(1, 500) n`, ws); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	do(check(url.Values{"field": {"person"}, "value": {fmt.Sprint(ben)}, "scope": {"all"}, "q": {"job"}}), "apply")
	var n int
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM tasks WHERE workspace_id = $1 AND staff_id = $2", ws, ben).Scan(&n); err != nil || n != 500 || time.Since(start) > 10*time.Second {
		t.Errorf("%d of 500 in %v, %v", n, time.Since(start), err)
	}
}
