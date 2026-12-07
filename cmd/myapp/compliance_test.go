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
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

func TestComplianceWithoutDB(t *testing.T) {
	rec := httptest.NewRecorder()
	handlers.NewComplianceHandler(render.NewRenderer(loadTemplates(t), false), nil).
		ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/compliance", nil))
	if !strings.Contains(rec.Body.String(), "checklist is unavailable") {
		t.Error("compliance page should explain it is unavailable without a DB")
	}
}

func TestComplianceTemplateRendersData(t *testing.T) {
	rec := httptest.NewRecorder()
	render.NewRenderer(loadTemplates(t), false).OK(rec, "compliance", &render.RenderData{Compliance: render.ComplianceView{
		Open: 1, Passed: 1,
		Checks: []render.ComplianceRow{
			{Area: "Staff", Severity: "high", Title: "Staff without an SSN", Fix: "Add it.", Link: "/staffs", Count: 7, Examples: []string{"A", "B"}, More: 5},
			{Area: "Sales", Severity: "medium", Title: "Overdue invoices", Link: "/invoices"},
		},
	}})
	body := rec.Body.String()
	for _, want := range []string{"1 check needs attention · 1 passed", "dot high", "A, B and 5 more", `href="/staffs"`, "dot pass", "Overdue invoices"} {
		if !strings.Contains(body, want) {
			t.Errorf("compliance page missing %q", want)
		}
	}
}

// End-to-end against Postgres: each check finds what it should.
func TestComplianceFlow(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_compliance")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	owner := newAccount(t, ctx, pool, "owner@example.com")
	other := newAccount(t, ctx, pool, "other@example.com")
	ws := owner.Workspace.ID

	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	// Ann is complete; Bo is missing SSN, address, phone and pay; Cy is inactive.
	var ann int
	if err := pool.QueryRow(ctx, `INSERT INTO staff (workspace_id, first_name, last_name, job_role, email, phone_number, street_address, city, state, zip_code, ssn, wage, payment_frequency, status)
		VALUES ($1, 'Ann', 'Lee', 'Cashier', 'a@x.co', '555', '1 Main', 'Austin', 'Texas', '78701', '123-45-6789', 20, 'hourly', 'active') RETURNING id`, ws).Scan(&ann); err != nil {
		t.Fatal(err)
	}
	exec(`INSERT INTO staff (workspace_id, first_name, last_name, job_role, email, status) VALUES ($1, 'Bo', 'Ray', 'Cook', 'b@x.co', 'active')`, ws)
	exec(`INSERT INTO staff (workspace_id, first_name, last_name, job_role, email, status) VALUES ($1, 'Cy', 'Day', 'Cook', 'c@x.co', 'inactive')`, ws)
	exec(`INSERT INTO staff (workspace_id, first_name, last_name, job_role, email, status) VALUES ($1, 'Other', 'Person', 'Cook', 'o@x.co', 'active')`, other.Workspace.ID)

	svc := services.NewComplianceService(repository.NewComplianceRepository(repository.New(pool)), nil)
	// Ann worked last week (no pay run yet).
	lastWeek := services.NewPayrollService(nil, nil, nil).LastFullWeek()
	in := lastWeek.Add(24*time.Hour + 9*time.Hour)
	exec(`INSERT INTO time_entries (staff_id, clock_in, clock_out) VALUES ($1, $2, $3)`, ann, in, in.Add(4*time.Hour))

	h := asAccount(owner, handlers.NewComplianceHandler(render.NewRenderer(loadTemplates(t), false), svc))
	get := func() string {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/compliance", nil))
		return rec.Body.String()
	}
	body := get()
	week := lastWeek.Format("Jan 2") + " – " + lastWeek.AddDate(0, 0, 6).Format("Jan 2")
	for _, want := range []string{"Staff without an SSN", "Bo Ray", week, "Weeks with hours but no pay run"} {
		if !strings.Contains(body, want) {
			t.Errorf("compliance page missing %q", want)
		}
	}
	for _, unwanted := range []string{"Cy Day", "Other Person"} {
		if strings.Contains(body, unwanted) {
			t.Errorf("compliance page should not list %q", unwanted)
		}
	}

	// A pay run covering the week clears that check.
	exec(`INSERT INTO payroll_runs (workspace_id, period_start, period_end, status, total_gross) VALUES ($1, $2, $3, 'draft', 80)`,
		ws, lastWeek, lastWeek.AddDate(0, 0, 6))
	if strings.Contains(get(), week) {
		t.Error("week with a pay run should no longer be flagged")
	}
}
