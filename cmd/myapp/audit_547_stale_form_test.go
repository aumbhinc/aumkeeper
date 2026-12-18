package main

import (
	"context"
	"net/http"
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

// Workflow audit #547, criterion 2: a form rendered for business A and
// posted after the browser's session has moved to business B.
//
// Main has no business switcher and one login has one business (#707), so
// "moving" is what exists today: the same browser, with its cookie replaced
// by another account's session. Every form that names a record (customer,
// product, ledger entry, invoice) carries A's ids, so B's session must
// refuse it and neither business may change. The control at the end posts
// the same payloads with A's own session, to show the payloads are valid
// and the refusals above are about the tenant, not a bad form.
//
// Not covered, and recorded in docs/audits/547-session-tenant-trace.md:
// a blank create form (new customer, new expense) carries no id, so it
// saves into whichever business the session has at submit time. See the
// "[Gap from #547]" issue linked there. All records are synthetic.
func TestAudit547StaleFormAfterSessionMoves(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_audit547_stale")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	repos := repository.New(pool)
	accounts := repository.NewAccountRepository(repos)
	a := newAccount(t, ctx, pool, "audit547-a@example.test")
	b := newAccount(t, ctx, pool, "audit547-b@example.test")
	wsA, wsB := a.Workspace.ID, b.Workspace.ID

	customers := services.NewCustomerService(repository.NewCustomerRepository(repos))
	products := services.NewProductService(repository.NewProductRepository(repos))
	orders := services.NewOrderService(repository.NewOrderRepository(repos), nil)
	invoices := services.NewInvoiceService(repository.NewInvoiceRepository(repos), nil)
	custA, err := customers.CreateCustomer(ctx, domain.Customer{WorkspaceID: wsA, FirstName: "Alpha", LastName: "Original", Status: domain.CustomerActive})
	if err != nil {
		t.Fatal(err)
	}
	prodA, err := products.CreateProduct(ctx, domain.Product{WorkspaceID: wsA, SKU: "ALPHA", Name: "Alpha Tea", Price: 10, Cost: 4, StockQuantity: 10})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := customers.CreateCustomer(ctx, domain.Customer{WorkspaceID: wsB, FirstName: "Bravo", LastName: "Original", Status: domain.CustomerActive}); err != nil {
		t.Fatal(err)
	}
	if _, err := products.CreateProduct(ctx, domain.Product{WorkspaceID: wsB, SKU: "BRAVO", Name: "Bravo Tea", Price: 3, StockQuantity: 7}); err != nil {
		t.Fatal(err)
	}
	orderA, err := orders.CreateOrder(ctx, domain.Order{WorkspaceID: wsA, CustomerID: custA.ID, Items: []domain.OrderItem{{ProductID: prodA.ID, Quantity: 1}}})
	if err != nil {
		t.Fatal(err)
	}
	invA, err := invoices.CreateInvoice(ctx, wsA, orderA.ID)
	if err != nil {
		t.Fatal(err)
	}
	var ledgerA int
	if err := pool.QueryRow(ctx, `INSERT INTO ledger_entries (workspace_id, entry_date, kind, category, description, amount) VALUES ($1, CURRENT_DATE, 'expense', 'Rent', 'Alpha rent', 50) RETURNING id`, wsA).Scan(&ledgerA); err != nil {
		t.Fatal(err)
	}

	token := func(u domain.User, n string) string {
		t.Helper()
		tok := strings.Repeat("s", 42) + n
		if err := accounts.CreateSession(ctx, u.ID, scheduleTokenHash(tok), time.Now().Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
		return tok
	}
	tokenA, tokenB := token(a.User, "A"), token(b.User, "B")
	app := secureHandler(buildRoutes(render.NewRenderer(loadTemplates(t), false), pool), false)
	jar := &browser{t: t, app: app, cookies: map[string]string{handlers.SessionCookie: tokenA}}

	now := time.Now().UTC()
	ledgerPath := "/ledger?from=" + now.AddDate(0, 0, -2).Format(time.DateOnly) + "&to=" + now.AddDate(0, 0, 2).Format(time.DateOnly)

	// Business A's forms, rendered while the browser is signed in as A.
	for path, want := range map[string]string{
		"/customers/" + itoa(custA.ID) + "/edit": "Alpha",
		"/products/" + itoa(prodA.ID):            `action="/products/` + itoa(prodA.ID) + `/stock"`,
		// Explicit range around today: the entry is dated with the
		// database's UTC CURRENT_DATE, while /ledger defaults to month to
		// date in store time, which hides it each evening and on the 1st.
		ledgerPath: `action="/ledger/` + itoa(ledgerA) + `/delete"`,
	} {
		if body := jar.page(path); !strings.Contains(body, want) {
			t.Fatalf("A's form %s does not carry %q", path, want)
		}
	}

	// The browser's session moves to business B. A's forms are still open.
	jar.cookies[handlers.SessionCookie] = tokenB

	type snapshot struct{ customers, names, stock, orders, ledger, payments int }
	take := func(ws int) (s snapshot) {
		t.Helper()
		if err := pool.QueryRow(ctx, `SELECT
			(SELECT count(*) FROM customers WHERE workspace_id = $1),
			(SELECT count(*) FROM customers WHERE workspace_id = $1 AND (first_name ILIKE 'Edited%' OR last_name = 'ByStaleForm')),
			(SELECT COALESCE(sum(stock_quantity), 0) FROM products WHERE workspace_id = $1),
			(SELECT count(*) FROM orders WHERE workspace_id = $1),
			(SELECT count(*) FROM ledger_entries WHERE workspace_id = $1),
			(SELECT count(*) FROM invoice_payments WHERE workspace_id = $1)`, ws).Scan(&s.customers, &s.names, &s.stock, &s.orders, &s.ledger, &s.payments); err != nil {
			t.Fatal(err)
		}
		return s
	}
	beforeA, beforeB := take(wsA), take(wsB)

	customerEdit := url.Values{"firstName": {"Edited"}, "lastName": {"ByStaleForm"}, "status": {domain.CustomerActive}}
	stockCut := url.Values{"reason": {domain.StockCounted}, "quantity": {"3"}}
	payment := url.Values{"amount": {"1.00"}, "method": {"cash"}, "requestKey": {"audit-547-stale-payment"}}
	order := url.Values{"customer": {itoa(custA.ID)}, "orderDate": {"2026-12-06"}, "product": {itoa(prodA.ID), ""}, "quantity": {"2", ""}}
	posts := []struct {
		name, path string
		form       url.Values
	}{
		{"edit A's customer", "/customers/" + itoa(custA.ID) + "/edit", customerEdit},
		{"delete A's customer", "/customers/" + itoa(custA.ID) + "/delete", nil},
		{"change A's stock", "/products/" + itoa(prodA.ID) + "/stock", stockCut},
		{"delete A's ledger entry", "/ledger/" + itoa(ledgerA) + "/delete", nil},
		{"pay A's invoice", "/invoices/" + itoa(invA.ID) + "/payments", payment},
		{"sell A's product to A's customer", "/addorder", order},
	}
	for _, p := range posts {
		rec := jar.do(http.MethodPost, p.path, p.form)
		if rec.Code == http.StatusOK && strings.Contains(rec.Body.String(), "Alpha") {
			t.Errorf("%s: the response shows business A's record to business B's session", p.name)
		}
	}
	if got := take(wsA); got != beforeA {
		t.Errorf("business A changed by a stale form posted from B's session: before %+v, after %+v", beforeA, got)
	}
	if got := take(wsB); got != beforeB {
		t.Errorf("business B took A's ids from a stale form: before %+v, after %+v", beforeB, got)
	}
	if body := jar.page("/customers"); strings.Contains(body, "Alpha") {
		t.Error("B's customer list shows A's customer")
	}

	// Control: the same payloads, with A's own session, are valid and land.
	jar.cookies[handlers.SessionCookie] = tokenA
	for _, p := range posts[:5] {
		if p.name == "delete A's customer" {
			continue // the customer has an order, so it can't be deleted by anyone
		}
		if rec := jar.do(http.MethodPost, p.path, p.form); rec.Code != http.StatusSeeOther {
			t.Errorf("control, %s with A's own session: got %d", p.name, rec.Code)
		}
	}
	after := take(wsA)
	if after.names != 1 || after.stock == beforeA.stock || after.ledger != beforeA.ledger-1 || after.payments != beforeA.payments+1 {
		t.Errorf("control: A's own session should have applied the edit, stock cut, ledger delete and payment: before %+v, after %+v", beforeA, after)
	}
}
