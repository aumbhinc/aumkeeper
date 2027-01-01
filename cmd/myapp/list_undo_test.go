package main

import (
	"bytes"
	"context"
	"fmt"
	"html"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"aumkeeper/api/handlers"
	"aumkeeper/db"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

// An owner takes back a list added by mistake (#1716): only what nobody has
// touched since, once, and the corrected list can be added after.
func TestListUndo(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_list_undo")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	repos := repository.New(pool)
	staff := services.NewStaffService(repository.NewStaffRepository(repos))
	products := services.NewProductService(repository.NewProductRepository(repos))
	now := func() time.Time { return time.Date(2026, 12, 25, 15, 0, 0, 0, time.UTC) }
	h := handlers.NewListImportHandler(render.NewRenderer(loadTemplates(t), false), &services.ListImportService{
		Repo: repository.NewListImportRepository(repos), Staff: staff, Tasks: services.NewTaskService(repository.NewTaskRepository(repos)),
		Customers: services.NewCustomerService(repository.NewCustomerRepository(repos)), Products: products,
		Orders:   services.NewOrderService(repository.NewOrderRepository(repos), time.UTC),
		Schedule: services.NewScheduleService(repository.NewShiftRepository(repos), repository.NewPayrollRepository(repos)),
		Ledger:   services.NewLedgerService(repository.NewLedgerRepository(repos), time.UTC),
		Books:    repository.NewBooksLock(repos), Location: time.UTC, Now: now,
	})
	owner := newAccount(t, ctx, pool, "owner@example.com")
	owner.Role = domain.RoleOwner
	other := newAccount(t, ctx, pool, "other@example.com")
	other.Role = domain.RoleOwner
	ws := owner.Workspace.ID

	add := func(kind, list string) {
		t.Helper()
		var body bytes.Buffer
		m := multipart.NewWriter(&body)
		_ = m.WriteField("list", list)
		_ = m.WriteField("week", "2026-12-28")
		_ = m.Close()
		req := httptest.NewRequest(http.MethodPost, "/"+kind+"/import/commit", &body)
		req.Header.Set("Content-Type", m.FormDataContentType())
		rec := httptest.NewRecorder()
		asAccount(owner, h).ServeHTTP(rec, req)
		if rec.Code != http.StatusSeeOther {
			t.Fatalf("add %s: %d", kind, rec.Code)
		}
	}
	count := func(q string, args ...any) (n int) {
		t.Helper()
		if err := pool.QueryRow(ctx, q, args...).Scan(&n); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		return n
	}
	exec := func(q string, args ...any) {
		t.Helper()
		if tag, err := pool.Exec(ctx, q, args...); err != nil || tag.RowsAffected() == 0 {
			t.Fatalf("%s: %v", q, err)
		}
	}
	last := func(kind string) int {
		t.Helper()
		return count("SELECT max(id) FROM list_imports WHERE workspace_id = $1 AND kind = $2", ws, kind)
	}
	undo := func(acct domain.Account, kind string, id int) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/"+kind+"/import/undo", strings.NewReader(url.Values{"id": {fmt.Sprint(id)}}.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		asAccount(acct, h).ServeHTTP(rec, req)
		return rec
	}
	// takeBack undoes the last list and checks what the page says of it.
	takeBack := func(kind, want string) {
		t.Helper()
		rec := undo(owner, kind, last(kind))
		if rec.Code != http.StatusSeeOther {
			t.Fatalf("undo %s: %d", kind, rec.Code)
		}
		page := httptest.NewRecorder()
		asAccount(owner, h).ServeHTTP(page, httptest.NewRequest(http.MethodGet, rec.Header().Get("Location"), nil))
		if s := html.UnescapeString(page.Body.String()); page.Code != http.StatusOK || !strings.Contains(s, want) {
			t.Errorf("undo %s (%d): the page doesn't say %q", kind, page.Code, want)
		}
	}

	for _, s := range []domain.Staff{{FirstName: "Maria", LastName: "Lopez"}} {
		s.WorkspaceID = ws
		if _, err := staff.CreateStaff(ctx, s); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := products.CreateProduct(ctx, domain.Product{WorkspaceID: ws, SKU: "OJ-1", Name: "Orange juice", Price: 3, StockQuantity: 10}); err != nil {
		t.Fatal(err)
	}

	// Customers: one changed and one with an order stay. One added by hand
	// was never part of the list.
	exec("INSERT INTO customers (workspace_id, first_name, last_name) VALUES ($1, 'By', 'Hand')", ws)
	add("customers", "Un Touched\nEd Ited\nHas Order\nBy Hand")
	exec("UPDATE customers SET notes = 'calls on Friday' WHERE workspace_id = $1 AND first_name = 'Ed'", ws)
	add("orders", "Has Order, Orange juice, 1")
	takeBack("customers", "Undone: 1 customer removed. 2 customers left")
	if n := count("SELECT count(*) FROM customers WHERE workspace_id = $1 AND NOT is_walk_in", ws); n != 3 {
		t.Errorf("customers = %d, want 3", n)
	}

	// Orders: cancelled, stock back once, however often it is sent. One that
	// was handed over stays. The same list can then be added again.
	stock := func() int {
		return count("SELECT stock_quantity FROM products WHERE workspace_id = $1 AND sku = 'OJ-1'", ws)
	}
	list := "Order #,Customer,Product,Qty\n101,Walk-in,OJ-1,2\n102,Walk-in,OJ-1,3\n"
	add("orders", list)
	exec("UPDATE orders SET status = 'fulfilled' WHERE workspace_id = $1 AND total = 6", ws)
	if n := stock(); n != 4 {
		t.Fatalf("stock = %d, want 4", n)
	}
	var wg sync.WaitGroup
	id := last("orders")
	for range 4 {
		wg.Go(func() {
			if rec := undo(owner, "orders", id); rec.Code != http.StatusSeeOther {
				t.Errorf("undo at once: %d", rec.Code)
			}
		})
	}
	wg.Wait()
	takeBack("orders", "Undone: 1 order cancelled. 1 order left")
	if n := stock(); n != 7 {
		t.Errorf("stock after undo = %d, want 7", n)
	}
	add("orders", list)
	if n, open := stock(), count("SELECT count(*) FROM orders WHERE workspace_id = $1 AND status = 'open' AND total = 9", ws); n != 4 || open != 1 {
		t.Errorf("added again: stock %d and %d open orders, want 4 and 1", n, open)
	}

	// Tasks: one with a comment and one started stay.
	add("tasks", "Mop\nSweep\nDust")
	exec("INSERT INTO task_comments (task_id, author, body) SELECT id, 'Maria', 'done half' FROM tasks WHERE workspace_id = $1 AND title = 'Sweep'", ws)
	exec("UPDATE tasks SET status = 'in_progress' WHERE workspace_id = $1 AND title = 'Dust'", ws)
	takeBack("tasks", "Undone: 1 task removed. 2 tasks left")
	add("tasks", "Mop")
	if n := count("SELECT count(*) FROM tasks WHERE workspace_id = $1", ws); n != 3 {
		t.Errorf("tasks = %d, want 3", n)
	}

	// Shifts: a published one stays, because Maria has seen it.
	add("schedule", "Maria, Monday, 9am-5pm\nMaria, Tuesday, 9am-5pm")
	exec("UPDATE shifts SET published_at = NOW() WHERE workspace_id = $1 AND starts_at < '2026-12-29'", ws)
	takeBack("schedule", "Undone: 1 shift removed. 1 shift left")

	// Suppliers, and expenses in closed books.
	add("purchasing", "Garland Beverage\nFresh Bakery")
	takeBack("purchasing", "Undone: 2 suppliers removed.")
	add("ledger", "2026-12-01, Rent, 1500\n2026-12-20, Supplies, 40")
	if err := repository.NewBooksLock(repos).Close(ctx, ws, owner.User.ID, time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	takeBack("ledger", "Undone: 1 expense removed. 1 expense left")
	if n := count("SELECT (sum(amount) * 100)::int FROM ledger_entries WHERE workspace_id = $1 AND kind = 'expense'", ws); n != 150000 {
		t.Errorf("expenses = %d cents, want 150000", n)
	}

	// Someone changes the first record while the second is still being added:
	// it was changed since it was added, so it stays, with the change.
	for _, c := range []struct{ kind, table, list, second, change, changed, want string }{
		{"purchasing", "suppliers", "Early Farms\nLate Farms", "NEW.name = 'Late Farms'",
			"UPDATE suppliers SET contact_name = 'Ana' WHERE workspace_id = NEW.workspace_id AND name = 'Early Farms'",
			"contact_name = 'Ana'", "Undone: 1 supplier removed. 1 supplier left"},
		{"ledger", "ledger_entries", "2026-12-21, Supplies, 41\n2026-12-22, Supplies, 42", "NEW.amount = 42",
			"UPDATE ledger_entries SET description = 'changed' WHERE workspace_id = NEW.workspace_id AND amount = 41",
			"description = 'changed'", "Undone: 1 expense removed. 1 expense left"},
		{"orders", "orders", "Order #,Customer,Product,Qty,Notes\n201,Walk-in,OJ-1,1,early\n202,Walk-in,OJ-1,1,late\n", "NEW.notes LIKE '%late%'",
			"UPDATE orders SET notes = 'changed' WHERE workspace_id = NEW.workspace_id AND notes LIKE '%early%'",
			"notes = 'changed' AND status = 'open'", "Undone: 1 order cancelled. 1 order left"},
	} {
		if _, err := pool.Exec(ctx, "CREATE FUNCTION change_first() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN "+c.change+"; RETURN NEW; END $$;"+
			"CREATE TRIGGER change_first BEFORE INSERT ON "+c.table+" FOR EACH ROW WHEN ("+c.second+") EXECUTE FUNCTION change_first()"); err != nil {
			t.Fatal(err)
		}
		add(c.kind, c.list)
		if _, err := pool.Exec(ctx, "DROP FUNCTION change_first() CASCADE"); err != nil {
			t.Fatal(err)
		}
		takeBack(c.kind, c.want)
		if n := count("SELECT count(*) FROM "+c.table+" WHERE workspace_id = $1 AND "+c.changed, ws); n != 1 {
			t.Errorf("%s: the record changed meanwhile is there %d times, want once", c.kind, n)
		}
	}

	// Nobody else can: not another business, not a member, not through the
	// wrong page.
	add("tasks", "Polish")
	id = last("tasks")
	if rec := undo(other, "tasks", id); rec.Code != http.StatusNotFound {
		t.Errorf("another business: %d", rec.Code)
	}
	if rec := undo(owner, "customers", id); rec.Code != http.StatusNotFound {
		t.Errorf("the wrong page: %d", rec.Code)
	}
	member := owner
	member.Role = domain.RoleMember
	if rec := undo(member, "tasks", id); rec.Code != http.StatusForbidden {
		t.Errorf("member: %d", rec.Code)
	}
	if n := count("SELECT count(*) FROM tasks WHERE workspace_id = $1 AND title = 'Polish'", ws); n != 1 {
		t.Error("a refused undo removed the task")
	}
}
