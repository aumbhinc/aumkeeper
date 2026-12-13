package main

import (
	"context"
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
	"aumkeeper/internal/services"
)

func TestMyDayWithoutDB(t *testing.T) {
	rec := httptest.NewRecorder()
	handlers.NewMyDayHandler(render.NewRenderer(loadTemplates(t), false), nil, nil, nil).
		ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/myday", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "can't be loaded right now") {
		t.Fatalf("my day without DB: %d", rec.Code)
	}
}

// End-to-end: a team member's login finds their staff record by email,
// they clock in, finish a task that needs checking, the owner sends it
// back with a note, they redo it, and the owner approves it.
func TestMyDayFlow(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_myday")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	repos := repository.New(pool)
	staffRepo := repository.NewStaffRepository(repos)
	staffSvc := services.NewStaffService(staffRepo)
	clock := services.NewTimeClockService(staffRepo, repository.NewTimeEntryRepository(repos))
	tasks := services.NewTaskService(repository.NewTaskRepository(repos))
	myday := services.NewMyDayService(repository.NewMyDayRepository(repos), tasks, clock, nil)
	r := render.NewRenderer(loadTemplates(t), false)
	mux := http.NewServeMux()
	md := handlers.NewMyDayHandler(r, myday, tasks, nil)
	mux.Handle("/myday", md)
	mux.Handle("/myday/", md)
	th := handlers.NewTasksHandler(r, tasks, staffSvc, nil)
	mux.Handle("/tasks", th)
	mux.Handle("/addtask", th)
	mux.Handle("POST /tasks/{id}/action", th)

	owner := newAccount(t, ctx, pool, "owner@example.com")
	owner.Role = domain.RoleOwner
	ws := owner.Workspace.ID
	// A member of the owner's workspace.
	accounts := repository.NewAccountRepository(repos)
	u, err := accounts.UpsertUser(ctx, "Sam@Example.com")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO workspace_members (workspace_id, user_id, role) VALUES ($1, $2, 'member')`, ws, u.ID); err != nil {
		t.Fatal(err)
	}
	member := domain.Account{User: u, Workspace: owner.Workspace, Role: domain.RoleMember}

	send := func(acct domain.Account, method, target string, form url.Values) *httptest.ResponseRecorder {
		t.Helper()
		var req *http.Request
		if form != nil {
			req = httptest.NewRequest(method, target, strings.NewReader(form.Encode()))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		} else {
			req = httptest.NewRequest(method, target, nil)
		}
		rec := httptest.NewRecorder()
		asAccount(acct, mux).ServeHTTP(rec, req)
		return rec
	}
	page := func(acct domain.Account) string {
		t.Helper()
		return html.UnescapeString(send(acct, http.MethodGet, "/myday", nil).Body.String())
	}

	// No staff record yet: a clear message.
	if body := page(member); !strings.Contains(body, "Ask your manager to use this email") || !strings.Contains(body, u.Email) {
		t.Fatal("unlinked member should see which email to share with their manager")
	}
	sam, err := staffSvc.CreateStaff(ctx, domain.Staff{WorkspaceID: ws, FirstName: "Sam", LastName: "Lee", Role: "Cashier", Email: "sam@example.com", PhoneNumber: "555-123-4567"})
	if err != nil {
		t.Fatal(err)
	}
	if body := page(member); !strings.Contains(body, "Hi, Sam Lee") || !strings.Contains(body, "Not clocked in") {
		t.Fatal("member should be linked by email and see their day")
	}

	// Clock in from My day.
	if rec := send(member, http.MethodPost, "/myday/clock", url.Values{"action": {"in"}}); rec.Header().Get("Location") != "/myday?msg=in" {
		t.Fatalf("clock in: %s", rec.Header().Get("Location"))
	}
	if !strings.Contains(page(member), "On the clock") {
		t.Fatal("should show on the clock")
	}
	// Nothing assigned yet: the empty state, and no next task.
	if body := page(member); !strings.Contains(body, "Nothing assigned to you right now") || strings.Contains(body, `id="h-next"`) {
		t.Fatal("empty day should say nothing is assigned and offer no next task")
	}

	// A task that needs checking.
	task, err := tasks.CreateTask(ctx, domain.Task{WorkspaceID: ws, StaffID: sam.ID, Title: "Face the shelves", Priority: "medium", NeedsCheck: true})
	if err != nil {
		t.Fatal(err)
	}
	act := func(acct domain.Account, action string, extra url.Values) string {
		t.Helper()
		f := url.Values{"action": {action}, "next": {"/myday"}}
		for k, v := range extra {
			f[k] = v
		}
		return send(acct, http.MethodPost, "/tasks/"+itoa(task.ID)+"/action", f).Header().Get("Location")
	}
	act(member, "done", nil)
	got, _ := tasks.GetTask(ctx, ws, task.ID)
	if got.Status != domain.TaskSubmitted {
		t.Fatalf("needs-check task should wait for a check, got %s", got.Status)
	}
	if loc := act(member, "approve", nil); !strings.Contains(loc, "task_check_forbidden") {
		t.Fatalf("member approving own work: %s", loc)
	}
	if body := page(owner); !strings.Contains(body, "Waiting for your check (1)") || !strings.Contains(body, "Face the shelves") {
		t.Fatal("owner should see work to check")
	}
	if loc := act(owner, "sendback", nil); !strings.Contains(loc, "task_note_needed") {
		t.Fatalf("send back without a note: %s", loc)
	}
	act(owner, "sendback", url.Values{"note": {"Front-face the top shelf too"}})
	if body := page(member); !strings.Contains(body, "1 sent back to fix") || !strings.Contains(body, "Sent back: Front-face the top shelf too") {
		t.Fatal("member should see the work sent back with the note")
	}
	act(member, "done", nil)
	act(owner, "approve", nil)
	got, _ = tasks.GetTask(ctx, ws, task.ID)
	if got.Status != domain.TaskDone || got.CompletedAt == nil {
		t.Fatalf("approved task: %+v", got)
	}

	// Clock out.
	if rec := send(member, http.MethodPost, "/myday/clock", url.Values{"action": {"out"}}); rec.Header().Get("Location") != "/myday?msg=out" {
		t.Fatalf("clock out: %s", rec.Header().Get("Location"))
	}
}

// The next-task card goes to the first open task on the page, and a
// clock-in from an earlier day is flagged (#427).
func TestMyDayNextTaskAndStaleClock(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_myday_next")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	repos := repository.New(pool)
	staffRepo := repository.NewStaffRepository(repos)
	staffSvc := services.NewStaffService(staffRepo)
	clock := services.NewTimeClockService(staffRepo, repository.NewTimeEntryRepository(repos))
	tasks := services.NewTaskService(repository.NewTaskRepository(repos))
	myday := services.NewMyDayService(repository.NewMyDayRepository(repos), tasks, clock, nil)
	r := render.NewRenderer(loadTemplates(t), false)
	owner := newAccount(t, ctx, pool, "next-owner@example.com")
	owner.Role = domain.RoleOwner
	ws := owner.Workspace.ID
	accounts := repository.NewAccountRepository(repos)
	u, err := accounts.UpsertUser(ctx, "next-sam@example.com")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO workspace_members (workspace_id, user_id, role) VALUES ($1, $2, 'member')`, ws, u.ID); err != nil {
		t.Fatal(err)
	}
	member := domain.Account{User: u, Workspace: owner.Workspace, Role: domain.RoleMember}
	sam, err := staffSvc.CreateStaff(ctx, domain.Staff{WorkspaceID: ws, FirstName: "Sam", LastName: "Lee", Role: "Cook", Email: "next-sam@example.com", PhoneNumber: "555-123-4567"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tasks.CreateTask(ctx, domain.Task{WorkspaceID: ws, StaffID: sam.ID, Title: "Restock the cooler", Priority: "medium"}); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.Handle("/myday", asAccount(member, handlers.NewMyDayHandler(r, myday, tasks, time.UTC)))
	body := func() string {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/myday", nil))
		return rec.Body.String()
	}
	if b := body(); !strings.Contains(b, `id="h-next"`) || !strings.Contains(b, "Restock the cooler") {
		t.Fatal("first open task should be the next task")
	}
	// Clocked in from two days ago and never clocked out: flagged.
	if _, err := pool.Exec(ctx, `INSERT INTO time_entries (staff_id, clock_in) VALUES ($1, NOW() - INTERVAL '50 hours')`, sam.ID); err != nil {
		t.Fatal(err)
	}
	if b := body(); !strings.Contains(b, "still clocked in from") {
		t.Fatal("a clock-in from an earlier day should be flagged")
	}
}
