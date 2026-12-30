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
	"regexp"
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

// An owner adds many tasks, customers and orders from lists (#1678).
func TestListImport(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_list_import")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	repos := repository.New(pool)
	staff := services.NewStaffService(repository.NewStaffRepository(repos))
	customers := services.NewCustomerService(repository.NewCustomerRepository(repos))
	products := services.NewProductService(repository.NewProductRepository(repos))
	h := handlers.NewListImportHandler(render.NewRenderer(loadTemplates(t), false), &services.ListImportService{
		Repo: repository.NewListImportRepository(repos), Tasks: services.NewTaskService(repository.NewTaskRepository(repos)), Staff: staff,
		Customers: customers, Products: products, Orders: services.NewOrderService(repository.NewOrderRepository(repos), time.UTC),
		Location: time.UTC, Now: time.Now, Books: repository.NewBooksLock(repos),
	})
	owner := newAccount(t, ctx, pool, "owner@example.com")
	owner.Role = domain.RoleOwner
	member := owner
	member.Role = domain.RoleMember
	other := newAccount(t, ctx, pool, "other@example.com")
	other.Role = domain.RoleOwner
	ws := owner.Workspace.ID

	send := func(acct domain.Account, target, list, file string) *httptest.ResponseRecorder {
		var body bytes.Buffer
		m := multipart.NewWriter(&body)
		_ = m.WriteField("list", list)
		if file != "" {
			f, _ := m.CreateFormFile("file", "list.csv")
			_, _ = f.Write([]byte(file))
		}
		_ = m.Close()
		req := httptest.NewRequest(http.MethodPost, target, &body)
		req.Header.Set("Content-Type", m.FormDataContentType())
		rec := httptest.NewRecorder()
		asAccount(acct, h).ServeHTTP(rec, req)
		return rec
	}
	// near sends a list back with the button that leaves a column out.
	near := func(list, leave string) string {
		form := url.Values{"list": {list}, "leave": {leave}, "near_heading": {"Phone daytime", "Customer notes"}, "near_as": {"Phone", "Notes"}}
		var body bytes.Buffer
		m := multipart.NewWriter(&body)
		for k, vs := range form {
			for _, v := range vs {
				_ = m.WriteField(k, v)
			}
		}
		_ = m.Close()
		req := httptest.NewRequest(http.MethodPost, "/customers/import", &body)
		req.Header.Set("Content-Type", m.FormDataContentType())
		rec := httptest.NewRecorder()
		asAccount(owner, h).ServeHTTP(rec, req)
		return rec.Body.String()
	}
	count := func(q string, args ...any) (n int) {
		t.Helper()
		if err := pool.QueryRow(ctx, q, args...).Scan(&n); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		return n
	}
	hidden := regexp.MustCompile(`(?s)<textarea name="list" hidden>\n?(.*?)</textarea>`)
	// check opens the check page and returns it with the list it would send.
	check := func(kind, list, file string, want ...string) string {
		t.Helper()
		rec := send(owner, "/"+kind+"/import", list, file)
		page := html.UnescapeString(rec.Body.String())
		for _, s := range want {
			if rec.Code != http.StatusOK || !strings.Contains(page, s) {
				t.Errorf("%s check (%d) is missing %q", kind, rec.Code, s)
			}
		}
		if m := hidden.FindStringSubmatch(page); m != nil {
			return m[1]
		}
		return ""
	}
	// commit sends it four times at once.
	commit := func(kind, list string) {
		t.Helper()
		var wg sync.WaitGroup
		for range 4 {
			wg.Go(func() {
				if rec := send(owner, "/"+kind+"/import/commit", list, ""); rec.Code != http.StatusSeeOther && rec.Code != http.StatusOK {
					t.Errorf("%s commit: %d", kind, rec.Code)
				}
			})
		}
		wg.Wait()
	}

	// Tasks.
	for _, s := range []domain.Staff{{FirstName: "Maria", LastName: "Lopez"}, {FirstName: "Sam", LastName: "King"}, {FirstName: "Sam", LastName: "Roe"}} {
		s.WorkspaceID = ws
		if _, err := staff.CreateStaff(ctx, s); err != nil {
			t.Fatal(err)
		}
	}
	list := check("tasks", "Clean fryer, grill and hood, Maria, tomorrow\nCount the drawer, daily, high\nMop, Sam\nclean fryer, grill and hood, Maria Lopez, tomorrow", "",
		"3 to add", "1 skipped", "Clean fryer, grill and hood", "Maria Lopez · Due", "High priority · Repeats daily", "More than one person is called Sam", "already on line 1")
	if n := count("SELECT count(*) FROM tasks WHERE workspace_id = $1", ws); n != 0 {
		t.Fatal("checking saved a task")
	}
	commit("tasks", list)
	if n := count("SELECT count(*) FROM tasks WHERE workspace_id = $1", ws); n != 3 {
		t.Errorf("tasks = %d, want 3", n)
	}
	if n := count("SELECT count(*) FROM tasks t JOIN staff s ON s.id = t.staff_id WHERE t.workspace_id = $1 AND s.last_name = 'Lopez' AND t.due_date IS NOT NULL AND t.created_by = $2", ws, owner.User.ID); n != 1 {
		t.Errorf("Maria's task: %d", n)
	}
	// A column with a near name is read, said, and can be left out (#1725).
	check("customers", "", "Name,Phone daytime,Customer notes,Emergency phone\nNora Near,555-123-9999,Call first,555-000-1111\n",
		"1 to add", "Not used: Emergency phone", "“Phone daytime” was read as <strong>Phone</strong>", "“Customer notes” was read as <strong>Notes</strong>", "Leave it out")
	check("customers", "", "Name,Home phone,Phone daytime\nNora Near,555-123-9999,555-000-1111\n",
		"1 to add", "The columns “Home phone” and “Phone daytime” could each be Phone, so none of them was read.")
	if page := near("Name,Phone,Notes\nNora Near,555-123-9999,Call first\n", "Phone"); strings.Contains(page, "555-123-9999") || strings.Contains(page, "“Phone daytime”") ||
		!strings.Contains(page, "“Customer notes” was read as") || !strings.Contains(page, "1 to add") {
		t.Errorf("phone was not left out, or the other notice went:\n%s", page)
	}
	check("tasks", "", "Task,Assigned to,Due date,Priority,Pay\nRestock,Zoe,someday,High,19.25\nWipe,Zoe,,Soon,\n", "1 to add", "1 to fix", "Not used: Pay", "due date can't be read", "Nobody on your staff list is called Zoe", "Priority set to Medium")

	// Finished tasks come in as done, with the day they were finished
	// (#1806), and the same list sent again adds nothing.
	done := "Task,Assigned to,Due date,Repeat,Status,Completed on,Notes\n" +
		"Degrease kitchen,Maria,2026-12-25,,,,[Completed on 2026-12-25 at 18:02 UTC] Use 409\n" +
		"Restock tea,Maria,2026-12-25,Daily,Done,2026-12-24,\n" +
		"Restock tea,Maria,2026-12-25,,Done,2026-12-23,\n" +
		"Flatten boxes,,2026-12-25,,Completed,,\n" +
		"Wash windows,,,,In progress,,\n" +
		"Old sign,,,,Cancelled,,\n" +
		"Count the drawer,,,,Done,2026-12-20,\n" +
		"Paint wall,,,,Done,2099-01-01,\n"
	list = check("tasks", "", done, "5 to add", "2 skipped", "1 to fix", "Done Fri, Dec 25, 2026", "Done, day not given",
		"In progress", "cancelled, so it is left out", "Mark it done there", "hasn't happened yet", "won't repeat")
	commit("tasks", list)
	if n := count("SELECT count(*) FROM tasks WHERE workspace_id = $1 AND status = 'done'", ws); n != 4 {
		t.Errorf("finished tasks = %d, want 4", n)
	}
	if n := count("SELECT count(*) FROM tasks WHERE workspace_id = $1 AND title = 'Degrease kitchen' AND status = 'done' AND completed_at = '2026-12-25 18:02+00' AND notes LIKE '[Completed on%'", ws); n != 1 {
		t.Errorf("finish time from the notes: %d", n)
	}
	if n := count("SELECT count(*) FROM tasks WHERE workspace_id = $1 AND title = 'Flatten boxes' AND completed_at IS NULL", ws); n != 1 {
		t.Error("an unknown finish day was made up")
	}
	check("tasks", "", done, "0 to add", "already on your task list")

	// Customers.
	list = check("customers", "", "Name,Phone,Email,State,Zip,Balance\nMaria Lopez,(555) 123-4567,MARIA@example.com,tx,75040,12.00\nJose,12,,,7305,\nGolden Moon LLC,,,,,\nmaria lopez,555-123-4567,,,,\n",
		"3 to add", "1 skipped", "Not used: Balance", "Texas", "ZIP code read as 07305", "Phone number left out", "Saved under Company")
	commit("customers", list)
	if n := count("SELECT count(*) FROM customers WHERE workspace_id = $1", ws); n != 3 {
		t.Errorf("customers = %d, want 3", n)
	}
	if n := count("SELECT count(*) FROM customers WHERE workspace_id = $1 AND phone_number = '555-123-4567' AND email = 'maria@example.com' AND state = 'Texas'", ws); n != 1 {
		t.Errorf("Maria: %d", n)
	}
	// A whole name beside a first or last name is saved whole.
	for _, c := range []struct{ list, first, last string }{
		{"Name,Frist name\nRosa Vega,Rosa\n", "Rosa", "Vega"},
		{"Name,Lasst name\nPeter Brown,Brown\n", "Peter", "Brown"},
		{"Name,First name\nInes Costa,Ines\n", "Ines", "Costa"},
		{"Name,Last name\nAna de la Cruz,de la Cruz\n", "Ana", "de la Cruz"},
		{"Name,Frist name\nJohn John,John\n", "John", "John"},
		{"Name,First name\n\"John Smith, John\",John\n", "John", "John Smith"},
	} {
		commit("customers", check("customers", "", c.list, "1 to add"))
		if n := count("SELECT count(*) FROM customers WHERE workspace_id = $1 AND first_name = '"+c.first+"' AND last_name = '"+c.last+"' AND COALESCE(company, '') = ''", ws); n != 1 {
			t.Errorf("%q saved %s %s %d times, want once", c.list, c.first, c.last, n)
		}
	}
	if _, err := pool.Exec(ctx, "DELETE FROM customers WHERE workspace_id = $1 AND last_name IN ('Vega', 'Brown', 'Costa', 'de la Cruz', 'John', 'John Smith')", ws); err != nil {
		t.Fatal(err)
	}

	// Orders: priced and taken out of stock by AumKeeper.
	for _, p := range []domain.Product{{SKU: "OJ-1", Name: "Orange juice", Price: 3, StockQuantity: 10}, {SKU: "BG-1", Name: "Bagel", Price: 1.5, StockQuantity: 5}} {
		p.WorkspaceID = ws
		if _, err := products.CreateProduct(ctx, p); err != nil {
			t.Fatal(err)
		}
	}
	list = check("orders", "", "Customer,Product,Qty,Price\nMaria Lopez,Orange juice,3,0.01\nmaria@example.com,BG-1,2,0.01\nWalk-in,orange juice,1,0.01\n",
		"2 to add", "Not used: Price", "Total $12.00", "3 × Orange juice · 2 × Bagel", "Walk-in customer", "No sales tax is added")
	commit("orders", list)
	stock := func(sku string) int {
		return count("SELECT stock_quantity FROM products WHERE workspace_id = $1 AND sku = $2", ws, sku)
	}
	if n := count("SELECT count(*) FROM orders WHERE workspace_id = $1 AND status = 'open'", ws); n != 2 {
		t.Errorf("orders = %d, want 2", n)
	}
	if n := count("SELECT count(*) FROM orders WHERE workspace_id = $1 AND total = 12", ws); n != 1 {
		t.Errorf("Maria's order should be 3 x 3.00 + 2 x 1.50 = 12.00")
	}
	if a, b := stock("OJ-1"), stock("BG-1"); a != 6 || b != 3 {
		t.Errorf("stock = %d and %d, want 6 and 3", a, b)
	}
	if n := count("SELECT count(*) FROM invoices WHERE workspace_id = $1", ws); n != 0 {
		t.Errorf("invoices = %d: an open order has none yet", n)
	}
	// The same file on a new page adds nothing.
	check("orders", list, "", "0 to add", "2 skipped", "already added from a list")
	// Nothing past, unknown or out of stock; one bad line holds its order.
	bad := "Maria Lopez, Bagel, 1\nMaria Lopez, Caviar, 1\nWalk-in, Orange juice, 1, 1/5/2020\nWalk-in, Bagel, 4\nNobody Known, Bagel, 1\nWalk-in, Bagel, 1.5, tomorrow"
	check("orders", bad, "", "0 to add", "5 to fix", "Line 2: Caviar is not among your active products", "past sales can't go in here", "only 3 of Bagel left", "not in your customers", "whole numbers")
	rec := send(owner, "/orders/import/commit", bad+"\nGolden Moon LLC, Orange juice, 2", "")
	if page := html.UnescapeString(rec.Body.String()); rec.Code != http.StatusOK || !strings.Contains(page, "1 added now. 5 not saved.") || strings.Contains(page, "Golden Moon") {
		t.Errorf("partial commit: %d", rec.Code)
	}
	if n := count("SELECT count(*) FROM orders WHERE workspace_id = $1", ws); n != 3 {
		t.Errorf("orders = %d, want 3", n)
	}

	// From the review of #1679: two order numbers are two orders even with the
	// same items, a day without its year can't become next year's, and a comma
	// in a quantity is never dropped.
	if _, err := pool.Exec(ctx, "UPDATE products SET stock_quantity = 100 WHERE workspace_id = $1", ws); err != nil {
		t.Fatal(err)
	}
	list = check("orders", "Order #,Customer,Product,Qty\n101,Walk-in,OJ-1,2\n102,Walk-in,OJ-1,2\n103,Maria Lopez,Bagel,1\n104,Maria Lopez,Bagel,1", "", "4 to add", "already has an order from a list today")
	commit("orders", list)
	if n := count("SELECT count(*) FROM orders WHERE workspace_id = $1", ws); n != 7 {
		t.Errorf("orders = %d, want 7", n)
	}
	if a, b := stock("OJ-1"), stock("BG-1"); a != 96 || b != 98 {
		t.Errorf("stock = %d and %d, want 96 and 98", a, b)
	}
	yesterday := time.Now().UTC().AddDate(0, 0, -1)
	check("orders", "Walk-in, Bagel, 1, "+yesterday.Format("1/2"), "", "0 to add", "Write the year")
	check("orders", "", "Customer;Product;Qty\nWalk-in;Bagel;3,00\n", "0 to add", "without a comma")
	if rec := send(owner, "/orders/import/commit", "Walk-in, Bagel, 7", ""); rec.Header().Get("Location") != "/orders?list=1-0" {
		t.Errorf("after adding one order: %q", rec.Header().Get("Location"))
	}

	// Another business compares with its own records and can't sell ours;
	// members can't use the pages.
	if page := send(other, "/customers/import", "Maria Lopez", "").Body.String(); !strings.Contains(page, "1 to add") {
		t.Error("another business's customers were compared")
	}
	if page := send(other, "/orders/import", "Walk-in, Orange juice, 1", "").Body.String(); !strings.Contains(page, "0 to add") {
		t.Error("another business's product was found")
	}
	for _, kind := range []string{"tasks", "customers", "orders"} {
		for _, target := range []string{fmt.Sprintf("/%s/import", kind), fmt.Sprintf("/%s/import/commit", kind)} {
			if rec := send(member, target, "Mia", ""); rec.Code != http.StatusForbidden {
				t.Errorf("member %s: %d", target, rec.Code)
			}
		}
		get := httptest.NewRecorder()
		asAccount(owner, h).ServeHTTP(get, httptest.NewRequest(http.MethodGet, "/"+kind+"/import", nil))
		if get.Code != http.StatusOK || !strings.Contains(get.Body.String(), "Add several "+kind) {
			t.Errorf("%s page: %d", kind, get.Code)
		}
	}
	// A file with private columns is not shown again when it can't be read.
	if rec := send(owner, "/customers/import", "", "Name,SSN\nPat Roe,000-12-3456\n\"Lee,000-12-3456\nMo,1\n"); rec.Code != http.StatusUnprocessableEntity || strings.Contains(rec.Body.String(), "3456") {
		t.Errorf("unreadable file: %d", rec.Code)
	}
}
