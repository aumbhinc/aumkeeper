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

// The By project view nests issues under tasks, tasks under milestones and
// milestones under projects (#1802).
func TestTasksByProject(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_tasks_by_project")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	repos := repository.New(pool)
	tasks := services.NewTaskService(repository.NewTaskRepository(repos))
	staff := services.NewStaffService(repository.NewStaffRepository(repos))
	r := render.NewRenderer(loadTemplates(t), false)

	alice := newAccount(t, ctx, pool, "alice@example.com")
	alice.Role = domain.RoleOwner
	bob := newAccount(t, ctx, pool, "bob@example.com")
	bob.Role = domain.RoleOwner
	member := alice
	member.Role = domain.RoleMember

	do := func(acct domain.Account, method, target string, form url.Values) *httptest.ResponseRecorder {
		t.Helper()
		mux := http.NewServeMux()
		h := asAccount(acct, handlers.NewTasksHandler(r, tasks, staff, time.UTC))
		for _, p := range []string{"/tasks", "/addtask", "POST /tasks/bulk", "GET /tasks/{id}/edit", "POST /tasks/{id}/edit", "POST /tasks/{id}/issues"} {
			mux.Handle(p, h)
		}
		req := httptest.NewRequest(method, target, strings.NewReader(form.Encode()))
		if method == http.MethodPost {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}
	post := func(acct domain.Account, target, want string, form url.Values) {
		t.Helper()
		if loc := do(acct, http.MethodPost, target, form).Header().Get("Location"); !strings.Contains(loc, want) {
			t.Fatalf("POST %s %v: went to %q, want %q", target, form, loc, want)
		}
	}
	id := func(table, title string) string {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx, "SELECT id FROM "+table+" WHERE title = $1", title).Scan(&n); err != nil {
			t.Fatalf("%s %q: %v", table, title, err)
		}
		return strconv.Itoa(n)
	}
	inOrder := func(page string, parts ...string) {
		t.Helper()
		for _, p := range parts {
			_, rest, ok := strings.Cut(page, p)
			if !ok {
				t.Fatalf("missing or out of order: %q in %v", p, parts)
			}
			page = rest
		}
	}
	const tree = "/tasks?view=project"

	// Without a project there is nothing to switch.
	if strings.Contains(do(alice, http.MethodGet, "/tasks", nil).Body.String(), "By project") {
		t.Error("switch shown without projects")
	}
	post(alice, "/tasks/bulk", "milestone_saved", url.Values{"action": {"milestone"}, "project_id": {"0"}, "project": {"Store refit"}, "target": {"2090-02-01"}, "milestone": {"Counters ready"}, "due": {"2090-01-10"}})
	post(alice, "/tasks/bulk", "milestone_saved", url.Values{"action": {"milestone"}, "project_id": {"0"}, "project": {"Second shop"}, "target": {"2090-06-01"}, "milestone": {"Lease signed"}, "due": {"2090-05-01"}})
	counters := id("task_milestones", "Counters ready")

	// Add straight under a milestone.
	form := do(alice, http.MethodGet, "/addtask?milestone="+counters, nil).Body.String()
	if !strings.Contains(form, `<option value="`+counters+`" selected>`) {
		t.Error("milestone from the link should be chosen")
	}
	post(alice, "/addtask", "msg=task_added", url.Values{"title": {"Order laminate"}, "milestone": {counters}, "next": {tree}})
	post(alice, "/addtask", "msg=task_added", url.Values{"title": {"Mop floor"}, "milestone": {""}})
	laminate := id("tasks", "Order laminate")
	post(alice, "/tasks/"+laminate+"/issues", "task_issue_added", url.Values{"title": {"Colour not chosen"}})

	page := do(alice, http.MethodGet, tree, nil).Body.String()
	inOrder(page, `">Store refit</h2>`, `"tree-name">Counters ready<`, "0/1 done", "1 open issue", "Order laminate", "Colour not chosen",
		`">Second shop</h2>`, `"tree-name">Lease signed<`, ">Not in a project<", "Mop floor")
	// The same task is never listed twice.
	if n := strings.Count(page, `id="task-`+laminate+`"`); n != 1 {
		t.Errorf("task listed %d times", n)
	}
	// A search keeps the view and drops projects with nothing to show.
	found := do(alice, http.MethodGet, tree+"&q=laminate", nil).Body.String()
	inOrder(found, `">Store refit</h2>`, "Order laminate")
	if strings.Contains(found, `">Second shop</h2>`) || strings.Contains(found, "Not in a project") || !strings.Contains(found, "&amp;view=project") {
		t.Error("search should narrow the tree and keep the view")
	}

	// Build a project top down in one go, then add under it in place.
	post(alice, "/tasks/bulk", "msg=milestone_saved&view=project#milestone-", url.Values{"action": {"milestone"}, "next": {tree}, "project_id": {"0"}, "project": {"Kitchen refresh"}, "target": {""}, "milestone": {"Deep clean"}, "due": {"2090-08-01"}, "tasks": {"- Degrease floor\r\n\r\n  Clean   fryer \r\n"}})
	kitchen, clean := id("task_projects", "Kitchen refresh"), id("task_milestones", "Deep clean")
	post(alice, "/tasks/bulk", "#milestone-"+clean, url.Values{"action": {"add_tasks"}, "next": {tree}, "milestone_id": {clean}, "tasks": {"Empty the hood trap"}})
	post(alice, "/tasks/bulk", "milestone_saved", url.Values{"action": {"milestone"}, "next": {tree}, "project_id": {kitchen}, "milestone": {"Inspection"}, "due": {"2090-08-01"}, "tasks": {"Call the inspector"}})
	built := do(alice, http.MethodGet, tree, nil).Body.String()
	inOrder(built, `">Kitchen refresh</h2>`, "0 of 2 milestones", "0/4 to-dos done", "Deep clean", ">Degrease floor<", ">Clean fryer<", ">Empty the hood trap<",
		`value="add_tasks"`, "Inspection", ">Call the inspector<", "Add milestone")
	// Refused as a whole: no half-built project, no empty or oversized to-do.
	post(alice, "/tasks/bulk", "project_invalid", url.Values{"action": {"milestone"}, "project_id": {"0"}, "project": {"Half built"}, "milestone": {"One"}, "due": {"2090-08-01"}, "tasks": {"Fine\n" + strings.Repeat("x", 201)}})
	post(alice, "/tasks/bulk", "project_tasks_invalid", url.Values{"action": {"add_tasks"}, "milestone_id": {clean}, "tasks": {"  \n"}})
	if strings.Contains(do(alice, http.MethodGet, tree, nil).Body.String(), "Half built") {
		t.Error("a refused to-do left a half-built project")
	}
	// The longest allowed list fits in any script; a far larger form is refused.
	post(alice, "/tasks/bulk", "milestone_saved", url.Values{"action": {"milestone"}, "project_id": {kitchen}, "milestone": {"Longest"}, "due": {"2090-08-01"}, "tasks": {strings.Repeat(strings.Repeat("𠀀", 200)+"\r\n", 50)}})
	var longest int
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM tasks WHERE milestone_id = $1 AND char_length(title) = 200", id("task_milestones", "Longest")).Scan(&longest); err != nil || longest != 50 {
		t.Fatalf("longest list saved %d to-dos: %v", longest, err)
	}
	if rec := do(alice, http.MethodPost, "/tasks/bulk", url.Values{"action": {"add_tasks"}, "milestone_id": {clean}, "tasks": {strings.Repeat("x", 200<<10)}}); rec.Code != http.StatusBadRequest {
		t.Errorf("oversized form: %d", rec.Code)
	}
	post(bob, "/tasks/bulk", "project_tasks_invalid", url.Values{"action": {"add_tasks"}, "milestone_id": {clean}, "tasks": {"Mine"}})
	post(member, "/tasks/bulk", "task_forbidden", url.Values{"action": {"add_tasks"}, "milestone_id": {clean}, "tasks": {"Mine"}})

	// Edit the milestone and move it, with its task, to the other project.
	second := id("task_projects", "Second shop")
	post(alice, "/tasks/bulk", "milestone_updated", url.Values{"action": {"edit_milestone"}, "milestone_id": {counters}, "project_id": {second}, "milestone": {"Counters fitted"}, "due": {"2090-04-01"}})
	page = do(alice, http.MethodGet, tree, nil).Body.String()
	inOrder(page, `">Store refit</h2>`, "0 of 0 milestones", `">Second shop</h2>`, `"tree-name">Counters fitted<`, "Order laminate")
	// The list still works while a project has no milestones.
	if list := do(alice, http.MethodGet, "/tasks", nil); list.Code != http.StatusOK || strings.Contains(list.Body.String(), `<option value="0"> `) {
		t.Error("empty project broke the list")
	}
	// Dates stay consistent: a target can't fall before a milestone.
	post(alice, "/tasks/bulk", "project_invalid", url.Values{"action": {"edit_project"}, "project_id": {second}, "project": {"Second shop"}, "target": {"2090-04-15"}})
	post(alice, "/tasks/bulk", "project_invalid", url.Values{"action": {"edit_milestone"}, "milestone_id": {counters}, "project_id": {second}, "milestone": {"Late"}, "due": {"2091-01-01"}})
	post(alice, "/tasks/bulk", "project_updated", url.Values{"action": {"edit_project"}, "project_id": {second}, "project": {"Garland shop"}, "target": {"2090-07-01"}})

	// The edit form shows where the task is and can take it out. A form
	// without the field leaves it alone.
	edit := "/tasks/" + laminate + "/edit"
	if !strings.Contains(do(alice, http.MethodGet, edit, nil).Body.String(), `<option value="`+counters+`" selected>`) {
		t.Error("edit form should show the current milestone")
	}
	place := func() (m int) {
		t.Helper()
		if err := pool.QueryRow(ctx, "SELECT COALESCE(milestone_id, 0) FROM tasks WHERE id = $1", laminate).Scan(&m); err != nil {
			t.Fatal(err)
		}
		return m
	}
	post(alice, edit, "task_updated", url.Values{"title": {"Order laminate"}, "priority": {"high"}})
	if place() == 0 {
		t.Error("an edit without the field moved the task")
	}
	post(alice, edit, "task_updated", url.Values{"title": {"Order laminate"}, "priority": {"high"}, "milestone": {""}})
	if place() != 0 {
		t.Error("task should have left the milestone")
	}

	// Other businesses and members can't see or change any of it.
	if strings.Contains(do(bob, http.MethodGet, tree, nil).Body.String(), "Garland shop") || strings.Contains(do(member, http.MethodGet, tree, nil).Body.String(), "Garland shop") {
		t.Error("project leaked")
	}
	post(bob, "/tasks/bulk", "project_invalid", url.Values{"action": {"edit_project"}, "project_id": {second}, "project": {"Mine"}, "target": {"2090-08-01"}})
	post(bob, "/tasks/bulk", "project_invalid", url.Values{"action": {"edit_milestone"}, "milestone_id": {counters}, "project_id": {second}, "milestone": {"Mine"}, "due": {"2090-04-01"}})
	post(member, "/tasks/bulk", "task_forbidden", url.Values{"action": {"edit_project"}, "project_id": {second}, "project": {"Mine"}, "target": {"2090-08-01"}})
	for _, acct := range []domain.Account{bob, member} {
		if rec := do(acct, http.MethodPost, "/addtask", url.Values{"title": {"Sneaky"}, "milestone": {counters}}); rec.Code != http.StatusUnprocessableEntity {
			t.Errorf("milestone accepted from %s: %d", acct.Role, rec.Code)
		}
	}
}
