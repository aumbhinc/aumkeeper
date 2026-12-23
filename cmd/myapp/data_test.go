package main

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/csv"
	"io"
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
	"aumkeeper/internal/export"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"

	"github.com/jackc/pgx/v5"
)

// Owners and admins can download everything; only the owner can delete,
// after typing the business name; a paid plan must be cancelled first;
// deleting removes every record (posted accounting included) and leaves
// other businesses and the person's sign-in alone.
func TestExportAndDeleteBusiness(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_data")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	count := func(sql string, args ...any) int {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx, sql, args...).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	repos := repository.New(pool)
	customers := services.NewCustomerService(repository.NewCustomerRepository(repos))
	products := services.NewProductService(repository.NewProductRepository(repos))
	orders := services.NewOrderService(repository.NewOrderRepository(repos), nil)
	invoices := services.NewInvoiceService(repository.NewInvoiceRepository(repos), nil)
	staffSvc := services.NewStaffService(repository.NewStaffRepository(repos))

	fill := func(ws int, tag string) {
		t.Helper()
		c, err := customers.CreateCustomer(ctx, domain.Customer{WorkspaceID: ws, FirstName: "Carl", LastName: tag, Email: tag + "@client.test"})
		if err != nil {
			t.Fatal(err)
		}
		p, err := products.CreateProduct(ctx, domain.Product{WorkspaceID: ws, SKU: "R" + tag, Name: "Rice " + tag, Price: 10, StockQuantity: 10})
		if err != nil {
			t.Fatal(err)
		}
		o, err := orders.CreateOrder(ctx, domain.Order{WorkspaceID: ws, CustomerID: c.ID, Items: []domain.OrderItem{{ProductID: p.ID, Quantity: 2}}})
		if err != nil {
			t.Fatal(err)
		}
		inv, err := invoices.CreateInvoice(ctx, ws, o.ID)
		if err != nil {
			t.Fatal(err)
		}
		exec(`INSERT INTO invoice_payments (workspace_id, invoice_id, paid_on, amount, method) VALUES ($1, $2, CURRENT_DATE, 5, 'cash')`, ws, inv.ID)
		st, err := staffSvc.CreateStaff(ctx, domain.Staff{WorkspaceID: ws, FirstName: "Jane", LastName: tag, Role: "Cashier", Email: "jane" + tag + "@x.test", PhoneNumber: "555-123-4567"})
		if err != nil {
			t.Fatal(err)
		}
		exec(`UPDATE staff SET ssn = '123-45-6789', ssn_last4 = '6789' WHERE id = $1`, st.ID)
		var taskID int
		if err := pool.QueryRow(ctx, `INSERT INTO tasks (workspace_id, staff_id, title) VALUES ($1, $2, 'Open up') RETURNING id`, ws, st.ID).Scan(&taskID); err != nil {
			t.Fatal(err)
		}
		exec(`INSERT INTO task_issues (task_id, title, resolved) VALUES ($1, $2, true), ($1, $3, false)`,
			taskID, "Check register "+tag, "Check window "+tag)
		exec(`INSERT INTO service_inquiries (workspace_id, product_id, product_name, name, email, message, token)
			VALUES ($1, $2, 'Shower door', 'Quinn', $3, 'How much?', $4)`, ws, p.ID, "quote-"+tag+"@client.test", "secret-form-token-"+tag)
		exec(`INSERT INTO ledger_entries (workspace_id, entry_date, kind, category, description, amount) VALUES ($1, '2026-12-01', 'expense', 'Rent', $2, 850.25)`, ws, "Shop rent "+tag)
		exec(`WITH s AS (INSERT INTO suppliers (workspace_id, name) VALUES ($1, $2) RETURNING id),
			po AS (INSERT INTO purchase_orders (workspace_id, supplier_id, number, note, request_key) SELECT $1, id, 1, $3, $4 FROM s RETURNING id)
			INSERT INTO purchase_order_lines (workspace_id, po_id, product_id, ordered_units, unit_cost_cents) SELECT $1, id, $5, 12, 345 FROM po`,
			ws, "Supply house "+tag, "Weekly order "+tag, "secret-request-key-"+tag, p.ID)
		// A receipt and a bill hang off the order; together they used to block
		// the delete below (#1275).
		exec(`INSERT INTO stock_receipts (workspace_id, product_id, packs, units, cost_before, cost_after, stock_before, request_key, po_line_id)
			SELECT $1, product_id, 12, 12, 0, 3.45, 0, $2, id FROM purchase_order_lines WHERE workspace_id = $1`, ws, "receipt-request-key-"+tag)
		exec(`INSERT INTO purchase_order_bills (workspace_id, po_id, supplier_id, bill_key, cents, billed_on, request_key)
			SELECT $1, id, supplier_id, $2, 4140, '2026-12-01', $3 FROM purchase_orders WHERE workspace_id = $1`, ws, "bill-key-for-order-"+tag, "bill-request-key-000-"+tag)
		// A posted journal, which is otherwise immutable.
		var a1, a2, j int
		if err := pool.QueryRow(ctx, `INSERT INTO accounting_accounts (workspace_id, code, name, account_group, normal_side) VALUES ($1, '9001', 'Cash test', 1, 'debit') RETURNING id`, ws).Scan(&a1); err != nil {
			t.Fatal(err)
		}
		if err := pool.QueryRow(ctx, `INSERT INTO accounting_accounts (workspace_id, code, name, account_group, normal_side) VALUES ($1, '9002', 'Sales test', 4, 'credit') RETURNING id`, ws).Scan(&a2); err != nil {
			t.Fatal(err)
		}
		if err := pool.QueryRow(ctx, `INSERT INTO accounting_journals (workspace_id, entry_date, source_key) VALUES ($1, CURRENT_DATE, 'test-'||$2::text) RETURNING id`, ws, tag).Scan(&j); err != nil {
			t.Fatal(err)
		}
		exec(`INSERT INTO accounting_lines (workspace_id, journal_id, account_id, debit_cents, credit_cents) VALUES ($1, $2, $3, 2000, 0), ($1, $2, $4, 0, 2000)`, ws, j, a1, a2)
		exec(`UPDATE accounting_journals SET posted = true WHERE id = $1`, j)
		// A supplier bill's journal and a supplier payment carry one-time
		// form keys, which must stay out of the files.
		exec(`INSERT INTO accounting_journals (workspace_id, entry_date, source_key, description) VALUES
			($1, CURRENT_DATE, 'receipt:bill-key-for-order-'||$2::text, 'Supplier bill'),
			($1, CURRENT_DATE, 'vendor-payment:po-pay-secretpay'||$2::text, 'Vendor payment po-pay-secretpay'||$2::text)`, ws, tag)
		exec(`INSERT INTO shifts (workspace_id, staff_id, starts_at, ends_at, position) VALUES ($1, $2, '2026-12-01 09:00Z', '2026-12-01 17:00Z', $3)`, ws, st.ID, "Front counter "+tag)
		exec(`WITH r AS (INSERT INTO payroll_runs (workspace_id, period_start, period_end, total_gross) VALUES ($1, '2026-11-01', '2026-11-15', 640) RETURNING id)
			INSERT INTO payroll_lines (run_id, staff_id, name, pay_type, rate, regular_hours, overtime_hours, gross) SELECT id, $2, $3, 'hourly', 16, 40, 0, 640 FROM r`, ws, st.ID, "Payline "+tag)
		exec(`UPDATE staff SET wage = 16.75 WHERE id = $1`, st.ID)
		exec(`INSERT INTO audit_events (workspace_id, actor_label, subject, subject_id, action, fields) VALUES ($1, $2, 'staff', $3, 'update', '{wage}')`, ws, "auditor-"+tag, st.ID)
	}

	owner := newAccount(t, ctx, pool, "owner@example.com")
	owner.Role = domain.RoleOwner
	ws := owner.Workspace.ID
	other := newAccount(t, ctx, pool, "other@example.com")
	fill(ws, "a")
	fill(other.Workspace.ID, "b")
	// Its invoice posts an issue journal (#583) beside the test journal.
	otherLines := count(`SELECT count(*) FROM accounting_lines WHERE workspace_id = $1`, other.Workspace.ID)
	if otherLines < 2 {
		t.Fatalf("other business has %d journal lines", otherLines)
	}

	// Without the deletion flag, posted journals stay immutable.
	if _, err := pool.Exec(ctx, `DELETE FROM accounting_journals WHERE workspace_id = $1 AND posted`, ws); err == nil {
		t.Fatal("posted journals must stay immutable outside workspace deletion")
	}

	store := repository.NewWorkspaceDataStore(repos)
	renderer := render.NewRenderer(loadTemplates(t), false)
	do := func(acct domain.Account, method, path string, form url.Values) *httptest.ResponseRecorder {
		t.Helper()
		var body io.Reader
		if form != nil {
			body = strings.NewReader(form.Encode())
		}
		req := httptest.NewRequest(method, path, body)
		if form != nil {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		rec := httptest.NewRecorder()
		asAccount(acct, handlers.NewDataHandler(renderer, store, nil)).ServeHTTP(rec, req)
		return rec
	}

	// Export: a ZIP with every table, this business's records only, no SSN.
	rec := do(owner, http.MethodGet, "/data/export.zip", nil)
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "application/zip" {
		t.Fatalf("export: %d %s", rec.Code, rec.Body.String())
	}
	zr, err := zip.NewReader(bytes.NewReader(rec.Body.Bytes()), int64(rec.Body.Len()))
	if err != nil {
		t.Fatal(err)
	}
	all := ""
	files := zipFiles(t, rec.Body.Bytes())
	for _, content := range files {
		all += content
	}
	if len(zr.File) != len(files) {
		t.Errorf("duplicate file names in the export")
	}
	for _, n := range []string{"customers.csv", "products.csv", "orders.csv", "order_items.csv", "invoices.csv", "invoice_payments.csv", "staff.csv", "time_entries.csv", "tasks.csv", "task_issues.csv", "ratings.csv", "README.txt",
		"quote_requests.csv", "income_and_expenses.csv", "suppliers.csv", "purchase_orders.csv", "purchase_order_items.csv",
		"supplier_bills.csv", "stock_receipts.csv", "stock_movements.csv", "stock_counts.csv", "stock_count_lines.csv", "shifts.csv",
		"accounting_accounts.csv", "accounting_journals.csv", "accounting_lines.csv", "payroll_runs.csv", "payroll_lines.csv",
		"parked_sales.csv", "online_store.csv", "pickup_steps.csv", "product_packs.csv", "price_tiers.csv", "product_codes.csv",
		"product_families.csv", "improvement_plans.csv", "customer_consent.csv", "audit_history.csv", "business.csv", "team_members.csv"} {
		if _, ok := files[n]; !ok {
			t.Errorf("export missing %s", n)
		}
	}
	issues := files["task_issues.csv"]
	if !strings.HasPrefix(issues, "id,task_id,title,resolved\n") ||
		!strings.Contains(issues, ",Check register a,true\n") ||
		!strings.Contains(issues, ",Check window a,false\n") ||
		strings.Contains(issues, ",Check register b,") || strings.Contains(issues, ",Check window b,") {
		t.Errorf("task issues export must contain this business's issues with their resolution status: %q", issues)
	}
	// Records owners typed or customers sent, which a delete would destroy
	// (#1274): this business's only, without internal tokens.
	for file, want := range map[string]string{
		"quote_requests.csv": "quote-a@client.test", "income_and_expenses.csv": "Rent,Shop rent a,850.25",
		"suppliers.csv": "Supply house a", "purchase_orders.csv": "Weekly order a", "purchase_order_items.csv": ",12,345,0,0",
	} {
		if !strings.Contains(files[file], want) || strings.Count(files[file], "\n") != 2 {
			t.Errorf("%s must hold this business's one record %q: %q", file, want, files[file])
		}
	}
	// The records added in #1307, this business's only.
	for file, want := range map[string]string{
		"supplier_bills.csv": ",4140,", "shifts.csv": "Front counter a", "payroll_runs.csv": "640.00",
		"payroll_lines.csv": "Payline a", "accounting_journals.csv": "test-a", "accounting_accounts.csv": "Cash test",
		"accounting_lines.csv": ",2000,0", "staff.csv": "16.75", "audit_history.csv": "auditor-a",
		"team_members.csv": "owner@example.com",
	} {
		if !strings.Contains(files[file], want) {
			t.Errorf("%s must hold %q: %q", file, want, files[file])
		}
	}
	for _, theirs := range []string{"Front counter b", "Payline b", "test-b", "auditor-b", "other@example.com", "Supply house b"} {
		if strings.Contains(all, theirs) {
			t.Errorf("export holds another business's %q", theirs)
		}
	}
	if strings.Contains(all, "bill-key-for-order") || strings.Contains(all, "secretpay") {
		t.Error("export must not include one-time form keys")
	}
	if strings.Contains(all, "secret-form-token") || strings.Contains(all, "secret-request-key") {
		t.Error("export must not include internal tokens")
	}
	if !strings.Contains(all, "a@client.test") || strings.Contains(all, "b@client.test") {
		t.Error("export must hold this business's records and no other's")
	}
	if strings.Contains(all, "123-45-6789") || strings.Contains(all, "6789,") {
		t.Error("export must never include SSNs")
	}

	member := owner
	member.Role = domain.RoleMember
	admin := owner
	admin.Role = domain.RoleAdmin
	if rec := do(member, http.MethodGet, "/data/export.zip", nil); rec.Code != http.StatusForbidden {
		t.Errorf("member export: %d", rec.Code)
	}
	// An admin may see payroll, so gets it, but not the owner-only records.
	adminFiles := zipFiles(t, do(admin, http.MethodGet, "/data/export.zip", nil).Body.Bytes())
	if !strings.Contains(adminFiles["payroll_lines.csv"], "Payline a") {
		t.Error("an admin's export must hold payroll")
	}
	if _, ok := adminFiles["audit_history.csv"]; ok {
		t.Error("audit history is the owner's only")
	}
	// With no permission given, payroll, pay and owner-only records stay out.
	bare, err := repository.ExportWorkspace(ctx, repos, ws, export.Access{})
	if err != nil {
		t.Fatal(err)
	}
	for _, tb := range bare {
		switch tb.Name {
		case "payroll_runs", "payroll_lines", "audit_history":
			t.Errorf("%s exported without permission", tb.Name)
		case "staff":
			if h := strings.Join(tb.Header, ","); strings.Contains(h, "wage") || strings.Contains(h, "dependents") {
				t.Errorf("pay columns exported without permission: %s", h)
			}
		}
	}
	if rec := do(admin, http.MethodPost, "/data/delete", url.Values{"confirm": {owner.Workspace.Name}}); rec.Code != http.StatusForbidden {
		t.Errorf("admin delete: %d", rec.Code)
	}

	// Wrong name: nothing happens.
	if rec := do(owner, http.MethodPost, "/data/delete", url.Values{"confirm": {"nope"}}); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("wrong confirmation: %d", rec.Code)
	}
	// A running paid plan must be cancelled first.
	exec(`UPDATE subscriptions SET status = 'active' WHERE workspace_id = $1`, ws)
	if rec := do(owner, http.MethodPost, "/data/delete", url.Values{"confirm": {owner.Workspace.Name}}); rec.Code != http.StatusUnprocessableEntity ||
		!strings.Contains(rec.Body.String(), "Cancel the paid plan") {
		t.Errorf("active plan: %d", rec.Code)
	}
	if n := count(`SELECT count(*) FROM workspaces WHERE id = $1`, ws); n != 1 {
		t.Fatal("refused deletes must not remove anything")
	}
	exec(`UPDATE subscriptions SET status = 'canceled' WHERE workspace_id = $1`, ws)

	rec = do(owner, http.MethodPost, "/data/delete", url.Values{"confirm": {"  " + strings.ToUpper(owner.Workspace.Name) + " "}})
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/onboarding?deleted=1" {
		t.Fatalf("delete: %d %s", rec.Code, rec.Body.String())
	}
	for _, table := range []string{"customers", "products", "orders", "invoices", "invoice_payments", "staff", "tasks",
		"service_inquiries", "ledger_entries", "suppliers", "purchase_orders", "purchase_order_lines",
		"purchase_order_bills", "stock_receipts",
		"accounting_journals", "accounting_lines", "accounting_accounts", "subscriptions", "workspace_members"} {
		if n := count(`SELECT count(*) FROM `+table+` WHERE workspace_id = $1`, ws); n != 0 {
			t.Errorf("%s: %d rows left", table, n)
		}
	}
	for _, table := range []string{"service_inquiries", "purchase_orders", "purchase_order_lines", "purchase_order_bills", "stock_receipts"} {
		if n := count(`SELECT count(*) FROM `+table+` WHERE workspace_id = $1`, other.Workspace.ID); n != 1 {
			t.Errorf("%s: the other business has %d rows, want 1", table, n)
		}
	}
	if n := count(`SELECT count(*) FROM users WHERE email = 'owner@example.com'`); n != 1 {
		t.Error("the person's sign-in is kept")
	}
	if n := count(`SELECT count(*) FROM workspace_deletions WHERE workspace_id = $1 AND deleted_by = 'owner@example.com'`, ws); n != 1 {
		t.Error("deletion should be recorded")
	}
	ows := other.Workspace.ID
	if count(`SELECT count(*) FROM orders WHERE workspace_id = $1`, ows) != 1 || count(`SELECT count(*) FROM accounting_lines WHERE workspace_id = $1`, ows) != otherLines {
		t.Error("another business must be untouched")
	}
	if count(`SELECT count(*) FROM task_issues WHERE title IN ('Check register a', 'Check window a')`) != 0 ||
		count(`SELECT count(*) FROM task_issues i JOIN tasks t ON t.id = i.task_id WHERE t.workspace_id = $1`, ows) != 2 {
		t.Error("deletion must remove only this business's task issues")
	}
}

