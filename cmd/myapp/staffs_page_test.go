package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"

	"aumkeeper/api/handlers"
	"aumkeeper/db"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

// The Staff page shows who is on the clock and one-tap contact links, and
// clocking in from a person's card brings you back to that card.
func TestStaffPageClockAndContacts(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_staffs_page")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	repos := repository.New(pool)
	staffRepo := repository.NewStaffRepository(repos)
	staffSvc := services.NewStaffService(staffRepo)
	clock := services.NewTimeClockService(staffRepo, repository.NewTimeEntryRepository(repos))

	acct := newAccount(t, ctx, pool, "owner@example.com")
	acct.Role = domain.RoleOwner
	jane, err := staffSvc.CreateStaff(ctx, domain.Staff{
		WorkspaceID: acct.Workspace.ID, FirstName: "Jane", LastName: "Doe", Role: "Cashier",
		Email: "jane@example.com", PhoneNumber: "555-123-4567",
	})
	if err != nil {
		t.Fatal(err)
	}

	r := render.NewRenderer(loadTemplates(t), false)
	mux := http.NewServeMux()
	mux.Handle("/staffs", handlers.NewStaffsHandler(r, staffSvc).WithClock(clock))
	mux.Handle("/timeclock", handlers.NewTimeClockHandler(r, clock))
	h := asAccount(acct, mux)

	get := func(target string) string {
		t.Helper()
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, target, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s: %d", target, rec.Code)
		}
		return rec.Body.String()
	}
	clockPost := func(action string) string {
		t.Helper()
		form := url.Values{"staff_id": {"1"}, "action": {action}, "next": {"/staffs"}}
		req := httptest.NewRequest(http.MethodPost, "/timeclock", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusSeeOther {
			t.Fatalf("%s: want 303, got %d", action, rec.Code)
		}
		return rec.Header().Get("Location")
	}

	body := get("/staffs")
	for _, want := range []string{
		`name="viewport"`, "Jane Doe", "5551234567", "mailto:jane@example.com",
		`data-seg="on"`, `name="action" value="in"`, "<h1 id=\"title\">Staff</h1>",
		`href="/schedule"`, `href="/tasks"`, `href="/timeclock"`, `href="/timesheet"`, `href="/payroll"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("staff page missing %q", want)
		}
	}
	if strings.Contains(body, `data-on="1"`) {
		t.Error("nobody should be on the clock yet")
	}

	if jane.ID != 1 {
		t.Fatalf("expected staff id 1, got %d", jane.ID)
	}
	loc := clockPost("in")
	if loc != "/staffs?msg=clock_in&staff=1" {
		t.Fatalf("clock in redirect: %q", loc)
	}
	body = get(loc)
	for _, want := range []string{"Clocked in.", `data-on="1"`, "On the clock ·", `data-selected="1"`, `name="action" value="out"`} {
		if !strings.Contains(body, want) {
			t.Errorf("after clock in, staff page missing %q", want)
		}
	}

	if loc := clockPost("in"); loc != "/staffs?err=clock_already_in&staff=1" {
		t.Fatalf("double clock in redirect: %q", loc)
	}
	if body := get("/staffs?err=clock_already_in&staff=1"); !strings.Contains(body, "already") {
		t.Error("double clock in should explain itself")
	}
	if loc := clockPost("out"); loc != "/staffs?msg=clock_out&staff=1" {
		t.Fatalf("clock out redirect: %q", loc)
	}
	if body := get("/staffs?msg=clock_out&staff=1"); strings.Contains(body, `data-on="1"`) || !strings.Contains(body, "Clocked out.") {
		t.Error("after clock out Jane should be off the clock")
	}
}
