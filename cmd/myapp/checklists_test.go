package main

import (
	"context"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"strings"
	"testing"

	"aumkeeper/api/handlers"
	"aumkeeper/db"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

func TestChecklistsWithoutDB(t *testing.T) {
	rec := httptest.NewRecorder()
	handlers.NewChecklistsHandler(render.NewRenderer(loadTemplates(t), false), nil).
		ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/checklists", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "can't be loaded right now") {
		t.Fatalf("checklists without DB: %d", rec.Code)
	}
}

// End-to-end: an owner adds the starter Opening checklist, a team member
// ticks a step in My Day, and the owner sees who did it. Members cannot
// change the lists.
func TestChecklistsFlow(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_checklists")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	repos := repository.New(pool)
	staffRepo := repository.NewStaffRepository(repos)
	clock := services.NewTimeClockService(staffRepo, repository.NewTimeEntryRepository(repos))
	tasks := services.NewTaskService(repository.NewTaskRepository(repos))
	myday := services.NewMyDayService(repository.NewMyDayRepository(repos), tasks, clock, nil)
	lists := services.NewChecklistService(repository.NewChecklistRepository(repos), nil)
	r := render.NewRenderer(loadTemplates(t), false)
	mux := http.NewServeMux()
	md := handlers.NewMyDayHandler(r, myday, tasks, nil).WithChecklists(lists)
	mux.Handle("/myday", md)
	ch := handlers.NewChecklistsHandler(r, lists)
	mux.Handle("/checklists", ch)
	mux.Handle("POST /checklists/tick", ch)
	mux.Handle("POST /checklists/{id}/archive", ch)

	owner := newAccount(t, ctx, pool, "owner@example.com")
	owner.Role = domain.RoleOwner
	accounts := repository.NewAccountRepository(repos)
	u, err := accounts.UpsertUser(ctx, "sam@example.com")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO workspace_members (workspace_id, user_id, role) VALUES ($1, $2, 'member')`, owner.Workspace.ID, u.ID); err != nil {
		t.Fatal(err)
	}
	member := domain.Account{User: u, Workspace: owner.Workspace, Role: domain.RoleMember}
	stranger := newAccount(t, ctx, pool, "stranger@example.com")
	stranger.Role = domain.RoleOwner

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
	page := func(acct domain.Account, path string) string {
		t.Helper()
		return html.UnescapeString(send(acct, http.MethodGet, path, nil).Body.String())
	}

	// No lists yet: the owner is offered the starters; My Day points there.
	if body := page(owner, "/checklists"); !strings.Contains(body, "Add Opening checklist") || !strings.Contains(body, "Count the cash drawer") {
		t.Fatal("owner should be offered the starter checklists")
	}
	if body := page(owner, "/myday"); !strings.Contains(body, "Set up checklists") {
		t.Fatal("My Day should invite the owner to set up checklists")
	}
	// Members are sent to My Day and cannot save lists.
	if rec := send(member, http.MethodGet, "/checklists", nil); rec.Header().Get("Location") != "/myday" {
		t.Fatalf("member on setup page: %d %s", rec.Code, rec.Header().Get("Location"))
	}
	if rec := send(member, http.MethodPost, "/checklists", url.Values{"id": {"0"}, "name": {"Mine"}, "items": {"x"}}); rec.Code != http.StatusForbidden {
		t.Fatalf("member save: %d", rec.Code)
	}

	// A bad save keeps what was typed and says what to fix.
	rec := send(owner, http.MethodPost, "/checklists", url.Values{"id": {"0"}, "name": {"Delivery day"}, "items": {"\n \n"}})
	if body := html.UnescapeString(rec.Body.String()); rec.Code != http.StatusUnprocessableEntity || !strings.Contains(body, "List 1 to 40 items") || !strings.Contains(body, `value="Delivery day"`) {
		t.Fatalf("bad save: %d", rec.Code)
	}

	// The owner adds the Opening starter, edited.
	rec = send(owner, http.MethodPost, "/checklists", url.Values{"id": {"0"}, "name": {"Opening"}, "items": {"Lights on\nCount the cash drawer\nCheck the espresso grinder"}})
	if loc := rec.Header().Get("Location"); !strings.HasPrefix(loc, "/checklists?msg=saved#list-") {
		t.Fatalf("save: %d %s", rec.Code, loc)
	}

	// The member sees it in My Day and ticks a step.
	body := page(member, "/myday")
	if !strings.Contains(body, "Today's checklists") || !strings.Contains(body, "0 of 3") {
		t.Fatal("member should see today's checklist")
	}
	m := regexp.MustCompile(`name="item" value="(\d+)">\s*<input type="hidden" name="done" value="1">\s*<input type="hidden" name="next" value="/myday">\s*<button class="cl-tick" type="submit" aria-pressed="false">\s*<span[^>]*>.*?</span>\s*<span class="cl-text"><b>Count the cash drawer`).FindStringSubmatch(strings.ReplaceAll(body, "\n", " "))
	if m == nil {
		t.Fatal("tick form for 'Count the cash drawer' not found")
	}
	rec = send(member, http.MethodPost, "/checklists/tick", url.Values{"item": {m[1]}, "done": {"1"}, "next": {"/myday"}})
	if loc := rec.Header().Get("Location"); loc != "/myday#item-"+m[1] {
		t.Fatalf("tick: %s", loc)
	}
	if body := page(owner, "/myday"); !strings.Contains(body, "1 of 3") || !strings.Contains(body, "sam@example.com ·") {
		t.Fatal("owner should see the step done and who did it")
	}

	// Another business cannot tick it, and its lists stay empty.
	if loc := send(stranger, http.MethodPost, "/checklists/tick", url.Values{"item": {m[1]}, "done": {"0"}, "next": {"/myday"}}).Header().Get("Location"); loc != "/myday?err=checklist" {
		t.Fatalf("stranger tick: %s", loc)
	}
	if body := page(owner, "/myday"); !strings.Contains(body, "1 of 3") {
		t.Fatal("stranger changed another business's checklist")
	}
	if body := page(stranger, "/checklists"); strings.Contains(body, "Check the espresso grinder") {
		t.Fatal("stranger sees another business's checklist")
	}
	if body := page(owner, "/checklists"); !strings.Contains(body, "1 complete · 2 remaining") ||
		!strings.Contains(body, "sam@example.com ·") || !strings.Contains(body, `name="next" value="/checklists"`) {
		t.Fatal("Daily Checklists should show today's progress and accept updates there")
	}
	if loc := send(owner, http.MethodPost, "/checklists/tick", url.Values{"item": {m[1]}, "done": {"0"}, "next": {"/checklists"}}).Header().Get("Location"); loc != "/checklists#item-"+m[1] {
		t.Fatalf("undo from Daily Checklists redirected to %s", loc)
	}
	if body := page(owner, "/checklists"); !strings.Contains(body, "0 complete · 3 remaining") {
		t.Fatal("Daily Checklists did not refresh after undo")
	}
	if body := page(member, "/myday"); !strings.Contains(body, "0 of 3") {
		t.Fatal("Daily Checklists undo was not reflected in My Day")
	}

	// An off-site next is ignored.
	if loc := send(member, http.MethodPost, "/checklists/tick", url.Values{"item": {m[1]}, "done": {"0"}, "next": {"//evil.example"}}).Header().Get("Location"); !strings.HasPrefix(loc, "/myday") {
		t.Fatalf("open redirect: %s", loc)
	}
}
