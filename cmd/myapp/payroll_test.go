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
)

func TestPayrollWithoutDB(t *testing.T) {
	h := handlers.NewPayrollHandler(render.NewRenderer(loadTemplates(t), false), nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, asOwner(httptest.NewRequest(http.MethodGet, "/payroll", nil)))
	if !strings.Contains(rec.Body.String(), "Payroll is unavailable") {
		t.Error("payroll page should explain it is unavailable without a DB")
	}
	for _, path := range []string{"/payroll", "/payroll/1/paid", "/payroll/1/delete"} {
		rec = httptest.NewRecorder()
		h.ServeHTTP(rec, asOwner(httptest.NewRequest(http.MethodPost, path, nil)))
		if rec.Code != http.StatusServiceUnavailable {
			t.Errorf("POST %s without DB: want 503, got %d", path, rec.Code)
		}
	}
}

func TestPayrollTemplateRendersData(t *testing.T) {
	r := render.NewRenderer(loadTemplates(t), false)
	rec := httptest.NewRecorder()
	r.OK(rec, "payroll", &render.RenderData{Payroll: render.PayrollView{
		Weeks:  2,
		Starts: []render.PayStartOption{{Value: "2026-12-07", Label: "Dec 7 – Dec 13", Selected: true}},
		Runs:   []render.PayRunRow{{ID: 3, Period: "Nov 30 – Dec 6, 2026", Status: "paid", Total: 500}},
		Detail: &render.PayRunDetail{Period: "Dec 7 – Dec 20, 2026", Total: 1200, Preview: true, Start: "2026-12-07", Weeks: 2,
			Blocker: "Some staff are still clocked in during this period.", OpenShifts: []string{"Bob", "Cy"},
			Lines: []render.PayLineRow{{Name: "Ann", PayType: "hourly", Rate: 20, Regular: "40.00", Overtime: "6.00", Gross: 980},
				{Name: "Eve", PayType: "hourly", Regular: "0.00", Overtime: "0.00", Note: "No wage set"}}},
	}})
	body := rec.Body.String()
	for _, want := range []string{`value="2026-12-07" selected`, `value="2" selected`, "badge preview", "Still clocked in: Bob, Cy",
		"$20.00/h", "6.00", "$980.00", "No wage set", "Gross pay only", `href="/payroll?id=3"`} {
		if !strings.Contains(body, want) {
			t.Errorf("payroll page missing %q", want)
		}
	}
	if strings.Contains(body, "Save pay run") {
		t.Error("a blocked preview must not offer Save")
	}
}

// End-to-end: preview, save, mark paid, appears in the ledger.
func TestPayrollFlow(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_payroll")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	repos := repository.New(pool)
	svc := services.NewPayrollService(repository.NewPayrollRepository(repos), repository.NewTimeEntryRepository(repos), nil)
	ledger := services.NewLedgerService(repository.NewLedgerRepository(repos), nil)
	r := render.NewRenderer(loadTemplates(t), false)
	mux := http.NewServeMux()
	ph := handlers.NewPayrollHandler(r, svc)
	mux.Handle("/payroll", ph)
	mux.Handle("/payroll/", ph)
	mux.Handle("/ledger", handlers.NewLedgerHandler(r, ledger))
	owner := newAccount(t, ctx, pool, "owner@example.com")
	owner.Role = domain.RoleOwner
	h := asAccount(owner, mux)

	start := svc.LastFullWeek(context.Background())
	var staffID int
	if err := pool.QueryRow(ctx, `INSERT INTO staff (workspace_id, first_name, last_name, job_role, email, wage, payment_frequency, status)
		VALUES ($1, 'Ann', 'Lee', 'Cashier', 'ann@x.co', 20, 'hourly', 'active') RETURNING id`, owner.Workspace.ID).Scan(&staffID); err != nil {
		t.Fatal(err)
	}
	in := time.Date(start.Year(), start.Month(), start.Day()+1, 15, 0, 0, 0, time.UTC) // Tue 15:00 UTC
	if _, err := pool.Exec(ctx, `INSERT INTO time_entries (staff_id, clock_in, clock_out) VALUES ($1, $2, $3)`,
		staffID, in, in.Add(7*time.Hour+30*time.Minute)); err != nil {
		t.Fatal(err)
	}

	get := func(target string) string {
		t.Helper()
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, target, nil))
		return rec.Body.String()
	}
	post := func(target string, form url.Values) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, target, strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	startText := start.Format("2006-01-02")
	body := get("/payroll?start=" + startText + "&weeks=1")
	if !strings.Contains(body, "7.50") || !strings.Contains(body, "$150.00") || !strings.Contains(body, "Save pay run") {
		t.Fatalf("preview missing hours, gross or Save")
	}
	rec := post("/payroll", url.Values{"start": {startText}, "weeks": {"1"}})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("save: %d %s", rec.Code, rec.Body.String())
	}
	loc := rec.Header().Get("Location")
	id := strings.TrimPrefix(strings.Split(loc, "&")[0], "/payroll?id=")
	if body := get(loc); !strings.Contains(body, "Pay run saved") || !strings.Contains(body, "Record as paid") {
		t.Fatal("saved run should be shown as a draft with Record as paid")
	}
	if rec := post("/payroll", url.Values{"start": {startText}, "weeks": {"1"}}); rec.Code != http.StatusUnprocessableEntity ||
		!strings.Contains(rec.Body.String(), "already exists") {
		t.Fatalf("second save: %d", rec.Code)
	}

	// A two-week run that starts the week before covers the saved week too.
	earlier := start.AddDate(0, 0, -7).Format("2006-01-02")
	if body := get("/payroll?start=" + earlier + "&weeks=2"); !strings.Contains(body, "overlaps a pay run that already exists") ||
		strings.Contains(body, "Save pay run") {
		t.Fatal("an overlapping preview must show the blocker and no Save")
	}
	if rec := post("/payroll", url.Values{"start": {earlier}, "weeks": {"2"}}); rec.Code != http.StatusUnprocessableEntity ||
		!strings.Contains(rec.Body.String(), "overlaps a pay run that already exists") {
		t.Fatalf("overlapping save: %d", rec.Code)
	}
	var runCount int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM payroll_runs WHERE workspace_id = $1`, owner.Workspace.ID).Scan(&runCount); err != nil || runCount != 1 {
		t.Fatalf("overlapping run was saved: %d runs, %v", runCount, err)
	}

	if rec := post("/payroll/"+id+"/paid", url.Values{}); rec.Code != http.StatusSeeOther {
		t.Fatalf("mark paid: %d", rec.Code)
	}
	if rec := post("/payroll/"+id+"/delete", url.Values{}); rec.Code != http.StatusConflict {
		t.Fatalf("delete paid run: want 409, got %d", rec.Code)
	}
	if body := get("/ledger"); !strings.Contains(body, "from payroll") || !strings.Contains(body, "−$150.00") {
		t.Fatal("paid pay run should appear in the ledger as an expense")
	}
}