func TestBusinessTimeZoneSettingsPersistForTheOwnerWorkspace(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_workspace_timezone")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	repos := repository.New(pool)
	owner := newAccount(t, ctx, pool, "zone-owner@example.test")
	owner.Role = domain.RoleOwner
	neighbor := newAccount(t, ctx, pool, "zone-neighbor@example.test")
	member := owner
	member.Role = domain.RoleMember
	h := handlers.NewDataHandler(render.NewRenderer(loadTemplates(t), false), repository.NewWorkspaceDataStore(repos), time.UTC)
	save := func(acct domain.Account, zone string) int {
		form := url.Values{"time_zone": {zone}, "workspace_id": {itoa(neighbor.Workspace.ID)}}
		req := httptest.NewRequest(http.MethodPost, "/data/time-zone", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		res := httptest.NewRecorder()
		asAccount(acct, h).ServeHTTP(res, req)
		return res.Code
	}
	if got := save(member, "America/New_York"); got != http.StatusForbidden {
		t.Fatalf("member status: %d", got)
	}
	if got := save(owner, "Local"); got != http.StatusUnprocessableEntity {
		t.Fatalf("invalid zone status: %d", got)
	}
	if got := save(owner, "America/Los_Angeles"); got != http.StatusSeeOther {
		t.Fatalf("owner status: %d", got)
	}

	accounts := repository.NewAccountRepository(repos)
	checkSessionZone := func(acct domain.Account, want string) {
		t.Helper()
		hash := []byte(acct.User.Email)
		now := time.Now()
		if err := accounts.CreateSession(ctx, acct.User.ID, hash, now.Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
		loaded, err := accounts.AccountBySession(ctx, hash, now)
		if err != nil {
			t.Fatal(err)
		}
		if loaded.Workspace.ID != acct.Workspace.ID || loaded.Workspace.TimeZone != want {
			t.Fatalf("loaded workspace %+v, want zone %q", loaded.Workspace, want)
		}
	}
	checkSessionZone(owner, "America/Los_Angeles")
	checkSessionZone(neighbor, "")
}

// The order_items export carries the cost recorded on each sale line and the
// pack size, so quantity can be turned into stock units and cost of goods
// sold can be worked out. A line sold with no recorded cost exports an empty
// cost cell.
func TestExportOrderItemsIncludeRecordedCostAndPackSize(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_data_cost")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	repos := repository.New(pool)
	customers := services.NewCustomerService(repository.NewCustomerRepository(repos))
	products := services.NewProductService(repository.NewProductRepository(repos))
	orders := services.NewOrderService(repository.NewOrderRepository(repos), nil)

	owner := newAccount(t, ctx, pool, "cost-owner@example.com")
	owner.Role = domain.RoleOwner
	ws := owner.Workspace.ID
	c, err := customers.CreateCustomer(ctx, domain.Customer{WorkspaceID: ws, FirstName: "Carl", LastName: "Cost", Email: "cost@client.test"})
	if err != nil {
		t.Fatal(err)
	}
	withCost, err := products.CreateProduct(ctx, domain.Product{WorkspaceID: ws, SKU: "WITHCOST", Name: "With cost", Price: 10, StockQuantity: 10})
	if err != nil {
		t.Fatal(err)
	}
	noCost, err := products.CreateProduct(ctx, domain.Product{WorkspaceID: ws, SKU: "NOCOST", Name: "No cost", Price: 10, StockQuantity: 10})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE products SET cost = 4 WHERE id = $1`, withCost.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := orders.CreateOrder(ctx, domain.Order{WorkspaceID: ws, CustomerID: c.ID, Items: []domain.OrderItem{
		{ProductID: withCost.ID, Quantity: 2},
		{ProductID: noCost.ID, Quantity: 1},
	}}); err != nil {
		t.Fatal(err)
	}

	rec := httptest.NewRecorder()
	h := handlers.NewDataHandler(render.NewRenderer(loadTemplates(t), false), repository.NewWorkspaceDataStore(repos), nil)
	asAccount(owner, h).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/data/export.zip", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("export: %d %s", rec.Code, rec.Body.String())
	}
	zr, err := zip.NewReader(bytes.NewReader(rec.Body.Bytes()), int64(rec.Body.Len()))
	if err != nil {
		t.Fatal(err)
	}
	var records [][]string
	for _, f := range zr.File {
		if f.Name != "order_items.csv" {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		records, err = csv.NewReader(rc).ReadAll()
		rc.Close()
		if err != nil {
			t.Fatal(err)
		}
	}
	if len(records) != 3 {
		t.Fatalf("order_items.csv should have a header and two lines: %v", records)
	}
	col := map[string]int{}
	for i, name := range records[0] {
		col[name] = i
	}
	for _, name := range []string{"unit_cost_snapshot", "pack_units", "pack_id"} {
		if _, ok := col[name]; !ok {
			t.Fatalf("order_items.csv header lacks %s: %v", name, records[0])
		}
	}
	bySKU := map[string][]string{}
	for _, row := range records[1:] {
		bySKU[row[col["sku"]]] = row
	}
	if row := bySKU["WITHCOST"]; row == nil || row[col["unit_cost_snapshot"]] != "4.00" || row[col["pack_units"]] != "1" || row[col["pack_id"]] != "" {
		t.Errorf("line with a cost should carry cost 4.00, pack_units 1 and an empty pack_id: %v", row)
	}
	if row := bySKU["NOCOST"]; row == nil || row[col["unit_cost_snapshot"]] != "" || row[col["pack_units"]] != "1" {
		t.Errorf("line with no recorded cost should export an empty cost cell: %v", row)
	}
}

func zipFiles(t *testing.T, data []byte) map[string]string {
	t.Helper()
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]string{}
	for _, f := range zr.File {
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		b, err := io.ReadAll(rc)
		rc.Close()
		if err != nil {
			t.Fatal(err)
		}
		files[f.Name] = string(b)
	}
	return files
}

// Every table that holds a business's data, by workspace_id or through a
// parent row, is either in the export or listed as left out with a reason
// (#1307), so a new table forces the decision.
func TestEveryBusinessTableIsExportedOrOmitted(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_data_coverage")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	rows, err := pool.Query(ctx, `
		WITH RECURSIVE owned(oid) AS (
			SELECT c.oid FROM pg_class c WHERE c.relnamespace = current_schema()::regnamespace AND c.relkind IN ('r', 'p')
				AND (c.relname = 'workspaces' OR EXISTS (SELECT 1 FROM pg_attribute a
					WHERE a.attrelid = c.oid AND a.attname = 'workspace_id' AND NOT a.attisdropped))
			UNION
			SELECT f.conrelid FROM pg_constraint f JOIN owned ON f.confrelid = owned.oid WHERE f.contype = 'f'
		)
		SELECT c.relname FROM owned JOIN pg_class c ON c.oid = owned.oid ORDER BY 1`)
	if err != nil {
		t.Fatal(err)
	}
	tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	exported, omitted := repository.ExportCoverage()
	found := map[string]bool{}
	for _, table := range tables {
		found[table] = true
		_, out := omitted[table]
		switch {
		case !exported[table] && !out:
			t.Errorf("%s holds business data: add it to exportQueries, or to exportOmitted with the reason", table)
		case exported[table] && out:
			t.Errorf("%s is both exported and omitted", table)
		}
	}
	for table := range exported {
		if !found[table] {
			t.Errorf("exportQueries reads %s, which holds no business data", table)
		}
	}
	for table, reason := range omitted {
		if reason == "" {
			t.Errorf("exportOmitted entry %s has no reason", table)
		}
		// Only noted: an entry may arrive before the change that adds its
		// table (admin_removal_audit, #1120), and leaves nothing out.
		if !found[table] {
			t.Logf("exportOmitted lists %s, which is not in the schema", table)
		}
	}
}
