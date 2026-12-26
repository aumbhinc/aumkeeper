package main

import (
	"context"
	"errors"
	"fmt"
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
)

// The buying plan says what to order from the sales pace and each supplier's
// last price, and makes one draft order for each supplier (#1730).
func TestPurchasePlan(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_purchase_plan")
	ok := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	ok(db.Migrate(ctx, pool))
	mux := http.NewServeMux()
	handlers.NewPurchasePlanHandler(render.NewRenderer(loadTemplates(t), false), pool).Register(mux, func(h http.Handler) http.Handler { return h })

	owner, other := newAccount(t, ctx, pool, "owner@plan.test"), newAccount(t, ctx, pool, "other@plan.test")
	owner.Role, other.Role = domain.RoleOwner, domain.RoleOwner
	exec := func(sql string, args ...any) {
		t.Helper()
		_, err := pool.Exec(ctx, sql, args...)
		ok(err)
	}
	id := func(sql string, args ...any) (id int64) {
		t.Helper()
		ok(pool.QueryRow(ctx, sql, args...).Scan(&id))
		return id
	}
	supplier := func(acct domain.Account, name string) int64 {
		t.Helper()
		s, err := repository.CreateSupplier(ctx, pool, acct.Workspace.ID, repository.SupplierInput{Name: name, LeadTimeDays: 7}, acct.User)
		ok(err)
		return s.ID
	}
	product := func(acct domain.Account, name string) int64 {
		t.Helper()
		p := id(`INSERT INTO products (workspace_id, sku, name, price, cost, created_at) VALUES ($1, $2, $2, 3, 1, now() - interval '90 days') RETURNING id`, acct.Workspace.ID, name)
		return p
	}
	n := 0
	buy := func(acct domain.Account, from, product int64, count, pack int, cents int64, daysAgo int) {
		t.Helper()
		n++
		ws := acct.Workspace.ID
		o, err := repository.CreatePurchaseOrder(ctx, pool, ws, repository.PurchaseOrderInput{SupplierID: from, Key: fmt.Sprintf("plan-order-key-%04d", n),
			Lines: []repository.POLineInput{{ProductID: int(product), Units: count, PackUnits: pack, UnitCostCents: cents}}}, acct.User)
		ok(err)
		_, err = repository.ApprovePurchaseOrder(ctx, pool, ws, o.ID, acct.User)
		ok(err)
		_, err = repository.ReceivePurchaseOrder(ctx, pool, ws, o.ID, repository.POReceiveInput{Key: fmt.Sprintf("plan-receive-key-%04d", n),
			Lines: []repository.POReceiveLine{{LineID: o.Lines[0].ID, Units: count}}}, acct.User)
		ok(err)
		exec(`UPDATE stock_receipts SET created_at = now() - make_interval(days => $3) WHERE workspace_id = $1 AND po_line_id = $2`, ws, o.Lines[0].ID, daysAgo)
	}
	sell := func(acct domain.Account, product int64, units int) {
		t.Helper()
		n++
		c := id(`INSERT INTO customers (workspace_id, first_name, last_name) VALUES ($1, 'Ada', 'Lovelace') RETURNING id`, acct.Workspace.ID)
		o := id(`INSERT INTO orders (workspace_id, number, customer_id, order_date, status, subtotal, total) VALUES ($1, $2, $3, current_date - 10, 'fulfilled', $4 * 3, $4 * 3) RETURNING id`,
			acct.Workspace.ID, 9000+n, c, units)
		exec(`INSERT INTO order_items (order_id, product_id, sku, name, quantity, unit_price, line_total) VALUES ($1, $2, 'x', 'x', $3, 3, $3 * 3)`, o, product, units)
		exec(`UPDATE products SET stock_quantity = stock_quantity - $2 WHERE id = $1`, product, units)
	}

	hill, gulf := supplier(owner, "Hill Beverage"), supplier(owner, "Gulf Supply")
	theirs := supplier(other, "Their Supplier")
	cola, water, gum, plenty := product(owner, "Cola"), product(owner, "Water"), product(owner, "Gum"), product(owner, "Plenty")
	tea := product(other, "Their tea")
	buy(owner, gulf, cola, 20, 1, 95, 30)
	buy(owner, hill, cola, 4, 12, 1200, 20)
	buy(owner, hill, water, 60, 1, 50, 20)
	buy(other, theirs, tea, 60, 1, 50, 20)
	exec(`UPDATE products SET stock_quantity = 58 WHERE id = $1`, gum)
	exec(`UPDATE products SET stock_quantity = 900 WHERE id = $1`, plenty)
	for _, p := range []int64{cola, water, gum, plenty} {
		sell(owner, p, 56) // 2 a day
	}
	sell(other, tea, 56)
	// Ten newer deliveries don't hide what another supplier charged.
	cheap := supplier(other, "Old Cheap")
	buy(other, cheap, tea, 1, 1, 25, 40)
	for range 10 {
		buy(other, theirs, tea, 1, 1, 50, 5)
	}
	exec(`UPDATE products SET stock_quantity = 4 WHERE id = $1`, tea)

	call := func(acct domain.Account, method string, form url.Values) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, "/purchasing/plan", strings.NewReader(form.Encode()))
		if method == http.MethodPost {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		rec := httptest.NewRecorder()
		asAccount(acct, mux).ServeHTTP(rec, req)
		return rec
	}
	has := func(what, page string, wants ...string) {
		t.Helper()
		for _, w := range wants {
			if !strings.Contains(page, w) {
				t.Errorf("%s: missing %q", what, w)
			}
		}
	}
	orders := func() int64 {
		t.Helper()
		return id(`SELECT COUNT(*) FROM purchase_orders WHERE workspace_id = $1 AND status = 'draft'`, owner.Workspace.ID)
	}

	rec := call(owner, http.MethodGet, nil)
	page := rec.Body.String()
	if rec.Code != http.StatusOK {
		t.Fatalf("plan: %d %s", rec.Code, page)
	}
	has("the plan", page,
		"Sells about 14.0 a week. 12 left, about 6 days. Delivery takes 7 days.",
		"Gulf Supply: $0.95 a unit, ", "(lowest)", "Hill Beverage: $1.00 a unit, by the case of 12, ",
		"30 units for $28.50", "38 units for $19.00", "40 units for $40.00",
		"Supplier for products without one", "Gulf Supply · 1 product", "Hill Beverage · 1 product", "$47.50",
		"1 ticked with no supplier yet, so not in these figures.", `aria-label="Units of Cola"`)
	if again, draft := strings.Index(page, `value="costs"`), strings.Index(page, `value="draft"`); again < 0 || draft < again {
		t.Error("Enter in a field presses the first button, which must not make orders")
	}
	has("the other business's plan", call(other, http.MethodGet, nil).Body.String(), "Old Cheap: $0.25 a unit", "Their Supplier: $0.50 a unit")
	for _, not := range []string{"Their", "Old Cheap", "Plenty"} {
		if strings.Contains(page, not) {
			t.Errorf("the plan shows %q", not)
		}
	}

	str := func(id int64) string { return fmt.Sprint(id) }
	form := func(kv ...string) url.Values {
		v := url.Values{"token": {"plan-token-1234567890"}, "action": {"draft"}, "supplier": {str(gulf)},
			"pick":               {str(cola), str(water), str(gum)},
			"units-" + str(cola): {"30"}, "supplier-" + str(cola): {str(hill)}, "shown-" + str(cola): {str(hill)}, "seen-" + str(cola): {"12"},
			"units-" + str(water): {"38"}, "supplier-" + str(water): {str(hill)}, "shown-" + str(water): {str(hill)}, "seen-" + str(water): {"4"},
			"units-" + str(gum): {"40"}, "supplier-" + str(gum): {""}, "shown-" + str(gum): {str(gulf)}, "seen-" + str(gum): {"2"}}
		for i := 0; i < len(kv); i += 2 {
			v.Set(kv[i], kv[i+1])
		}
		return v
	}
	none := form()
	none.Del("pick")
	extra := form()
	extra.Add("pick", str(tea))
	extra.Set("units-"+str(tea), "10")
	extra.Set("seen-"+str(tea), "0")
	for _, c := range []struct {
		name string
		form url.Values
		code int
		want string
	}{
		{"working out the costs", form("action", "costs"), http.StatusOK, "3 cases of 12 (36 units) for $36.00"},
		{"no units", form("units-"+str(cola), "0"), http.StatusUnprocessableEntity, "Enter a whole number of units"},
		{"a decimal comma", form("units-"+str(cola), "1,5"), http.StatusUnprocessableEntity, "Enter a whole number of units"},
		{"another supplier than the prices shown", form("shown-"+str(cola), str(gulf)), http.StatusOK, "You chose another supplier"},
		{"part of a unit", form("units-"+str(cola), "1.5"), http.StatusUnprocessableEntity, "Enter a whole number of units"},
		{"too many units", form("units-"+str(cola), "1000001"), http.StatusUnprocessableEntity, "Enter a whole number of units"},
		{"no supplier", form("supplier", ""), http.StatusUnprocessableEntity, "Choose a supplier."},
		{"another business's supplier", form("supplier", str(theirs)), http.StatusUnprocessableEntity, "Choose a supplier."},
		{"a supplier that is gone", form("supplier-"+str(cola), str(theirs)), http.StatusUnprocessableEntity, "can&#39;t be ordered from any more"},
		{"ordered since, and the supplier is gone", form("seen-"+str(cola), "2", "supplier-"+str(cola), str(theirs)), http.StatusConflict, `<option value="gone" selected>`},
		{"a supplier that was gone before", form("supplier-"+str(cola), "gone"), http.StatusUnprocessableEntity, "can&#39;t be ordered from any more"},
		{"nothing ticked", none, http.StatusUnprocessableEntity, "Tick at least one product"},
		{"ordered since", form("seen-"+str(cola), "2", "units-"+str(cola), "500"), http.StatusConflict, `aria-label="Units of Cola" value="30"`},
		{"another business's product", extra, http.StatusConflict, "1 product you ticked no longer needs ordering"},
	} {
		rec := call(owner, http.MethodPost, c.form)
		if rec.Code != c.code {
			t.Errorf("%s: %d, want %d", c.name, rec.Code, c.code)
		}
		has(c.name, rec.Body.String(), c.want)
	}
	if rec := call(other, http.MethodPost, form()); rec.Code != http.StatusConflict {
		t.Errorf("this form from another business: %d", rec.Code)
	}
	// Orders are saved together: the first is not kept when the second fails.
	line := func(p int64) []repository.POLineInput {
		return []repository.POLineInput{{ProductID: int(p), Units: 1, PackUnits: 1, UnitCostCents: 100}}
	}
	if _, _, err := repository.CreatePlannedOrders(ctx, pool, owner.Workspace.ID, "plan-together-key-1", []repository.PurchaseOrderInput{
		{SupplierID: hill, Lines: line(cola)}, {SupplierID: gulf, Lines: line(tea)}}, map[int]int64{int(cola): 100}, owner.User); !errors.Is(err, repository.ErrPOProduct) {
		t.Errorf("another business's product in the second order: %v", err)
	}
	if got := orders(); got != 0 {
		t.Fatalf("%d drafts after refusals", got)
	}

	// Only owners and admins, by the role in the database.
	member, gone := newAccount(t, ctx, pool, "member@plan.test"), newAccount(t, ctx, pool, "gone@plan.test")
	exec(`INSERT INTO workspace_members (workspace_id, user_id, role) VALUES ($1, $2, 'member')`, owner.Workspace.ID, member.User.ID)
	member.Workspace, member.Role = owner.Workspace, domain.RoleMember
	stale := member
	stale.Role = domain.RoleOwner
	gone.Workspace, gone.Role = owner.Workspace, domain.RoleOwner
	accountant := member
	accountant.Role = domain.RoleAccountant
	store := owner
	store.StoreStaffID = 1
	for name, acct := range map[string]domain.Account{"a member": member, "a member who was an owner": stale, "an accountant": accountant, "a removed owner": gone, "a store login": store} {
		for _, method := range []string{http.MethodGet, http.MethodPost} {
			if rec := call(acct, method, form()); rec.Code != http.StatusForbidden {
				t.Errorf("%s: %s is %d, want 403", name, method, rec.Code)
			}
		}
	}

	// A supplier that takes longer needs a larger order, and the page says so.
	exec(`UPDATE suppliers SET lead_time_days = 21 WHERE id = $1`, hill)
	has("a slower supplier", call(owner, http.MethodPost, form("action", "costs")).Body.String(), "Delivery takes 21 days.", "With this delivery time you need 58 units.")
	exec(`UPDATE suppliers SET lead_time_days = 7 WHERE id = $1`, hill)

	// Two managers send the same plan at the same moment: one of them orders.
	soda := product(other, "Soda")
	buy(other, theirs, soda, 60, 1, 50, 20)
	sell(other, soda, 56)
	var mu sync.Mutex
	codes := map[int]int{}
	var both sync.WaitGroup
	for i := range 6 {
		both.Go(func() {
			rec := call(other, http.MethodPost, url.Values{"token": {fmt.Sprintf("two-managers-key-%d", i)}, "action": {"draft"}, "pick": {str(soda)},
				"units-" + str(soda): {"38"}, "supplier-" + str(soda): {str(theirs)}, "shown-" + str(soda): {str(theirs)}, "seen-" + str(soda): {"4"}})
			mu.Lock()
			defer mu.Unlock()
			codes[rec.Code]++
		})
	}
	both.Wait()
	if codes[http.StatusSeeOther] != 1 || codes[http.StatusConflict] != 5 {
		t.Errorf("six managers at once: %v", codes)
	}
	if got := id(`SELECT SUM(ordered_units) FROM purchase_order_lines l JOIN purchase_orders o ON o.id = l.po_id WHERE o.status = 'draft' AND l.product_id = $1`, soda); got != 38 {
		t.Errorf("%d units of soda in drafts, want 38", got)
	}

	// Stock that came in without an order counts too.
	exec(`UPDATE products SET stock_quantity = stock_quantity + 20 WHERE id = $1`, water)
	if rec := call(owner, http.MethodPost, form()); rec.Code != http.StatusConflict {
		t.Errorf("after 20 more water came in: %d", rec.Code)
	}
	exec(`UPDATE products SET stock_quantity = stock_quantity - 20 WHERE id = $1`, water)

	// A refund or a count locks products in id order, and so do these orders,
	// whatever order they are in: neither stops the other.
	tx, err := pool.Begin(ctx)
	ok(err)
	defer tx.Rollback(ctx)
	_, err = tx.Exec(ctx, `SELECT 1 FROM products WHERE id = $1 FOR UPDATE`, cola)
	ok(err)
	planned := make(chan error, 1)
	go func() {
		_, _, err := repository.CreatePlannedOrders(ctx, pool, owner.Workspace.ID, "plan-lock-order-key", []repository.PurchaseOrderInput{
			{SupplierID: hill, Lines: line(water)}, {SupplierID: gulf, Lines: line(cola)}}, map[int]int64{int(cola): 100, int(water): 100}, owner.User)
		planned <- err
	}()
	for waiting, until := int64(0), time.Now().Add(20*time.Second); waiting == 0; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(until) {
			t.Fatal("the orders don't wait for the locked product")
		}
		waiting = id(`SELECT COUNT(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock' AND query LIKE '%FOR KEY SHARE%'`)
	}
	_, err = tx.Exec(ctx, `SELECT 1 FROM products WHERE id = $1 FOR UPDATE NOWAIT`, water)
	ok(err)
	ok(tx.Commit(ctx))
	ok(<-planned)
	exec(`UPDATE purchase_orders SET status = 'cancelled' WHERE workspace_id = $1 AND status = 'draft'`, owner.Workspace.ID)

	// An admin can use it as the owner does.
	admin := newAccount(t, ctx, pool, "admin@plan.test")
	exec(`INSERT INTO workspace_members (workspace_id, user_id, role) VALUES ($1, $2, 'admin')`, owner.Workspace.ID, admin.User.ID)
	admin.Workspace, admin.Role = owner.Workspace, domain.RoleAdmin
	if rec := call(admin, http.MethodPost, form("action", "costs")); rec.Code != http.StatusOK {
		t.Errorf("an admin: %d", rec.Code)
	}

	// The same form sent four times makes one draft for each supplier.
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			if rec := call(owner, http.MethodPost, form()); rec.Code != http.StatusSeeOther {
				t.Errorf("making the orders: %d %s", rec.Code, rec.Body)
			}
		})
	}
	wg.Wait()
	if got := orders(); got != 2 {
		t.Fatalf("%d drafts, want 2", got)
	}
	for from, want := range map[int64]int64{hill: 3600 + 1900, gulf: 4000} {
		if got := id(`SELECT SUM(l.ordered_units * l.unit_cost_cents)::bigint FROM purchase_order_lines l JOIN purchase_orders o ON o.id = l.po_id
			WHERE o.supplier_id = $1 AND o.status = 'draft'`, from); got != want {
			t.Errorf("supplier %d: %d cents, want %d", from, got, want)
		}
	}
	// Going back, changing it and sending it again says so, and orders nothing.
	if rec := call(owner, http.MethodPost, form("units-"+str(cola), "500")); rec.Header().Get("Location") != "/purchasing?done=plannedDup" || orders() != 2 {
		t.Errorf("a used form: %d to %q, %d drafts", rec.Code, rec.Header().Get("Location"), orders())
	}
	has("the plan afterwards", call(owner, http.MethodGet, nil).Body.String(), "Nothing more needs ordering now", "3 products are running low, but enough of them is in orders you haven't sent")
}
