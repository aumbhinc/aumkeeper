package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"

	"aumkeeper/api/handlers"
	"aumkeeper/db"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

func TestCustomerStatementPage(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_statement")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	owner := newAccount(t, ctx, pool, "statement-owner@example.test")
	owner.Role = domain.RoleOwner
	member := owner
	member.Role = domain.RoleMember
	other := newAccount(t, ctx, pool, "statement-other@example.test")

	repos := repository.New(pool)
	customers := repository.NewCustomerRepository(repos)
	ann, err := customers.Create(ctx, domain.Customer{WorkspaceID: owner.Workspace.ID, Company: "Ann Co", Status: "active"})
	if err != nil {
		t.Fatal(err)
	}
	h := handlers.NewCustomersHandler(render.NewRenderer(loadTemplates(t), false), services.NewCustomerService(customers)).
		WithStatements(pool, nil)
	get := func(a domain.Account, path string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		asAccount(a, h).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		return rec
	}
	base := "/customers/" + strconv.Itoa(ann.ID) + "/statement"

	rec := get(owner, base+"?from=2026-12-01&to=2026-12-31")
	body := rec.Body.String()
	for _, want := range []string{"Statement: Ann Co", "Opening balance", "Closing balance", "No activity in this range", "Download CSV"} {
		if rec.Code != 200 || !strings.Contains(body, want) {
			t.Fatalf("page (%d) missing %q", rec.Code, want)
		}
	}
	if csv := get(owner, base+"?from=2026-12-01&to=2026-12-31&format=csv"); csv.Code != 200 ||
		!strings.HasPrefix(csv.Header().Get("Content-Type"), "text/csv") ||
		!strings.HasPrefix(csv.Body.String(), "Date,Description,Charge,Payment or credit,Balance\n") {
		t.Errorf("csv: %d %q %q", csv.Code, csv.Header().Get("Content-Type"), csv.Body.String())
	}
	if bad := get(owner, base+"?from=2026-12-31&to=2026-12-01"); !strings.Contains(bad.Body.String(), "end date is before") {
		t.Error("an inverted range must explain itself")
	}
	if bad := get(owner, base+"?from=nonsense"); !strings.Contains(bad.Body.String(), "Dates must look like") {
		t.Error("an unreadable date must explain itself")
	}
	if long := get(owner, base+"?from=2020-01-01&to=2026-12-31"); !strings.Contains(long.Body.String(), "a year or less") {
		t.Error("a multi-year range must be refused")
	}
	if rec := get(member, base); rec.Code != http.StatusForbidden {
		t.Errorf("staff must not see statements: %d", rec.Code)
	}
	if rec := get(other, base); rec.Code != http.StatusNotFound {
		t.Errorf("another workspace's customer: %d", rec.Code)
	}
}
