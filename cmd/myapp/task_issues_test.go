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

func TestTaskIssueProgressOnStandard(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_task_issue_progress")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	owner := newAccount(t, ctx, pool, "issues-owner@example.test")
	neighbor := newAccount(t, ctx, pool, "other-owner@example.test")
	if _, err := pool.Exec(ctx, "UPDATE subscriptions SET status = 'active', plan = 'standard' WHERE workspace_id = $1", owner.Workspace.ID); err != nil {
		t.Fatal(err)
	}
	repos := repository.New(pool)
	accounts := repository.NewAccountRepository(repos)
	session := func(a domain.Account) *http.Cookie {
		t.Helper()
		raw := sha256.Sum256([]byte(a.User.Email))
		token := base64.RawURLEncoding.EncodeToString(raw[:])
		hash := sha256.Sum256([]byte(token))
		if err := accounts.CreateSession(ctx, a.User.ID, hash[:], time.Now().Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
		return &http.Cookie{Name: handlers.SessionCookie, Value: token}
	}
	ownerSession, neighborSession := session(owner), session(neighbor)
	tasks := services.NewTaskService(repository.NewTaskRepository(repos))
	createTask := func(title string) int {
		t.Helper()
		task, err := tasks.CreateTask(ctx, domain.Task{WorkspaceID: owner.Workspace.ID, Title: title})
		if err != nil {
			t.Fatal(err)
		}
		return task.ID
	}
	taskID := createTask("Prepare the opening shift")
	id := strconv.Itoa(taskID)
	second := strconv.Itoa(createTask("Prepare the closing shift"))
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
	redirect := func(cookie *http.Cookie, path string, form url.Values, key, value string) {
		t.Helper()
		rec := do(cookie, http.MethodPost, path, form)
		destination := rec.Header().Get("Location")
		u, err := url.Parse(destination)
		if rec.Code != http.StatusSeeOther || err != nil || u.Path != "/tasks" || u.Query().Get(key) != value {
			t.Fatalf("%s: got %d and %q, want redirect with %s=%s", path, rec.Code, destination, key, value)
		}
	}
	page := func(path string, cookie *http.Cookie) string {
		t.Helper()
		rec := do(cookie, http.MethodGet, path, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s: got %d, want 200", path, rec.Code)
		}
		return rec.Body.String()
	}
	assertProgress := func(percent, resolved int) {
		t.Helper()
		body := page("/tasks", ownerSession)
		want := []string{"Issues · " + strconv.Itoa(percent) + "%", strconv.Itoa(resolved) + " of 3 resolved", `value="` + strconv.Itoa(percent) + `" aria-labelledby="issue-progress-` + id + `"`}
		for _, marker := range want {
			if !strings.Contains(body, marker) {
				t.Fatalf("expected %q in task progress", marker)
			}
		}
	}

	issuePath := "/tasks/" + id + "/issues"
	if !strings.Contains(page("/tasks", ownerSession), `action="`+issuePath+`"`) {
		t.Fatal("Standard owner is missing the add-issue form")
	}
	redirect(ownerSession, issuePath, url.Values{"title": {"  "}}, "err", "task_issue_title")
	redirect(neighborSession, issuePath, url.Values{"title": {"Someone else's issue"}}, "err", "task_issue_missing")
	for _, title := range []string{"Restock bags", "Check the till", "Review the opening checklist"} {
		redirect(ownerSession, issuePath, url.Values{"title": {title}}, "msg", "task_issue_added")
	}
	assertProgress(0, 0)
	if strings.Contains(page("/tasks", neighborSession), "Restock bags") {
		t.Fatal("another workspace's issues appeared in the task list")
	}

	issueRows, err := tasks.TaskIssues(ctx, owner.Workspace.ID, []int{taskID})
	if err != nil {
		t.Fatal(err)
	}
	issues := issueRows[taskID]
	if len(issues) != 3 {
		t.Fatalf("got %d issues, want 3", len(issues))
	}
	suffix := "/" + strconv.Itoa(issues[0].ID) + "/status"
	resolve := url.Values{"status": {"resolved"}}
	redirect(neighborSession, issuePath+suffix, resolve, "err", "task_issue_missing")
	redirect(ownerSession, "/tasks/"+second+"/issues"+suffix, resolve, "err", "task_issue_missing")
	assertProgress(0, 0)
	for i, issue := range issues {
		redirect(ownerSession, issuePath+"/"+strconv.Itoa(issue.ID)+"/status", resolve, "msg", "task_issue_resolved")
		assertProgress(100*(i+1)/len(issues), i+1)
	}
	redirect(ownerSession, issuePath+suffix, resolve, "msg", "task_issue_resolved")
	assertProgress(100, 3)
	redirect(ownerSession, issuePath+suffix, url.Values{"status": {"open"}}, "msg", "task_issue_reopened")
	assertProgress(66, 2)

	// Staff work from My Day: issues on their own tasks show there, and
	// resolving one returns them to My Day.
	var staffID int
	if err := pool.QueryRow(ctx, `INSERT INTO staff (workspace_id, first_name, last_name, job_role, email, status)
		VALUES ($1, 'Pat', 'Owner', 'Manager', $2, 'active') RETURNING id`, owner.Workspace.ID, owner.User.Email).Scan(&staffID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "UPDATE tasks SET staff_id = $1 WHERE id = $2", staffID, taskID); err != nil {
		t.Fatal(err)
	}
	myDay := page("/myday", ownerSession)
	if !strings.Contains(myDay, "Restock bags") || !strings.Contains(myDay, "2 of 3 resolved") || !strings.Contains(myDay, `action="`+issuePath+`"`) {
		t.Fatal("My Day should show the task's issues with the add form")
	}
	rec := do(ownerSession, http.MethodPost, issuePath+suffix, url.Values{"status": {"resolved"}, "next": {"/myday"}})
	if u, _ := url.Parse(rec.Header().Get("Location")); rec.Code != http.StatusSeeOther || u.Path != "/myday" || u.Query().Get("msg") != "task_issue_resolved" {
		t.Fatalf("resolve from My Day: got %d %q", rec.Code, rec.Header().Get("Location"))
	}

	// An issue added by mistake can be deleted while the task is open, but
	// not from another workspace or another task.
	redirect(ownerSession, issuePath, url.Values{"title": {"Typo issue"}}, "msg", "task_issue_added")
	issueRows, err = tasks.TaskIssues(ctx, owner.Workspace.ID, []int{taskID})
	if err != nil {
		t.Fatal(err)
	}
	typo := strconv.Itoa(issueRows[taskID][len(issueRows[taskID])-1].ID)
	redirect(neighborSession, issuePath+"/"+typo+"/delete", nil, "err", "task_issue_missing")
	redirect(ownerSession, "/tasks/"+second+"/issues/"+typo+"/delete", nil, "err", "task_issue_missing")
	redirect(ownerSession, issuePath+"/"+typo+"/delete", nil, "msg", "task_issue_deleted")
	redirect(ownerSession, issuePath+"/"+typo+"/delete", nil, "err", "task_issue_missing")
	assertProgress(100, 3)

	redirect(ownerSession, "/tasks/"+id+"/action", url.Values{"action": {"done"}}, "msg", "task_done")
	done := page("/tasks?status=done", ownerSession)
	if !strings.Contains(done, "3 of 3 resolved") || strings.Contains(done, `action="`+issuePath+`"`) || strings.Contains(done, issuePath+"/"+strconv.Itoa(issues[0].ID)+"/delete") {
		t.Fatal("the completed task should retain its issue history and hide the add form")
	}
	redirect(ownerSession, issuePath+suffix, resolve, "err", "task_issue_closed")
	redirect(ownerSession, issuePath, url.Values{"title": {"After completion"}}, "err", "task_issue_closed")
	redirect(ownerSession, issuePath+"/"+strconv.Itoa(issues[0].ID)+"/delete", nil, "err", "task_issue_closed")
	redirect(ownerSession, "/tasks/"+id+"/delete", nil, "msg", "task_deleted")
	var remaining int
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM task_issues WHERE task_id = $1", taskID).Scan(&remaining); err != nil || remaining != 0 {
		t.Fatalf("deleted task has %d issues, error %v", remaining, err)
	}
}
