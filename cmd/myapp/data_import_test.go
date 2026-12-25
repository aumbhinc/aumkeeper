package main

import (
	"context"
	"net/http"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"aumkeeper/api/handlers"
	"aumkeeper/db"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
)

// Import my business (#1707): every list in one place, each with its importer
// and a download of its own, for owners and admins.
func TestImportMyBusiness(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_import_business")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	accounts := repository.NewAccountRepository(repository.New(pool))
	owner := newAccount(t, ctx, pool, "lists-a@example.test")
	other := newAccount(t, ctx, pool, "lists-b@example.test")
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	tok := strings.Repeat("i", 42) + "A"
	if err := accounts.CreateSession(ctx, owner.User.ID, scheduleTokenHash(tok), time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	ws := owner.Workspace.ID
	for id, tag := range map[int]string{ws: "ours", other.Workspace.ID: "theirs"} {
		exec(`INSERT INTO customers (workspace_id, first_name, last_name) VALUES ($1, 'Café', $2), ($1, '=1+1', $2)`, id, tag)
		exec(`INSERT INTO staff (workspace_id, first_name, last_name, job_role, email, phone_number, ssn, ssn_last4, wage) VALUES ($1, 'Jane', $2, 'Cashier', '', '', '123-45-6789', '6789', 16.75)`, id, tag)
		exec(`INSERT INTO suppliers (workspace_id, name) VALUES ($1, $2)`, id, "Supply "+tag)
		exec(`INSERT INTO ledger_entries (workspace_id, entry_date, kind, category, description, amount) VALUES ($1, '2026-12-01', 'expense', 'Rent', $2, 850.25)`, id, "Rent "+tag)
	}

	app := secureHandler(buildRoutes(render.NewRenderer(loadTemplates(t), false), pool), false)
	b := &browser{t: t, app: app, cookies: map[string]string{handlers.SessionCookie: tok}}

	page := b.page("/data/import")
	for _, want := range []string{"Import my business", "2 in AumKeeper.", "1 in AumKeeper.", "None yet.", "Past sales"} {
		if !strings.Contains(page, want) {
			t.Errorf("the page is missing %q", want)
		}
	}
	if strings.Contains(page, "/data/lists/products.csv") {
		t.Error("an empty list has a download")
	}
	// Every button leads to a page that works, so the page can't promise an
	// importer that isn't there.
	imports := 0
	for _, m := range regexp.MustCompile(`<a class="btn[^"]*" href="([^"]+)"`).FindAllStringSubmatch(page, -1) {
		if rec := b.do(http.MethodGet, m[1], nil); rec.Code != http.StatusOK {
			t.Errorf("%s: %d", m[1], rec.Code)
		}
		if strings.HasSuffix(m[1], "/import") {
			imports++
		}
	}
	if imports != 5 {
		t.Errorf("%d importers on the page, want 5", imports)
	}
	if !strings.Contains(b.page("/data"), `href="/data/import"`) {
		t.Error("Your data doesn't lead to the page")
	}

	// One list: this business's records only, as the ZIP has them.
	for list, want := range map[string]string{"customers": "Café,ours", "staff": "Jane,", "suppliers": "Supply ours", "income_and_expenses": "Rent ours,850.25"} {
		rec := b.do(http.MethodGet, "/data/lists/"+list+".csv", nil)
		body := rec.Body.String()
		if rec.Code != http.StatusOK || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/csv") || !strings.HasPrefix(body, "\uFEFFid,") {
			t.Errorf("%s: %d %q %.40q", list, rec.Code, rec.Header().Get("Content-Type"), body)
		}
		if d := rec.Header().Get("Content-Disposition"); !strings.HasPrefix(d, "attachment;") || !strings.Contains(d, strings.ReplaceAll(list, "_", "-")) {
			t.Errorf("%s is saved as %q", list, d)
		}
		if !strings.Contains(body, want) || strings.Contains(body, "theirs") {
			t.Errorf("%s must hold %q and no other business's records: %q", list, want, body)
		}
		if strings.Contains(body, "6789") || strings.Contains(body, ",=1+1") {
			t.Errorf("%s holds a Social Security number or a live formula: %q", list, body)
		}
	}
	for _, path := range []string{"/data/lists/nothing.csv", "/data/lists/customers", "/data/lists/", "/data/lists/audit_history.csv", "/data/lists/payroll_runs.csv"} {
		if rec := b.do(http.MethodGet, path, nil); rec.Code != http.StatusNotFound {
			t.Errorf("%s: %d, want 404", path, rec.Code)
		}
	}

	// Members can't use either.
	exec(`UPDATE workspace_members SET role = 'member' WHERE workspace_id = $1 AND user_id = $2`, ws, owner.User.ID)
	for _, path := range []string{"/data/import", "/data/lists/customers.csv"} {
		if rec := b.do(http.MethodGet, path, nil); rec.Code != http.StatusForbidden || strings.Contains(rec.Body.String(), "Café") {
			t.Errorf("member %s: %d", path, rec.Code)
		}
	}
}
