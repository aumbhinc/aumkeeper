package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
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

// Tasks: add, assign, start, finish, reopen and delete, kept inside the
// workspace, and shown on the staff page and dashboard.
func TestTasksFlow(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_tasks")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}

	repos := repository.New(pool)
	staffRepo := repository.NewStaffRepository(repos)
	staffSvc := services.NewStaffService(staffRepo)
	taskSvc := services.NewTaskService(repository.NewTaskRepository(repos))
	clock := services.NewTimeClockService(staffRepo, repository.NewTimeEntryRepository(repos))
	dash := services.NewDashboardService(repository.NewDashboardRepository(repos), clock, time.UTC)
	r := render.NewRenderer(loadTemplates(t), false)

	alice := newAccount(t, ctx, pool, "alice@example.com")
	alice.Role = domain.RoleOwner
	bob := newAccount(t, ctx, pool, "bob@example.com")
	bob.Role = domain.RoleOwner

	newStaff := func(acct domain.Account, first, email string) int {
		t.Helper()
		s, err := staffSvc.CreateStaff(ctx, domain.Staff{
			WorkspaceID: acct.Workspace.ID, FirstName: first, LastName: "Doe", Role: "Cashier",
			Email: email, PhoneNumber: "555-123-4567",
		})
		if err != nil {
			t.Fatal(err)
		}
		return s.ID
	}
	jane := newStaff(alice, "Jane", "jane@example.com")
	bobby := newStaff(bob, "Bobby", "bobby@example.com")

	muxFor := func(acct domain.Account) *http.ServeMux {
		mux := http.NewServeMux()
		h := asAccount(acct, handlers.NewTasksHandler(r, taskSvc, staffSvc, time.UTC))
		mux.Handle("/tasks", h)
		mux.Handle("POST /tasks/bulk", h)
		mux.Handle("/addtask", h)
		mux.Handle("/tasks/{id}", h)
		mux.Handle("POST /tasks/{id}/action", h)
		mux.Handle("POST /tasks/{id}/delete", h)
		mux.Handle("/staffs", asAccount(acct, handlers.NewStaffsHandler(r, staffSvc).WithTasks(taskSvc, time.UTC)))
		mux.Handle("/dashboard", asAccount(acct, handlers.NewDashboardHandler(r).WithService(dash)))
		return mux
	}
	do := func(acct domain.Account, method, target string, form url.Values) *httptest.ResponseRecorder {
		t.Helper()
		var req *http.Request
		if form != nil {
			req = httptest.NewRequest(method, target, strings.NewReader(form.Encode()))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		} else {
			req = httptest.NewRequest(method, target, nil)
		}
		rec := httptest.NewRecorder()
		muxFor(acct).ServeHTTP(rec, req)
		return rec
	}
	taskID := func(title string) int {
		t.Helper()
		var id int
		if err := pool.QueryRow(ctx, "SELECT id FROM tasks WHERE title = $1", title).Scan(&id); err != nil {
			t.Fatalf("task %q: %v", title, err)
		}
		return id
	}
	status := func(id int) string {
		var s string
		pool.QueryRow(ctx, "SELECT status FROM tasks WHERE id = $1", id).Scan(&s)
		return s
	}

	// The form lists only this workspace's staff, with the chosen one selected.
	form := do(alice, http.MethodGet, "/addtask?staff="+strconv.Itoa(jane)+"&next=%2Fstaffs", nil).Body.String()
	if !strings.Contains(form, "Jane Doe") || strings.Contains(form, "Bobby") {
		t.Error("add task form should list only the workspace's staff")
	}
	if !strings.Contains(form, `value="`+strconv.Itoa(jane)+`" selected`) {
		t.Error("the staff member from the link should be preselected")
	}

	// Validation.
	rec := do(alice, http.MethodPost, "/addtask", url.Values{"title": {"  "}})
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "Enter what needs to be done.") {
		t.Errorf("empty title: %d", rec.Code)
	}
	rec = do(alice, http.MethodPost, "/addtask", url.Values{"title": {"X"}, "dueDate": {"next week"}})
	if rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("bad due date: %d", rec.Code)
	}
	// Cannot assign to another workspace's staff.
	rec = do(alice, http.MethodPost, "/addtask", url.Values{"title": {"Sneaky"}, "staff": {strconv.Itoa(bobby)}})
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "staff member was not found") {
		t.Errorf("cross-workspace assign: %d", rec.Code)
	}

	// Add from the staff page: back to it with Jane selected.
	rec = do(alice, http.MethodPost, "/addtask", url.Values{
		"title": {"Restock counter"}, "staff": {strconv.Itoa(jane)}, "priority": {"high"},
		"dueDate": {"2000-01-03"}, "next": {"/staffs"},
	})
	if loc := rec.Header().Get("Location"); loc != "/staffs?msg=task_added&staff="+strconv.Itoa(jane) {
		t.Fatalf("add task redirect: %d %q", rec.Code, loc)
	}
	// An outside "next" is ignored.
	rec = do(alice, http.MethodPost, "/addtask", url.Values{"title": {"Mop floor"}, "next": {"//evil.example/x"}})
	if loc := rec.Header().Get("Location"); loc != "/tasks?msg=task_added" {
		t.Fatalf("open redirect not blocked: %q", loc)
	}

	day := do(alice, http.MethodGet, "/tasks?focus=day", nil).Body.String()
	if !strings.Contains(day, "Aum To-Do") || !strings.Contains(day, "Restock counter") || strings.Contains(day, "Mop floor") {
		t.Fatal("daily work should include the overdue assignment and omit undated routine work")
	}
	restock := taskID("Restock counter")
	for range 2 {
		rec = do(alice, http.MethodPost, "/tasks/bulk", url.Values{"action": {"milestone"}, "project_id": {"0"}, "project": {"Store refit"}, "target": {"2028-01-01"}, "milestone": {"Counters ready"}, "due": {"2027-12-01"}})
		if !strings.Contains(rec.Header().Get("Location"), "milestone_saved") {
			t.Fatal(rec.Header())
		}
	}
	ms, err := taskSvc.Projects().Milestones(ctx, alice.Workspace.ID)
	if err != nil || len(ms) != 2 {
		t.Fatal(ms, err)
	}
	do(alice, http.MethodPost, "/tasks/bulk", url.Values{"action": {"move"}, "id": {strconv.Itoa(restock)}, "destination": {strconv.Itoa(ms[1].ID)}})
	page := do(alice, http.MethodGet, "/tasks", nil).Body.String()
	_, after, found := strings.Cut(page, `id="task-`+strconv.Itoa(restock)+`">`)
	row, _, closed := strings.Cut(after, "</li>")
	want := "Store refit #" + strconv.Itoa(ms[1].ProjectID) + " / Counters ready #" + strconv.Itoa(ms[1].ID)
	if !found || !closed || !strings.Contains(row, want) || !strings.Contains(page, "0/1 done") {
		t.Error("missing milestone or progress")
	}
	if strings.Contains(do(bob, http.MethodGet, "/tasks", nil).Body.String(), "Store refit") {
		t.Error("project leaked")
	}
	staffPage := do(alice, http.MethodGet, "/staffs?staff="+strconv.Itoa(jane)+"&msg=task_added", nil).Body.String()
	for _, want := range []string{"Restock counter", "1 open", "Task added.", "Overdue · Jan 3", "High priority"} {
		if !strings.Contains(staffPage, want) {
			t.Errorf("staff page missing %q", want)
		}
	}
	if strings.Contains(staffPage, "Design AumKeeper inventory workflow") {
		t.Error("staff page still shows sample tasks")
	}
	dashPage := do(alice, http.MethodGet, "/dashboard", nil).Body.String()
	if !strings.Contains(dashPage, "1 task overdue") {
		t.Error("dashboard should count the overdue task")
	}

	// Bob can't see or change Alice's tasks.
	if strings.Contains(do(bob, http.MethodGet, "/tasks?status=all", nil).Body.String(), "Restock counter") {
		t.Error("Bob sees Alice's tasks")
	}
	act := func(acct domain.Account, id int, action string) string {
		t.Helper()
		return do(acct, http.MethodPost, "/tasks/"+strconv.Itoa(id)+"/action",
			url.Values{"action": {action}}).Header().Get("Location")
	}
	if loc := act(bob, restock, "done"); loc != "/tasks?err=task_missing" || status(restock) != "todo" {
		t.Errorf("cross-workspace action: %q %s", loc, status(restock))
	}
	if loc := do(bob, http.MethodPost, "/tasks/"+strconv.Itoa(restock)+"/delete", url.Values{}).Header().Get("Location"); loc != "/tasks?err=task_missing" {
		t.Errorf("cross-workspace delete: %q", loc)
	}

	// The title opens the whole task, and Back keeps the list's filters.
	long := strings.Repeat("Face every shelf. ", 20) + "Lock the cooler."
	if _, err := pool.Exec(ctx, "UPDATE tasks SET notes = $2 WHERE id = $1", restock, long); err != nil {
		t.Fatal(err)
	}
	detailURL := "/tasks/" + strconv.Itoa(restock)
	if !strings.Contains(do(alice, http.MethodGet, "/tasks", nil).Body.String(), `href="`+detailURL+`?next=`) {
		t.Error("the list should link to the task")
	}
	rec = do(alice, http.MethodGet, detailURL+"?next="+url.QueryEscape("/tasks?msg=task_done&status=all"), nil)
	detail := rec.Body.String()
	if rec.Code != http.StatusOK {
		t.Fatalf("task page: %d", rec.Code)
	}
	for _, want := range []string{
		`<h1 class="task-title">Restock counter</h1>`, "Lock the cooler.", "Jane Doe", "Mon, Jan 3, 2000", "Counters ready",
		`class="task-back" href="/tasks?status=all#task-` + strconv.Itoa(restock) + `"`,
	} {
		if !strings.Contains(detail, want) {
			t.Errorf("task page missing %q", want)
		}
	}
	if rec := do(alice, http.MethodGet, detailURL+"?next=//evil.example", nil); strings.Contains(rec.Body.String(), "evil.example") {
		t.Error("the task page must not link to another site")
	}
	if rec := do(alice, http.MethodPost, detailURL, url.Values{"action": {"done"}}); rec.Code != http.StatusMethodNotAllowed || status(restock) != "todo" {
		t.Errorf("the task page must be read-only: %d %s", rec.Code, status(restock))
	}
	if rec := do(bob, http.MethodGet, detailURL, nil); rec.Header().Get("Location") != "/tasks?err=task_missing" {
		t.Errorf("cross-workspace task page: %d %q", rec.Code, rec.Header().Get("Location"))
	}

	// Start → done → reopen.
	for _, step := range []struct{ action, want string }{
		{"start", "in_progress"}, {"done", "done"}, {"reopen", "todo"},
	} {
		if loc := act(alice, restock, step.action); loc != "/tasks?msg=task_"+step.action || status(restock) != step.want {
			t.Errorf("%s: %q status %s", step.action, loc, status(restock))
		}
	}
	if rec := do(alice, http.MethodPost, "/tasks/"+strconv.Itoa(restock)+"/action", url.Values{"action": {"explode"}}); rec.Code != http.StatusBadRequest {
		t.Errorf("unknown action: %d", rec.Code)
	}

	// Members can finish tasks but not delete them.
	member := alice
	member.Role = domain.RoleMember
	if loc := do(member, http.MethodPost, "/tasks/"+strconv.Itoa(restock)+"/delete", url.Values{}).Header().Get("Location"); loc != "/tasks?err=task_forbidden" {
		t.Errorf("member delete: %q", loc)
	}
	if strings.Contains(do(member, http.MethodGet, "/tasks", nil).Body.String(), "/delete") {
		t.Error("members should not see delete buttons")
	}
	if loc := do(alice, http.MethodPost, "/tasks/"+strconv.Itoa(restock)+"/delete", url.Values{"next": {"/staffs"}, "staff": {strconv.Itoa(jane)}}).Header().Get("Location"); loc != "/staffs?msg=task_deleted&staff="+strconv.Itoa(jane) {
		t.Errorf("owner delete: %q", loc)
	}
	var left int
	pool.QueryRow(ctx, "SELECT count(*) FROM tasks WHERE id = $1", restock).Scan(&left)
	if left != 0 {
		t.Error("task was not deleted")
	}

	// Done tasks move to the Done tab.
	mop := taskID("Mop floor")
	act(alice, mop, "done")
	if strings.Contains(do(alice, http.MethodGet, "/tasks", nil).Body.String(), "Mop floor") {
		t.Error("done task should leave the Open tab")
	}
	if !strings.Contains(do(alice, http.MethodGet, "/tasks?status=done", nil).Body.String(), "Mop floor") {
		t.Error("done task should be on the Done tab")
	}
}
