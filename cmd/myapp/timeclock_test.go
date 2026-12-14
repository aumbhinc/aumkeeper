package main

import (
	"context"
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

	"github.com/jackc/pgx/v5/pgxpool"
)

// End-to-end: real templates, handler, service and database.
// Runs only against a disposable database (TEST_DATABASE_URL).
func TestTimeclockFlow(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_timeclock")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}

	repos := repository.New(pool)
	acct := newAccount(t, ctx, pool, "owner@example.com")
	acct.Role = domain.RoleOwner // only owners and admins clock other people (#701)
	staffRepo := repository.NewStaffRepository(repos)
	_, err := services.NewStaffService(staffRepo).CreateStaff(ctx, domain.Staff{
		WorkspaceID: acct.Workspace.ID, FirstName: "Jane", LastName: "Doe", Role: "Cashier",
		Email: "flow@example.com", PhoneNumber: "555-123-4567",
	})
	if err != nil {
		t.Fatal(err)
	}

	renderer := render.NewRenderer(loadTemplates(t), false)
	clock := services.NewTimeClockService(staffRepo, repository.NewTimeEntryRepository(repos))
	h := asAccount(acct, handlers.NewTimeClockHandler(renderer, clock))

	post := func(action string) string {
		t.Helper()
		form := url.Values{"staff_id": {"1"}, "action": {action}}
		req := httptest.NewRequest(http.MethodPost, "/timeclock", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusSeeOther {
			t.Fatalf("%s: want 303, got %d", action, rec.Code)
		}
		return rec.Header().Get("Location")
	}
	get := func(target string) string {
		t.Helper()
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, target, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s: %d %s", target, rec.Code, rec.Body.String())
		}
		return rec.Body.String()
	}

	if body := get("/timeclock"); !strings.Contains(body, `data-name="Jane Doe"`) || !strings.Contains(body, `data-status="out"`) {
		t.Fatalf("Jane should be listed as clocked out:\n%s", body)
	}

	loc := post("in")
	if loc != "/timeclock?msg=in&staff=1" {
		t.Fatalf("clock in redirect: %q", loc)
	}
	body := get(loc)
	for _, want := range []string{"Clocked in.", `data-status="in"`, "On the clock: 1", "on shift"} {
		if !strings.Contains(body, want) {
			t.Errorf("after clock in, page missing %q", want)
		}
	}

	if loc := post("in"); !strings.Contains(loc, "err=already_in") {
		t.Fatalf("double clock in redirect: %q", loc)
	}
	if body := get("/timeclock?err=already_in&staff=1"); !strings.Contains(body, "already clocked in") {
		t.Error("double clock in should show an error")
	}

	if loc := post("out"); loc != "/timeclock?msg=out&staff=1" {
		t.Fatalf("clock out redirect: %q", loc)
	}
	body = get("/timeclock?msg=out&staff=1")
	for _, want := range []string{"Clocked out.", `data-status="out"`, "On the clock: 0", "(0m)"} {
		if !strings.Contains(body, want) {
			t.Errorf("after clock out, page missing %q", want)
		}
	}
	if loc := post("out"); !strings.Contains(loc, "err=not_in") {
		t.Fatalf("clock out when not in: %q", loc)
	}

	// Timesheet: a 7.5h shift last Tuesday, seeded directly.
	chicago, _ := time.LoadLocation("America/Chicago")
	tue := time.Date(2026, 12, 8, 9, 0, 0, 0, chicago)
	if _, err := pool.Exec(ctx,
		"INSERT INTO time_entries (staff_id, clock_in, clock_out) VALUES (1, $1, $2)",
		tue, tue.Add(7*time.Hour+30*time.Minute)); err != nil {
		t.Fatal(err)
	}
	sheetH := handlers.NewTimesheetHandler(renderer, clock, chicago)
	sheetH.Now = func() time.Time { return tue }
	sheet := asAccount(acct, sheetH)

	// Another workspace's timesheet does not include Jane.
	rec := httptest.NewRecorder()
	asAccount(newAccount(t, ctx, pool, "other@example.com"), sheetH).
		ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/timesheet?week=2026-12-10", nil))
	if strings.Contains(rec.Body.String(), "Jane Doe") {
		t.Error("another workspace's timesheet shows Jane")
	}

	rec = httptest.NewRecorder()
	sheet.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/timesheet?week=2026-12-10", nil))
	page := rec.Body.String()
	for _, want := range []string{"Dec 7 – Dec 13, 2026", "Jane Doe", "7.50", "America/Chicago", "week=2026-11-30", "week=2026-12-14"} {
		if !strings.Contains(page, want) {
			t.Errorf("timesheet page missing %q", want)
		}
	}

	rec = httptest.NewRecorder()
	sheet.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/timesheet?week=2026-12-07&format=csv", nil))
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/csv") {
		t.Fatalf("csv content type: %q", ct)
	}
	csvBody := rec.Body.String()
	if !strings.Contains(csvBody, "Total hours") || !strings.Contains(csvBody, "1,Jane Doe,0.00,7.50,0.00,0.00,0.00,0.00,0.00,7.50,0.00,no") {
		t.Fatalf("csv:\n%s", csvBody)
	}

	rec = httptest.NewRecorder()
	sheet.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/timesheet?week=nope", nil))
	if rec.Code != http.StatusBadRequest {
		t.Errorf("bad week: want 400, got %d", rec.Code)
	}
}

