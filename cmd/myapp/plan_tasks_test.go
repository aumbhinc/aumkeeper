package main

import (
	"context"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"aumkeeper/db"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
)

// TestPlanTasks covers saving a business plan as tasks (#413): the plan
// survives sign-in in a cookie, nothing is created until the owner
// confirms, a retried confirmation creates the tasks once, and members and
// other workspaces are kept out.
func TestPlanTasks(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_plan_tasks")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	accounts := repository.NewAccountRepository(repository.New(pool))
	owner := newAccount(t, ctx, pool, "plan-owner@example.test")
	neighbor := newAccount(t, ctx, pool, "plan-neighbor@example.test")
	ws, theirWS := owner.Workspace.ID, neighbor.Workspace.ID
	member, err := accounts.UpsertUser(ctx, "clerk@plan.test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO workspace_members (workspace_id, user_id, role) VALUES ($1, $2, 'member')`, ws, member.ID); err != nil {
		t.Fatal(err)
	}
	handler := secureHandler(buildRoutes(render.NewRenderer(loadTemplates(t), false), pool), false)
	logins := 0
	login := func(userID int) *browser {
		t.Helper()
		logins++
		token := strings.Repeat("q", 40) + strconv.Itoa(100+logins)
		if err := accounts.CreateSession(ctx, userID, scheduleTokenHash(token), time.Now().Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
		return &browser{t: t, app: handler, cookies: map[string]string{"aumkeeper_session": token}}
	}
	office, clerk, other := login(owner.User.ID), login(member.ID), login(neighbor.User.ID)
	visitor := &browser{t: t, app: handler, cookies: map[string]string{}}

	count := func(table string, workspace int) int {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM `+table+` WHERE workspace_id = $1`, workspace).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	tokenRe := regexp.MustCompile(`name="token" value="([^"]+)"`)
	formToken := func(page string) string {
		t.Helper()
		m := tokenRe.FindStringSubmatch(page)
		if m == nil {
			t.Fatalf("no form token on the page:\n%s", page)
		}
		return m[1]
	}
	confirmForm := func(token string, keys ...string) url.Values {
		return url.Values{"token": {token}, "stage": {"launching"}, "idea": {"Test cafe"}, "key": keys, "confirm": {"yes"}}
	}

	t.Run("the plan waits through sign-in and creates nothing", func(t *testing.T) {
		rec := visitor.do(http.MethodPost, "/plan-tasks/handoff", url.Values{"stage": {"launching"}, "idea": {"Test cafe"}, "key": {"costs", "setup", "demand"}})
		if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/plan-tasks" {
			t.Fatalf("handoff: %d %q", rec.Code, rec.Header().Get("Location"))
		}
		var c *http.Cookie
		for _, got := range rec.Result().Cookies() {
			if got.Name == "aum_plan_tasks" {
				c = got
			}
		}
		if c == nil || !c.HttpOnly || c.MaxAge != 3600 || c.SameSite != http.SameSiteLaxMode {
			t.Fatalf("cookie: %+v", c)
		}
		// Signed out, the confirmation page asks for sign-in.
		if rec := visitor.do(http.MethodGet, "/plan-tasks", nil); rec.Code != http.StatusSeeOther || !strings.Contains(rec.Header().Get("Location"), "err=signin") {
			t.Errorf("signed out: %d %q", rec.Code, rec.Header().Get("Location"))
		}
		office.cookies["aum_plan_tasks"] = c.Value
		page := office.page("/plan-tasks")
		for _, want := range []string{"Test cafe", "Getting ready to open", "Confirm what you must register before you open", "not created yet", "Start here"} {
			if !strings.Contains(page, want) {
				t.Errorf("page misses %q", want)
			}
		}
		if count("tasks", ws) != 0 || count("startup_plans", ws) != 0 {
			t.Error("reviewing the plan must create nothing")
		}
	})

	t.Run("confirmation is explicit and refuses tampered plans", func(t *testing.T) {
		tok := formToken(office.page("/plan-tasks"))
		form := confirmForm(tok, "costs", "setup", "demand")
		form.Del("confirm")
		if rec := office.do(http.MethodPost, "/plan-tasks", form); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "No tasks were created") {
			t.Errorf("no confirmation: %d", rec.Code)
		}
		if rec := office.do(http.MethodPost, "/plan-tasks", confirmForm(tok, "actuals")); rec.Code != http.StatusBadRequest {
			t.Errorf("a check the stage cannot show: %d, want 400", rec.Code)
		}
		if rec := office.do(http.MethodPost, "/plan-tasks", confirmForm(tok, "costs", "costs")); rec.Code != http.StatusBadRequest {
			t.Errorf("a repeated check: %d, want 400", rec.Code)
		}
		if rec := office.do(http.MethodPost, "/plan-tasks", confirmForm(tok)); rec.Code != http.StatusBadRequest {
			t.Errorf("no checks: %d, want 400", rec.Code)
		}
		if count("tasks", ws) != 0 || count("startup_plans", ws) != 0 {
			t.Fatal("a refused confirmation must create nothing")
		}
	})

	t.Run("members cannot confirm", func(t *testing.T) {
		if rec := clerk.do(http.MethodGet, "/plan-tasks", nil); rec.Code != http.StatusForbidden {
			t.Errorf("GET: %d, want 403", rec.Code)
		}
		if rec := clerk.do(http.MethodPost, "/plan-tasks", confirmForm("m1", "costs")); rec.Code != http.StatusForbidden {
			t.Errorf("POST: %d, want 403", rec.Code)
		}
		if count("tasks", ws) != 0 {
			t.Error("a member created tasks")
		}
	})

	t.Run("confirming creates the tasks once, however often it is sent", func(t *testing.T) {
		tok := formToken(office.page("/plan-tasks"))
		form := confirmForm(tok, "costs", "setup", "demand")
		rec := office.do(http.MethodPost, "/plan-tasks", form)
		if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/tasks" {
			t.Fatalf("confirm: %d %q", rec.Code, rec.Header().Get("Location"))
		}
		if _, still := office.cookies["aum_plan_tasks"]; still {
			t.Error("the waiting plan should be cleared once its tasks exist")
		}
		for range 2 { // a double tap or the back button
			if rec := office.do(http.MethodPost, "/plan-tasks", form); rec.Code != http.StatusSeeOther {
				t.Errorf("retry: %d, want 303", rec.Code)
			}
		}
		if count("tasks", ws) != 3 || count("startup_plans", ws) != 1 {
			t.Fatalf("%d tasks, %d plans; want 3 and 1", count("tasks", ws), count("startup_plans", ws))
		}
		var title, notes, priority string
		if err := pool.QueryRow(ctx, `SELECT title, notes, priority FROM tasks WHERE workspace_id = $1 ORDER BY id LIMIT 1`, ws).Scan(&title, &notes, &priority); err != nil {
			t.Fatal(err)
		}
		if title != "Get a supplier quote for your startup costs" || priority != "high" ||
			!strings.Contains(notes, "From your business plan: Test cafe") || !strings.Contains(notes, "Why it matters:") || !strings.Contains(notes, "Write down:") {
			t.Errorf("first task: %q %q\n%s", title, priority, notes)
		}
		if page := office.page("/tasks"); !strings.Contains(page, "Confirm what you must register before you open") {
			t.Error("the tasks should appear on the task list")
		}
		if page := office.page("/plan-tasks"); !strings.Contains(page, "No plan is waiting") {
			t.Error("with nothing waiting the page should say so")
		}
	})

	t.Run("another workspace is untouched and has its own plan", func(t *testing.T) {
		if count("tasks", theirWS) != 0 {
			t.Fatal("tasks leaked into another workspace")
		}
		// The same key from another workspace makes its own plan.
		rec := other.do(http.MethodPost, "/plan-tasks", confirmForm("same-key", "demand"))
		if rec.Code != http.StatusSeeOther || count("tasks", theirWS) != 1 || count("tasks", ws) != 3 || count("startup_plans", theirWS) != 1 {
			t.Errorf("neighbour: %d, their tasks %d, our tasks %d", rec.Code, count("tasks", theirWS), count("tasks", ws))
		}
	})

	t.Run("a long accented idea makes a title that fits", func(t *testing.T) {
		before := count("startup_plans", ws)
		form := confirmForm("long-idea", "demand")
		form.Set("idea", strings.Repeat("é", 200)) // 400 bytes, 200 characters
		if rec := office.do(http.MethodPost, "/plan-tasks", form); rec.Code != http.StatusSeeOther {
			t.Fatalf("confirm: %d", rec.Code)
		}
		var n int
		if err := pool.QueryRow(ctx, `SELECT char_length(title) FROM startup_plans WHERE workspace_id = $1 AND client_token = 'long-idea'`, ws).Scan(&n); err != nil || n != 200 || count("startup_plans", ws) != before+1 {
			t.Errorf("title length %d (%v)", n, err)
		}
	})
}
