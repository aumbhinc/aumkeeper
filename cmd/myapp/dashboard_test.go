package main

import (
	"context"
	"net/http"
	"net/http/httptest"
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

// The dashboard shows the workspace's real numbers, and only its own.
func TestDashboardShowsWorkspaceNumbers(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_dashboard")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}

	repos := repository.New(pool)
	staffRepo := repository.NewStaffRepository(repos)
	staffSvc := services.NewStaffService(staffRepo)
	clock := services.NewTimeClockService(staffRepo, repository.NewTimeEntryRepository(repos))
	dash := services.NewDashboardService(repository.NewDashboardRepository(repos), clock, time.UTC)
	renderer := render.NewRenderer(loadTemplates(t), false)

	view := func(acct domain.Account) string {
		t.Helper()
		h := asAccount(acct, handlers.NewDashboardHandler(renderer).WithService(dash))
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/dashboard", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("dashboard: %d", rec.Code)
		}
		return rec.Body.String()
	}

	alice := newAccount(t, ctx, pool, "alice@example.com")
	bob := newAccount(t, ctx, pool, "bob@example.com")

	// A new workspace: zeros and the full getting-started checklist.
	body := view(alice)
	for _, want := range []string{"Getting started · 0 of 4", "Nobody is clocked in.", "No shifts yet."} {
		if !strings.Contains(body, want) {
			t.Errorf("new workspace dashboard missing %q", want)
		}
	}
	for _, fake := range []string{"$2.1M", "Net Worth", "chart.js"} {
		if strings.Contains(body, fake) {
			t.Errorf("dashboard still shows sample content %q", fake)
		}
	}

	jane, err := staffSvc.CreateStaff(ctx, domain.Staff{
		WorkspaceID: alice.Workspace.ID, FirstName: "Jane", LastName: "Doe", Role: "Cashier",
		Email: "jane@example.com", PhoneNumber: "555-123-4567",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := clock.ClockIn(ctx, alice.Workspace.ID, jane.ID); err != nil {
		t.Fatal(err)
	}
	_, err = services.NewCustomerService(repository.NewCustomerRepository(repos)).CreateCustomer(ctx, domain.Customer{
		WorkspaceID: alice.Workspace.ID, FirstName: "Carl", LastName: "Client", Email: "carl@example.com",
	})
	if err != nil {
		t.Fatal(err)
	}

	body = view(alice)
	for _, want := range []string{
		"Getting started · 3 of 4",
		"Jane Doe",     // on the clock and in recent shifts
		"On the clock", // open shift pill
		"+1 this month",
		"working right now",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("dashboard missing %q", want)
		}
	}

	// Bob's workspace sees none of it.
	body = view(bob)
	if strings.Contains(body, "Jane Doe") || strings.Contains(body, "+1 this month") {
		t.Error("Bob's dashboard shows Alice's data")
	}
	if !strings.Contains(body, "Getting started · 0 of 4") {
		t.Error("Bob's checklist should be empty")
	}
}