// isolatedPool returns a pool whose tables live in a fresh schema, so this
// test cannot collide with other packages' tests running in parallel.
func isolatedPool(t *testing.T, ctx context.Context, dbURL, schema string) *pgxpool.Pool {
	t.Helper()
	admin, err := pgxpool.New(ctx, dbURL)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	if _, err := admin.Exec(ctx, "DROP SCHEMA IF EXISTS "+schema+" CASCADE; CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}

	cfg, err := pgxpool.ParseConfig(dbURL)
	if err != nil {
		t.Fatal(err)
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		pool.Close()
		if c, err := pgxpool.New(context.Background(), dbURL); err == nil {
			c.Exec(context.Background(), "DROP SCHEMA IF EXISTS "+schema+" CASCADE")
			c.Close()
		}
	})
	return pool
}

// newAccount creates a user who owns a workspace.
func newAccount(t *testing.T, ctx context.Context, pool *pgxpool.Pool, email string) domain.Account {
	t.Helper()
	accounts := repository.NewAccountRepository(repository.New(pool))
	u, err := accounts.UpsertUser(ctx, email)
	if err != nil {
		t.Fatal(err)
	}
	ws, err := accounts.CreateWorkspace(ctx, u.ID, "Owner", domain.Workspace{Name: email})
	if err != nil {
		t.Fatal(err)
	}
	return domain.Account{User: u, Workspace: &ws}
}

// asAccount serves h as if acct were signed in.
func asAccount(acct domain.Account, h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.ServeHTTP(w, r.WithContext(handlers.WithAccount(r.Context(), acct)))
	})
}

// Hours feed payroll: a team member can see the time clock but cannot clock
// anyone in or out from it (they use My day), and nobody can open a shift
// for inactive staff (issue 701).
func TestTimeclockRoles(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_timeclock_roles")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	repos := repository.New(pool)
	owner := newAccount(t, ctx, pool, "roles-owner@example.com")
	owner.Role = domain.RoleOwner
	member := owner
	member.Role = domain.RoleMember
	staffRepo := repository.NewStaffRepository(repos)
	staffSvc := services.NewStaffService(staffRepo)
	jane, err := staffSvc.CreateStaff(ctx, domain.Staff{
		WorkspaceID: owner.Workspace.ID, FirstName: "Jane", LastName: "Doe", Role: "Cashier",
		Email: "roles-jane@example.com", PhoneNumber: "555-123-4567",
	})
	if err != nil {
		t.Fatal(err)
	}
	gone, err := staffSvc.CreateStaff(ctx, domain.Staff{
		WorkspaceID: owner.Workspace.ID, FirstName: "Gone", LastName: "Away", Role: "Cashier",
		Email: "roles-gone@example.com", PhoneNumber: "555-123-4568",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "UPDATE staff SET status = 'inactive' WHERE id = $1", gone.ID); err != nil {
		t.Fatal(err)
	}

	renderer := render.NewRenderer(loadTemplates(t), false)
	clock := services.NewTimeClockService(staffRepo, repository.NewTimeEntryRepository(repos))
	post := func(as domain.Account, staffID int, action string) string {
		t.Helper()
		form := url.Values{"staff_id": {itoa(staffID)}, "action": {action}}
		req := httptest.NewRequest(http.MethodPost, "/timeclock", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		asAccount(as, handlers.NewTimeClockHandler(renderer, clock)).ServeHTTP(rec, req)
		return rec.Header().Get("Location")
	}
	shifts := func() int {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx, "SELECT count(*) FROM time_entries").Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	if loc := post(member, jane.ID, "in"); !strings.Contains(loc, "err=self") {
		t.Fatalf("member clocking someone in: %q", loc)
	}
	if n := shifts(); n != 0 {
		t.Fatalf("a member opened a shift: %d", n)
	}
	rec := httptest.NewRecorder()
	asAccount(member, handlers.NewTimeClockHandler(renderer, clock)).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/timeclock?err=self", nil))
	body := rec.Body.String()
	for _, want := range []string{"Clock yourself in or out from My day", `<div class="clock-buttons" hidden>`, `href="/myday"`} {
		if !strings.Contains(body, want) {
			t.Errorf("member time clock page missing %q", want)
		}
	}

	if loc := post(owner, gone.ID, "in"); !strings.Contains(loc, "err=unknown") {
		t.Fatalf("clocking in inactive staff: %q", loc)
	}
	if n := shifts(); n != 0 {
		t.Fatalf("inactive staff got a shift: %d", n)
	}
	if loc := post(owner, jane.ID, "in"); !strings.Contains(loc, "msg=in") {
		t.Fatalf("owner clock in: %q", loc)
	}
	if loc := post(member, jane.ID, "out"); !strings.Contains(loc, "err=self") {
		t.Fatalf("member clocking someone out: %q", loc)
	}
	// A shift left open by someone made inactive can still be closed.
	if _, err := pool.Exec(ctx, "UPDATE staff SET status = 'inactive' WHERE id = $1", jane.ID); err != nil {
		t.Fatal(err)
	}
	if loc := post(owner, jane.ID, "out"); !strings.Contains(loc, "msg=out") {
		t.Fatalf("closing an inactive person's open shift: %q", loc)
	}
}
