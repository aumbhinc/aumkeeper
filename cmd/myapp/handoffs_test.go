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

// End-to-end: a team member hands an unticked step to the next shift with a
// note; the whole team sees it on My Day until someone resolves it. A step
// that is already ticked cannot be handed off, a repeated post adds nothing,
// and another business sees and changes nothing.
func TestChecklistHandoffsFlow(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_handoffs")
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
	mux.Handle("/myday", handlers.NewMyDayHandler(r, myday, tasks, nil).WithChecklists(lists))
	ch := handlers.NewChecklistsHandler(r, lists)
	mux.Handle("/checklists", ch)
	mux.Handle("POST /checklists/tick", ch)
	mux.Handle("POST /checklists/{id}/archive", ch)
	ho := handlers.NewHandoffsHandler(lists)
	mux.Handle("POST /checklists/handoff", ho)
	mux.Handle("POST /handoffs/{id}/resolve", ho)

	owner := newAccount(t, ctx, pool, "owner-ho@example.com")
	owner.Role = domain.RoleOwner
	u, err := repository.NewAccountRepository(repos).UpsertUser(ctx, "sam-ho@example.com")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO workspace_members (workspace_id, user_id, role) VALUES ($1, $2, 'member')`, owner.Workspace.ID, u.ID); err != nil {
		t.Fatal(err)
	}
	member := domain.Account{User: u, Workspace: owner.Workspace, Role: domain.RoleMember}
	stranger := newAccount(t, ctx, pool, "stranger-ho@example.com")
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

	if rec := send(owner, http.MethodPost, "/checklists", url.Values{"id": {"0"}, "name": {"Closing"}, "items": {"Count the cash drawer\nLock the back door"}}); rec.Code != http.StatusSeeOther {
		t.Fatalf("save list: %d", rec.Code)
	}
	body := page(member, "/myday")
	m := regexp.MustCompile(`name="item" value="(\d+)">\s*<input type="hidden" name="done" value="1">`).FindAllStringSubmatch(body, -1)
	if len(m) != 2 {
		t.Fatalf("expected two tick forms, got %d", len(m))
	}
	drawer, lock := m[0][1], m[1][1]

	// A ticked step cannot be handed off.
	send(member, http.MethodPost, "/checklists/tick", url.Values{"item": {lock}, "done": {"1"}, "next": {"/myday"}})
	if loc := send(member, http.MethodPost, "/checklists/handoff", url.Values{"item": {lock}, "note": {"Door sticks"}, "next": {"/myday"}}).Header().Get("Location"); loc != "/myday?err=handoff_done" {
		t.Fatalf("handoff of ticked step: %s", loc)
	}

	// A blank note is refused and the step stays with the team.
	if loc := send(member, http.MethodPost, "/checklists/handoff", url.Values{"item": {drawer}, "note": {"  "}, "next": {"/myday"}}).Header().Get("Location"); loc != "/myday?err=handoff_note" {
		t.Fatalf("blank note: %s", loc)
	}

	// The hand-off appears for the whole team, with its context and owner.
	rec := send(member, http.MethodPost, "/checklists/handoff", url.Values{"item": {drawer}, "note": {"Drawer was $20 short"}, "next": {"/myday"}})
	if loc := rec.Header().Get("Location"); loc != "/myday?msg=handed_off#handoffs" {
		t.Fatalf("hand off: %d %s", rec.Code, loc)
	}
	if body := page(owner, "/myday"); !strings.Contains(body, "Handed to the next shift") || !strings.Contains(body, "Drawer was $20 short") || !strings.Contains(body, "Closing") || !strings.Contains(body, "Handed off by sam-ho@example.com") {
		t.Fatal("owner should see the handoff with its checklist, note and who passed it on")
	}

	// A repeated post is harmless.
	if loc := send(member, http.MethodPost, "/checklists/handoff", url.Values{"item": {drawer}, "note": {"Drawer was $20 short"}, "next": {"/myday"}}).Header().Get("Location"); loc != "/myday?msg=handoff_dup#handoffs" {
		t.Fatalf("duplicate post: %s", loc)
	}
	if n := strings.Count(page(owner, "/myday"), "Drawer was $20 short"); n != 1 {
		t.Fatalf("handoff shown %d times", n)
	}

	// Another business sees nothing and cannot resolve it.
	if strings.Contains(page(stranger, "/myday"), "Drawer was $20 short") {
		t.Fatal("another business sees the handoff")
	}
	hm := regexp.MustCompile(`action="/handoffs/(\d+)/resolve"`).FindStringSubmatch(page(owner, "/myday"))
	if hm == nil {
		t.Fatal("resolve form not found")
	}
	handoffID := hm[1]
	if loc := send(stranger, http.MethodPost, "/handoffs/"+handoffID+"/resolve", nil).Header().Get("Location"); loc != "/myday?err=handoff_missing#handoffs" {
		t.Fatalf("stranger resolve: %s", loc)
	}

	// The next shift resolves it, and it leaves the list.
	if loc := send(member, http.MethodPost, "/handoffs/"+handoffID+"/resolve", nil).Header().Get("Location"); loc != "/myday?msg=handoff_resolved#handoffs" {
		t.Fatalf("resolve: %s", loc)
	}
	if strings.Contains(page(owner, "/myday"), "Handed to the next shift") {
		t.Fatal("resolved handoff still shown")
	}
	if loc := send(owner, http.MethodPost, "/handoffs/"+handoffID+"/resolve", nil).Header().Get("Location"); loc != "/myday?err=handoff_missing#handoffs" {
		t.Fatalf("resolve twice: %s", loc)
	}
}
