package main

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"aumkeeper/api/handlers"
	"aumkeeper/db"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
)

// TestRecordRoutesStayInTheirBusiness drives the real router over the
// routes that take a record's ID and that TestRoleMatrix does not cover.
//
//   - Business B's owner, using business A's IDs, reads nothing and changes
//     nothing: every row of A is compared before and after.
//   - A member of A does not get the owners-and-admins pages, and the costs
//     and wages planted below appear on no page a member can open.
//   - Each request is then repeated by A's own owner and must work, so a
//     refusal above is never just a wrong path or a bad form.
func TestRecordRoutesStayInTheirBusiness(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	t.Setenv("STORE_PIN_KEY", "test-store-pin-key-0123456789abcdef")
	t.Setenv("BASE_URL", "https://app.test")
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_route_isolation")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	accounts := repository.NewAccountRepository(repository.New(pool))
	owner := newAccount(t, ctx, pool, "owner@routes.test")
	other := newAccount(t, ctx, pool, "other@routes.test")
	ws := owner.Workspace.ID
	member, err := accounts.UpsertUser(ctx, "member@routes.test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO workspace_members (workspace_id, user_id, role) VALUES ($1, $2, 'member')`, ws, member.ID); err != nil {
		t.Fatal(err)
	}

	// add inserts one row and returns its ID.
	add := func(sql string, args ...any) string {
		t.Helper()
		var id int64
		if err := pool.QueryRow(ctx, sql+` RETURNING id`, args...).Scan(&id); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
		return strconv.FormatInt(id, 10)
	}
	run := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}

	// Business A's records. The odd amounts are looked for on a member's
	// pages: product cost 47.31, wage 83.19, order cost 46.77.
	customer := add(`INSERT INTO customers (workspace_id, first_name, last_name, email) VALUES ($1, 'Rosa', 'Routeson', 'rosa@client.test')`, ws)
	product := add(`INSERT INTO products (workspace_id, sku, name, price, cost, stock_quantity) VALUES ($1, 'RT1', 'Routed Rice', 90, 47.31, 20)`, ws)
	pack := add(`INSERT INTO product_packs (workspace_id, product_id, name, units, price) VALUES ($1, $2, 'Case', 12, 900)`, ws, product)
	order := add(`INSERT INTO orders (workspace_id, customer_id, number, order_date, subtotal, total, status) VALUES ($1, $2, 1, CURRENT_DATE, 90, 90, 'open')`, ws, customer)
	add(`INSERT INTO order_items (order_id, product_id, sku, name, quantity, unit_price, line_total, unit_cost_snapshot) VALUES ($1, $2, 'RT1', 'Routed Rice', 1, 90, 90, 47.31)`, order, product)
	staff := add(`INSERT INTO staff (workspace_id, first_name, last_name, job_role, email, status, wage, payment_frequency) VALUES ($1, 'Wes', 'Routeson', 'Clerk', 'wes@routes.test', 'active', 83.19, 'weekly')`, ws)
	shift := add(`INSERT INTO shifts (workspace_id, staff_id, starts_at, ends_at) VALUES ($1, $2, NOW() + INTERVAL '1 hour', NOW() + INTERVAL '5 hours')`, ws, staff)
	entry := add(`INSERT INTO time_entries (staff_id, clock_in, clock_out) VALUES ($1, NOW() - INTERVAL '9 hours', NOW() - INTERVAL '3 hours')`, staff)
	task := add(`INSERT INTO tasks (workspace_id, staff_id, title) VALUES ($1, $2, 'Routed task')`, ws, staff)
	issue := add(`INSERT INTO task_issues (task_id, title) VALUES ($1, 'Routed issue')`, task)
	media := add(`INSERT INTO task_media (workspace_id, task_id, kind, content_type, data, size) VALUES ($1, $2, 'photo', 'image/jpeg', 'x', 1)`, ws, task)
	checklist := add(`INSERT INTO checklists (workspace_id, name) VALUES ($1, 'Routed list')`, ws)
	item := add(`INSERT INTO checklist_items (checklist_id, title) VALUES ($1, 'Routed step')`, checklist)
	handoff := add(`INSERT INTO checklist_handoffs (workspace_id, item_id, day, checklist_name, item_title, note) VALUES ($1, $2, CURRENT_DATE, 'Routed list', 'Routed step', 'Routed note')`, ws, item)
	count := add(`INSERT INTO stock_counts (workspace_id, created_email) VALUES ($1, 'owner@routes.test')`, ws)
	run(`INSERT INTO stock_count_lines (count_id, product_id, expected, counted) VALUES ($1, $2, 20, 19)`, count, product)
	run(`INSERT INTO stock_count_areas (count_id, name) VALUES ($1, 'Routed room')`, count)
	check := add(`INSERT INTO pricing_checks (workspace_id, created_email, price_cents, unit_cost_cents, fixed_cents, units, plan_price_cents) VALUES ($1, 'owner@routes.test', 9000, 4731, 100, 10, 9000)`, ws)
	supplier := add(`INSERT INTO suppliers (workspace_id, name) VALUES ($1, 'Routed Supply')`, ws)
	po := add(`INSERT INTO purchase_orders (workspace_id, supplier_id, number, request_key) VALUES ($1, $2, 1, 'routes-request-key-0001')`, ws, supplier)
	add(`INSERT INTO purchase_order_lines (workspace_id, po_id, product_id, ordered_units, unit_cost_cents) VALUES ($1, $2, $3, 6, 4677)`, ws, po, product)
	supportCase := add(`INSERT INTO support_cases (workspace_id, customer_id, kind, subject) VALUES ($1, $2, 'complaint', 'Routed case')`, ws, customer)
	document := add(`INSERT INTO customer_documents (workspace_id, customer_id, kind, content_type, data, size) VALUES ($1, $2, 'other', 'application/pdf', 'x', 1)`, ws, customer)
	request := add(`INSERT INTO customer_document_requests (workspace_id, customer_id, token_hash, kinds, expires_at) VALUES ($1, $2, 'routes', '{other}', NOW() + INTERVAL '1 day')`, ws, customer)
	run(`INSERT INTO customer_photos (workspace_id, customer_id, data) VALUES ($1, $2, 'x')`, ws, customer)
	run(`INSERT INTO staff_photos (workspace_id, staff_id, data) VALUES ($1, $2, 'x')`, ws, staff)
	plan := add(`INSERT INTO improvement_plans (workspace_id, staff_id, notes) VALUES ($1, $2, 'Routed plan')`, ws, staff)
	resource := add(`INSERT INTO plan_resources (workspace_id, plan_id, kind, title, image) VALUES ($1, $2, 'photo', 'Routed photo', 'x')`, ws, plan)
	target := add(`INSERT INTO workspace_targets (workspace_id, measure, target_cents, period_start, period_end, created_by) VALUES ($1, 'sales', 100000, CURRENT_DATE, CURRENT_DATE + 20, $2)`, ws, owner.User.ID)
	device := add(`INSERT INTO store_devices (workspace_id, token_hash, name) VALUES ($1, 'routes', 'Routed till')`, ws)
	importFile := add(`INSERT INTO product_imports (workspace_id, file_name, status) VALUES ($1, 'Routed products.csv', 'done')`, ws)
	register := add(`INSERT INTO pos_imports (workspace_id, register, kind, file_name, first_day, last_day, through_day, by_day, sales_hash, fingerprint, row_count, skipped_count, net_cents, tax_cents, includes_tax, unsure, before_discounts, tax_unclear, created_email)
		VALUES ($1, 'Routed register', 'items', 'week.csv', CURRENT_DATE - 1, CURRENT_DATE - 1, CURRENT_DATE - 1, true, repeat('a', 64), repeat('b', 64), 1, 0, 9000, 0, false, false, false, false, 'owner@routes.test')`, ws)
	run(`INSERT INTO pos_import_facts (workspace_id, import_id, position, day, code, name, category, row_count, quantity_milli, net_cents, tax_cents) VALUES ($1, $2, 1, CURRENT_DATE - 1, 'RT1', 'Routed Rice', '', 1, 1000, 9000, 0)`, ws, register)
	run(`INSERT INTO pos_import_days (workspace_id, register_key, day, import_id) VALUES ($1, 'routed register', CURRENT_DATE - 1, $2)`, ws, register)
	invite := add(`INSERT INTO invitations (workspace_id, email, role, token_hash, expires_at) VALUES ($1, 'new@routes.test', 'member', 'routes', NOW() + INTERVAL '1 day')`, ws)

	app := secureHandler(buildRoutesWithMailer(render.NewRenderer(loadTemplates(t), false), pool, &captureMailer{}), false)
	signedIn := func(u domain.User) *browser {
		t.Helper()
		raw := sha256.Sum256([]byte(u.Email + "routes"))
		token := base64.RawURLEncoding.EncodeToString(raw[:])
		hash := sha256.Sum256([]byte(token))
		if err := accounts.CreateSession(ctx, u.ID, hash[:], time.Now().Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
		return &browser{t: t, app: app, cookies: map[string]string{handlers.SessionCookie: token}}
	}
	ownerB, memberB, otherB := signedIn(owner.User), signedIn(member), signedIn(other.User)

	// snapshot is a digest of every row that belongs to business A.
	rows, err := pool.Query(ctx, `SELECT c.table_name FROM information_schema.columns c JOIN information_schema.tables t USING (table_schema, table_name)
		WHERE c.table_schema = current_schema() AND c.column_name = 'workspace_id' AND t.table_type = 'BASE TABLE' AND c.table_name <> 'sessions' ORDER BY 1`)
	if err != nil {
		t.Fatal(err)
	}
	owned := map[string]string{
		"workspaces":        "id = $1",
		"order_items":       "order_id IN (SELECT id FROM orders WHERE workspace_id = $1)",
		"time_entries":      "staff_id IN (SELECT id FROM staff WHERE workspace_id = $1)",
		"task_issues":       "task_id IN (SELECT id FROM tasks WHERE workspace_id = $1)",
		"task_comments":     "task_id IN (SELECT id FROM tasks WHERE workspace_id = $1)",
		"checklist_items":   "checklist_id IN (SELECT id FROM checklists WHERE workspace_id = $1)",
		"checklist_ticks":   "item_id IN (SELECT i.id FROM checklist_items i JOIN checklists c ON c.id = i.checklist_id WHERE c.workspace_id = $1)",
		"stock_count_lines": "count_id IN (SELECT id FROM stock_counts WHERE workspace_id = $1)",
		"stock_count_areas": "count_id IN (SELECT id FROM stock_counts WHERE workspace_id = $1)",
	}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		owned[name] = "workspace_id = $1"
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	snapshot := func() map[string]string {
		t.Helper()
		out := map[string]string{}
		for table, where := range owned {
			var sum string
			if err := pool.QueryRow(ctx, `SELECT COALESCE(md5(string_agg(x::text, '|' ORDER BY x::text)), '') FROM (SELECT * FROM `+table+` WHERE `+where+`) x`, ws).Scan(&sum); err != nil {
				t.Fatalf("%s: %v", table, err)
			}
			out[table] = sum
		}
		return out
	}
	changed := func(before map[string]string) []string {
		t.Helper()
		var out []string
		for table, sum := range snapshot() {
			if before[table] != sum {
				out = append(out, table)
			}
		}
		return out
	}

	// Pages and files by ID. managers: owners and admins only.
	reads := []struct {
		path     string
		managers bool
	}{
		{"/customers/" + customer + "/edit", false},
		{"/customers/" + customer + "/photo", false},
		{"/customers/" + customer + "/documents", true},
		{"/customers/" + customer + "/documents/" + document, true},
		{"/orders/" + order + "/timeline", false},
		{"/performance/staff/" + staff, true},
		{"/performance/staff/" + staff + "/photo", false},
		{"/performance/resources/" + resource + "/image", false},
		{"/schedule/shifts/" + shift + "/edit", true},
		{"/timesheet/shifts/" + entry, true},
		{"/tasks/" + task + "/media/" + media, false},
		{"/tasks/" + task + "/edit", true},
		{"/products/counts/" + count, true},
		{"/products/import/" + importFile, true},
		{"/register-report/kept/" + register, true},
		{"/pricing-checks/" + check, true},
		{handlers.PurchasingPath + "/orders/" + po, true},
		{"/support/" + supportCase, false},
	}
	for _, r := range reads {
		if rec := ownerB.do(http.MethodGet, r.path, nil); rec.Code != http.StatusOK {
			t.Errorf("owner GET %s: %d %s, want 200", r.path, rec.Code, rec.Header().Get("Location"))
		}
		rec := otherB.do(http.MethodGet, r.path, nil)
		if rec.Code != http.StatusNotFound && rec.Code != http.StatusSeeOther {
			t.Errorf("other business GET %s: %d, want 404 or sent away", r.path, rec.Code)
		}
		if strings.Contains(rec.Body.String(), "Route") {
			t.Errorf("other business GET %s shows business A's record", r.path)
		}
		if rec := memberB.do(http.MethodGet, r.path, nil); r.managers == (rec.Code == http.StatusOK) {
			t.Errorf("member GET %s: %d, managers only: %v", r.path, rec.Code, r.managers)
		}
	}

	// Costs and wages are on no page a member can open.
	for _, path := range []string{"/dashboard", "/products", "/products/" + product, "/products/lookup?code=RT1", "/products/catalog", "/orders", "/orders/" + order + "/timeline",
		"/orders/" + order + "/receipt", "/orders/find?q=1", "/addorder", "/invoices", "/customers", "/customers/" + customer + "/edit", "/staffs", "/schedule", "/timesheet",
		"/timeclock", "/tasks", "/myday", "/performance", "/support", "/team", "/billing", "/notifications", "/data"} {
		body := memberB.page(path)
		for what, amount := range map[string]string{"product cost": "47.31", "purchase cost": "46.77", "wage": "83.19"} {
			if strings.Contains(body, amount) {
				t.Errorf("member GET %s shows the %s (%s)", path, what, amount)
			}
		}
	}

	// Changes by ID, in an order that A's owner can carry out afterwards.
	writes := []struct {
		path string
		form url.Values
	}{
		{"/customers/" + customer + "/edit", url.Values{"firstName": {"Rosa"}, "lastName": {"Changed"}, "status": {"active"}}},
		{"/customers/" + customer + "/documents/" + document + "/verify", url.Values{"verified": {"1"}}},
		{"/customers/" + customer + "/documents/" + document + "/delete", nil},
		{"/customers/" + customer + "/documents/requests/" + request + "/cancel", nil},
		{"/products/" + product + "/stock", url.Values{"reason": {"damaged"}, "quantity": {"1"}, "receiptKey": {"routes-stock-key-0001"}}},
		{"/products/" + product + "/tiers", url.Values{"tiers": {"10+ 80.00"}}},
		{"/products/" + product + "/age", url.Values{"minAge": {"21"}}},
		{"/products/" + product + "/packs/" + pack + "/delete", nil},
		{"/products/counts/" + count, url.Values{"action": {"discard"}}},
		{"/pricing-checks/" + check, url.Values{"action": {"verify"}, "note": {"Checked"}}},
		{"/orders/" + order + "/status", url.Values{"status": {"cancelled"}}},
		{"/staffs/" + staff + "/edit", url.Values{"firstName": {"Wes"}, "lastName": {"Changed"}, "role": {"Clerk"}, "email": {"wes@routes.test"}, "phoneNumber": {"555-123-4567"}, "status": {"active"}, "wage": {"83.19"}, "paymentFrequency": {"weekly"}}},
		{"/schedule/shifts/" + shift + "/delete", nil},
		{"/timesheet/shifts/" + entry, url.Values{"action": {"review"}, "version": {"1"}}},
		{"/tasks/" + task + "/issues", url.Values{"title": {"Another"}}},
		{"/tasks/" + task + "/issues/" + issue + "/status", url.Values{"status": {"resolved"}}},
		{"/tasks/" + task + "/issues/" + issue + "/delete", nil},
		{"/tasks/" + task + "/comments", url.Values{"body": {"Hello"}}},
		{"/tasks/" + task + "/media/" + media + "/delete", nil},
		{"/tasks/" + task + "/edit", url.Values{"title": {"Changed"}, "priority": {"high"}}},
		{"/tasks/bulk", url.Values{"id": {task}, "action": {"assign"}}},
		{"/tasks/" + task + "/action", url.Values{"action": {"start"}}},
		{"/tasks/" + task + "/delete", nil},
		{"/handoffs/" + handoff + "/resolve", nil},
		{"/checklists/tick", url.Values{"item": {item}, "done": {"1"}}},
		{"/checklists", url.Values{"id": {checklist}, "name": {"Changed"}, "items": {"Routed step"}}},
		{"/checklists/" + checklist + "/archive", nil},
		{"/performance/staff/" + staff + "/feedback", url.Values{"feedback": {"Changed"}}},
		{"/performance/plans/" + plan + "/close", url.Values{"outcome": {"Done"}}},
		{"/support/" + supportCase + "/notes", url.Values{"body": {"Changed"}}},
		{"/support/" + supportCase + "/resolve", url.Values{"resolution": {"Changed"}}},
		{"/targets/" + target + "/approve", nil},
		{handlers.PurchasingPath + "/orders/" + po, url.Values{"action": {"cancel"}, "token": {"routes-form-key-00001"}}},
		{handlers.PurchasingPath + "/suppliers/" + supplier + "/archive", nil},
		{"/store/pins/" + staff, url.Values{"pin": {"4831"}}},
		{"/store/devices/" + device + "/remove", nil},
		{"/register-report/kept/" + register + "/remove", nil},
		{"/team/revoke", url.Values{"id": {invite}}},
	}
	before := snapshot()
	for _, w := range writes {
		otherB.do(http.MethodPost, w.path, w.form)
		if diff := changed(before); len(diff) > 0 {
			t.Fatalf("other business POST %s changed business A's %v", w.path, diff)
		}
	}
	for _, w := range writes {
		before := snapshot()
		rec := ownerB.do(http.MethodPost, w.path, w.form)
		if len(changed(before)) == 0 {
			t.Errorf("owner POST %s changed nothing (%d %s): the refusal above proves nothing", w.path, rec.Code, rec.Header().Get("Location"))
		}
	}
}
