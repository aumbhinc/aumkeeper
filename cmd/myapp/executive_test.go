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

func TestExecutivePageWithoutDB(t *testing.T) {
	r := render.NewRenderer(loadTemplates(t), false)
	rec := httptest.NewRecorder()
	handlers.NewExecutiveHandler(r, nil, nil).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/executive", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "executive summary is unavailable") {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}

	rec = httptest.NewRecorder()
	handlers.NewExecutiveHandler(r, nil, nil).ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/executive", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST: want 405, got %d", rec.Code)
	}

	rec = httptest.NewRecorder()
	handlers.NewDashboardHandler(r).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/dashboard", nil))
	if !strings.Contains(rec.Body.String(), `href="/executive"`) {
		t.Error("dashboard sidebar should link to /executive")
	}
}

// End-to-end against a disposable database (TEST_DATABASE_URL).
func TestExecutivePage(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_executive")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}

	repos := repository.New(pool)
	acct := newAccount(t, ctx, pool, "exec-owner@example.com")
	staffRepo := repository.NewStaffRepository(repos)
	jane, err := services.NewStaffService(staffRepo).CreateStaff(ctx, domain.Staff{
		WorkspaceID: acct.Workspace.ID, FirstName: "Jane", LastName: "Doe", Role: "Cashier",
		Email: "exec-jane@example.com", PhoneNumber: "555", Wage: 20, PaymentFrequency: "hourly",
	})
	if err != nil {
		t.Fatal(err)
	}
	entries := repository.NewTimeEntryRepository(repos)
	if _, err := entries.ClockIn(ctx, acct.Workspace.ID, jane.ID, time.Now().Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}

	svc := services.NewExecutiveService(staffRepo, entries, repository.NewCustomerRepository(repos))
	renderer := render.NewRenderer(loadTemplates(t), false)
	get := func(a domain.Account) string {
		t.Helper()
		rec := httptest.NewRecorder()
		asAccount(a, handlers.NewExecutiveHandler(renderer, svc, time.UTC)).
			ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/executive", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
		}
		return rec.Body.String()
	}

	acct.Role = domain.RoleOwner
	body := get(acct)
	for _, want := range []string{"Active staff", "On the clock now", "Labor cost (est.)", "Jane Doe", "On shift"} {
		if !strings.Contains(body, want) {
			t.Errorf("owner page missing %q", want)
		}
	}

	member := acct
	member.Role = domain.RoleMember
	if body := get(member); strings.Contains(body, "Labor cost") {
		t.Error("labor cost must be hidden from members")
	}
}
