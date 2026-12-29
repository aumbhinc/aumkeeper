package main

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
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

// TestTaskEditAndAssigneeOnly covers editing a task and the rule that staff
// may only work on their own tasks, while owners and admins may work any.
func TestTaskEditAndAssigneeOnly(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_task_edit")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	repos := repository.New(pool)
	accounts := repository.NewAccountRepository(repos)
	owner := newAccount(t, ctx, pool, "edit-owner@example.test")
	neighbor := newAccount(t, ctx, pool, "edit-neighbor@example.test")
	sam, err := accounts.UpsertUser(ctx, "sam@example.test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO workspace_members (workspace_id, user_id, role) VALUES ($1, $2, 'member')`, owner.Workspace.ID, sam.ID); err != nil {
		t.Fatal(err)
	}
	staff := func(ws int, first, email string) int {
		t.Helper()
		var id int
		if err := pool.QueryRow(ctx, `INSERT INTO staff (workspace_id, first_name, last_name, job_role, email, status)
			VALUES ($1, $2, 'Lee', 'Clerk', $3, 'active') RETURNING id`, ws, first, email).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	samStaff := staff(owner.Workspace.ID, "Sam", "sam@example.test")
	alexStaff := staff(owner.Workspace.ID, "Alex", "alex@example.test")
	outsider := staff(neighbor.Workspace.ID, "Nora", "nora@example.test")

	session := func(u domain.User) *http.Cookie {
		t.Helper()
		raw := sha256.Sum256([]byte(u.Email))
		token := base64.RawURLEncoding.EncodeToString(raw[:])
		hash := sha256.Sum256([]byte(token))
		if err := accounts.CreateSession(ctx, u.ID, hash[:], time.Now().Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
		return &http.Cookie{Name: handlers.SessionCookie, Value: token}
	}
	ownerSession, samSession, neighborSession := session(owner.User), session(sam), session(neighbor.User)

	tasks := services.NewTaskService(repository.NewTaskRepository(repos))
	create := func(title string, staffID int) string {
		t.Helper()
		task, err := tasks.CreateTask(ctx, domain.Task{WorkspaceID: owner.Workspace.ID, Title: title, StaffID: staffID})
		if err != nil {
			t.Fatal(err)
		}
		return strconv.Itoa(task.ID)
	}
	samsTask := create("Count the till", samStaff)
	alexsTask := create("Mop the floor", alexStaff)

	app := secureHandler(buildRoutes(render.NewRenderer(loadTemplates(t), false), pool), false)
	do := func(cookie *http.Cookie, method, path string, form url.Values) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, "https://app.test"+path, strings.NewReader(form.Encode()))
		req.AddCookie(cookie)
		if method == http.MethodPost {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			req.Header.Set("Origin", "https://app.test")
		}
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, req)
		return rec
	}
	expect := func(cookie *http.Cookie, path string, form url.Values, key, value string) {
		t.Helper()
		rec := do(cookie, http.MethodPost, path, form)
		u, err := url.Parse(rec.Header().Get("Location"))
		if rec.Code != http.StatusSeeOther || err != nil || u.Query().Get(key) != value {
			t.Fatalf("POST %s: got %d %q, want %s=%s", path, rec.Code, rec.Header().Get("Location"), key, value)
		}
	}
	get := func(cookie *http.Cookie, path string) string {
		t.Helper()
		rec := do(cookie, http.MethodGet, path, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s: got %d", path, rec.Code)
		}
		return rec.Body.String()
	}
	task := func(id string) domain.Task {
		t.Helper()
		n, _ := strconv.Atoi(id)
		got, err := tasks.GetTask(ctx, owner.Workspace.ID, n)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}

	// Editing: the form is prefilled, saves every field, and validates.
	if body := get(ownerSession, "/tasks/"+alexsTask+"/edit"); !strings.Contains(body, `value="Mop the floor"`) || !strings.Contains(body, `action="/tasks/`+alexsTask+`/edit"`) {
		t.Fatal("edit form should be prefilled and post back to the task")
	}
	if !strings.Contains(get(ownerSession, "/tasks"), `href="/tasks/`+alexsTask+`/edit`) {
		t.Fatal("owners should see an Edit link on open tasks")
	}
	edit := url.Values{
		"title": {"  Mop   the back room  "}, "notes": {"Use the blue bucket"}, "priority": {"high"},
		"dueDate": {"2030-01-15"}, "staff": {strconv.Itoa(samStaff)}, "needsCheck": {"1"},
	}
	expect(ownerSession, "/tasks/"+alexsTask+"/edit", edit, "msg", "task_updated")
	got := task(alexsTask)
	if got.Title != "Mop the back room" || got.Notes != "Use the blue bucket" || got.Priority != "high" ||
		got.StaffID != samStaff || !got.NeedsCheck || got.DueDate == nil || got.DueDate.Format("2006-01-02") != "2030-01-15" {
		t.Fatalf("edit not saved: %+v", got)
	}
	bad := url.Values{"title": {""}, "priority": {"medium"}}
	if rec := do(ownerSession, http.MethodPost, "/tasks/"+alexsTask+"/edit", bad); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("empty title: got %d, want 422", rec.Code)
	}
	foreign := url.Values{"title": {"x"}, "priority": {"medium"}, "staff": {strconv.Itoa(outsider)}}
	if rec := do(ownerSession, http.MethodPost, "/tasks/"+alexsTask+"/edit", foreign); rec.Code != http.StatusUnprocessableEntity || task(alexsTask).StaffID != samStaff {
		t.Fatalf("assigning staff from another business: got %d", rec.Code)
	}
	expect(neighborSession, "/tasks/"+alexsTask+"/edit", edit, "err", "task_missing")
	expect(samSession, "/tasks/"+alexsTask+"/edit", edit, "err", "task_edit_forbidden")
	// Unassign it, and give it back to Alex for the permission checks below.
	expect(ownerSession, "/tasks/"+alexsTask+"/edit", url.Values{"title": {"Mop the back room"}, "priority": {"high"}}, "msg", "task_updated")
	if got := task(alexsTask); got.StaffID != 0 || got.DueDate != nil || got.NeedsCheck {
		t.Fatalf("clearing fields not saved: %+v", got)
	}
	expect(ownerSession, "/tasks/"+alexsTask+"/edit", url.Values{"title": {"Mop the back room"}, "priority": {"high"}, "staff": {strconv.Itoa(alexStaff)}}, "msg", "task_updated")

	// Assignee only: Sam can work his own task, not Alex's.
	tasksPage := get(samSession, "/tasks")
	if strings.Contains(tasksPage, `href="/tasks/`+alexsTask+`/edit`) {
		t.Fatal("members should not see Edit")
	}
	expect(samSession, "/tasks/"+alexsTask+"/action", url.Values{"action": {"start"}}, "err", "task_not_yours")
	expect(samSession, "/tasks/"+alexsTask+"/issues", url.Values{"title": {"Not mine"}}, "err", "task_not_yours")
	if task(alexsTask).Status != domain.TaskTodo {
		t.Fatal("Sam should not have started Alex's task")
	}
	expect(samSession, "/tasks/"+samsTask+"/action", url.Values{"action": {"start"}}, "msg", "task_start")
	expect(samSession, "/tasks/"+samsTask+"/issues", url.Values{"title": {"Short by $5"}}, "msg", "task_issue_added")
	// Owners can still work anyone's task.
	expect(ownerSession, "/tasks/"+alexsTask+"/action", url.Values{"action": {"start"}}, "msg", "task_start")

	// Finished tasks can't be edited until reopened.
	expect(ownerSession, "/tasks/"+samsTask+"/action", url.Values{"action": {"done"}}, "msg", "task_done")
	expect(ownerSession, "/tasks/"+samsTask+"/edit", edit, "err", "task_edit_closed")

	// Repeating tasks: finishing one adds the next, once; cancelling one
	// does too; work that needs checking repeats when it's approved.
	occurrences := func(title string) []domain.Task {
		t.Helper()
		all, err := tasks.ListTasks(ctx, owner.Workspace.ID, repository.TaskFilter{})
		if err != nil {
			t.Fatal(err)
		}
		var out []domain.Task
		for _, task := range all {
			if task.Title == title {
				out = append(out, task)
			}
		}
		return out
	}
	openOne := func(title string) domain.Task {
		t.Helper()
		for _, task := range occurrences(title) {
			if task.Status == domain.TaskTodo {
				return task
			}
		}
		t.Fatalf("no open %q", title)
		return domain.Task{}
	}
	weekly := create("Order milk", samStaff)
	expect(ownerSession, "/tasks/"+weekly+"/edit", url.Values{
		"title": {"Order milk"}, "priority": {"medium"}, "staff": {strconv.Itoa(samStaff)},
		"dueDate": {"2030-01-07"}, "repeat": {"weekly"},
	}, "msg", "task_updated")
	if body := get(ownerSession, "/tasks/"+weekly+"/edit"); !strings.Contains(body, `<option value="weekly" selected>`) {
		t.Fatal("edit form should show the saved repeat")
	}
	if !strings.Contains(get(ownerSession, "/tasks"), "Repeats weekly") {
		t.Fatal("the task card should say it repeats")
	}
	if rec := do(ownerSession, http.MethodPost, "/tasks/"+weekly+"/edit", url.Values{"title": {"Order milk"}, "priority": {"medium"}, "repeat": {"hourly"}}); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("unknown repeat: got %d, want 422", rec.Code)
	}
	expect(samSession, "/tasks/"+weekly+"/action", url.Values{"action": {"done"}}, "msg", "task_done")
	next := openOne("Order milk")
	if next.DueDate == nil || next.DueDate.Format("2006-01-02") != "2030-01-14" || next.StaffID != samStaff || next.Repeat != "weekly" {
		t.Fatalf("next occurrence: %+v", next)
	}
	expect(ownerSession, "/tasks/"+weekly+"/action", url.Values{"action": {"reopen"}}, "msg", "task_reopen")
	expect(ownerSession, "/tasks/"+weekly+"/action", url.Values{"action": {"done"}}, "msg", "task_done")
	if n := len(occurrences("Order milk")); n != 2 {
		t.Fatalf("finishing a task twice should add one next occurrence, have %d", n)
	}

	daily := create("Wipe the counter", samStaff)
	expect(ownerSession, "/tasks/"+daily+"/edit", url.Values{"title": {"Wipe the counter"}, "priority": {"low"}, "staff": {strconv.Itoa(samStaff)}, "repeat": {"daily"}}, "msg", "task_updated")
	expect(ownerSession, "/tasks/"+daily+"/action", url.Values{"action": {"cancel"}}, "msg", "task_cancel")
	if openOne("Wipe the counter").DueDate == nil {
		t.Fatal("a repeat without a due date should get one from today")
	}

	checked := create("Face the shelves", samStaff)
	expect(ownerSession, "/tasks/"+checked+"/edit", url.Values{"title": {"Face the shelves"}, "priority": {"medium"}, "staff": {strconv.Itoa(samStaff)}, "repeat": {"monthly"}, "needsCheck": {"1"}}, "msg", "task_updated")
	expect(samSession, "/tasks/"+checked+"/action", url.Values{"action": {"done"}}, "msg", "task_done")
	if n := len(occurrences("Face the shelves")); n != 1 {
		t.Fatalf("work waiting to be checked should not repeat yet, have %d", n)
	}
	expect(ownerSession, "/tasks/"+checked+"/action", url.Values{"action": {"approve"}}, "msg", "task_approve")
	if n := len(occurrences("Face the shelves")); n != 2 {
		t.Fatalf("approved work should repeat, have %d", n)
	}

	// Comments: the assignee and managers can comment; others can't.
	note := create("Check the freezer", samStaff)
	expect(samSession, "/tasks/"+note+"/comments", url.Values{"body": {"  It's at -10°F  "}}, "msg", "task_comment_added")
	expect(ownerSession, "/tasks/"+note+"/comments", url.Values{"body": {"Thanks, keep an eye on it"}}, "msg", "task_comment_added")
	expect(samSession, "/tasks/"+note+"/comments", url.Values{"body": {"   "}}, "err", "task_comment_body")
	expect(samSession, "/tasks/"+note+"/comments", url.Values{"body": {strings.Repeat("x", 1001)}}, "err", "task_comment_body")
	other := create("Clean the vents", alexStaff)
	expect(samSession, "/tasks/"+other+"/comments", url.Values{"body": {"Not my task"}}, "err", "task_not_yours")
	expect(neighborSession, "/tasks/"+note+"/comments", url.Values{"body": {"Hello"}}, "err", "task_missing")
	if body := get(samSession, "/myday"); !strings.Contains(body, "It&#39;s at -10°F") || !strings.Contains(body, "Thanks, keep an eye on it") || !strings.Contains(body, "Comments · 2") {
		t.Fatal("My Day should show the task's comments")
	}
	if strings.Contains(get(neighborSession, "/tasks"), "keep an eye on it") {
		t.Fatal("another business saw these comments")
	}

	// Search matches title or notes, case-insensitively; % is literal.
	expect(ownerSession, "/tasks/"+other+"/edit", url.Values{"title": {"Clean the vents"}, "priority": {"medium"}, "staff": {strconv.Itoa(alexStaff)}, "notes": {"Use 100% vinegar"}}, "msg", "task_updated")
	found := get(ownerSession, "/tasks?status=all&q=FREEZER")
	if !strings.Contains(found, "Check the freezer") || strings.Contains(found, "Clean the vents") {
		t.Fatal("search by title should only show the matching task")
	}
	if found := get(ownerSession, "/tasks?status=all&q=100%25"); !strings.Contains(found, "Clean the vents") || strings.Contains(found, "Check the freezer") {
		t.Fatal("search by notes, with a literal %, should find the vents task")
	}
	if !strings.Contains(get(ownerSession, "/tasks?q=nothing-like-this"), "No tasks match your search.") {
		t.Fatal("an empty search should say so")
	}

	// Bulk: owners reassign or cancel several open tasks at once.
	if !strings.Contains(get(ownerSession, "/tasks"), `form="task-bulk"`) || strings.Contains(get(samSession, "/tasks"), `form="task-bulk"`) {
		t.Fatal("only owners and admins should get bulk selection")
	}
	for _, page := range []string{"/tasks", "/tasks?view=project"} {
		if body := get(ownerSession, page); !strings.Contains(body, `<input type="checkbox" data-bulk-all`) || !strings.Contains(body, `data-bulk-max="200"`) {
			t.Fatalf("%s should offer Select all, up to one action's limit", page)
		}
	}
	if strings.Contains(get(samSession, "/tasks"), `<input type="checkbox" data-bulk-all`) || strings.Contains(get(ownerSession, "/tasks?status=done"), `<input type="checkbox" data-bulk-all`) {
		t.Fatal("Select all is only for owners and admins, on lists with open tasks")
	}
	b1, b2 := create("Restock cups", alexStaff), create("Restock lids", 0)
	expect(ownerSession, "/tasks/bulk", url.Values{"action": {"assign"}, "staff": {strconv.Itoa(samStaff)}, "id": {b1, b2}}, "msg", "task_bulk_assigned")
	if task(b1).StaffID != samStaff || task(b2).StaffID != samStaff {
		t.Fatal("bulk assign did not reassign both tasks")
	}
	expect(ownerSession, "/tasks/bulk", url.Values{"action": {"assign"}, "staff": {strconv.Itoa(outsider)}, "id": {b1}}, "err", "task_bulk_staff")
	expect(ownerSession, "/tasks/bulk", url.Values{"action": {"assign"}, "staff": {strconv.Itoa(alexStaff)}}, "err", "task_bulk_none")
	expect(samSession, "/tasks/bulk", url.Values{"action": {"cancel"}, "id": {b1}}, "err", "task_forbidden")
	expect(neighborSession, "/tasks/bulk", url.Values{"action": {"cancel"}, "id": {b1, b2}}, "msg", "task_bulk_cancelled")
	if task(b1).Status != domain.TaskTodo {
		t.Fatal("another business cancelled these tasks")
	}
	expect(ownerSession, "/tasks/bulk", url.Values{"action": {"cancel"}, "reason": {"Supplier out"}, "id": {b1, b2}}, "msg", "task_bulk_cancelled")
	if got := task(b1); got.Status != domain.TaskCancelled || got.CancelReason != "Supplier out" || task(b2).Status != domain.TaskCancelled {
		t.Fatalf("bulk cancel: %+v", got)
	}
}
