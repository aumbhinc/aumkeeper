package main

import (
	"context"
	"fmt"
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

// An order whose invoice was voided before it was fulfilled can't have a
// second one, so Mark fulfilled refuses it and says why and what to do,
// instead of confirming a sale on the voided invoice that the books lack
// (#1662 review). Retries change nothing. Cancelling it and placing a new
// order then fulfils with a live invoice, and the page names that one; a
// fulfilled order whose invoice is voided later is never said to have its
// sale on it.
func TestFulfilAfterVoidedInvoiceIsRefused(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_fulfil_voided_invoice")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	owner := newAccount(t, ctx, pool, "fulfil-voided@example.test")
	owner.Role = domain.RoleOwner
	ws := owner.Workspace.ID

	repos := repository.New(pool)
	customers := services.NewCustomerService(repository.NewCustomerRepository(repos))
	products := services.NewProductService(repository.NewProductRepository(repos))
	orders := services.NewOrderService(repository.NewOrderRepository(repos), time.UTC)
	invoices := services.NewInvoiceService(repository.NewInvoiceRepository(repos), nil)
	renderer := render.NewRenderer(loadTemplates(t), false)
	oh := asAccount(owner, handlers.NewOrdersHandler(renderer, orders, customers, products, time.UTC))
	ih := asAccount(owner, handlers.NewInvoicesHandler(renderer, invoices))

	do := func(h http.Handler, method, path string, form url.Values) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(form.Encode()))
		if method == http.MethodPost {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	redirect := func(step string, rec *httptest.ResponseRecorder, want string) string {
		t.Helper()
		loc := rec.Header().Get("Location")
		if rec.Code != http.StatusSeeOther || loc != want {
			t.Fatalf("%s: %d to %q, want 303 to %q: %s", step, rec.Code, loc, want, rec.Body.String())
		}
		return loc
	}
	page := func(step, path string) string {
		t.Helper()
		rec := do(oh, http.MethodGet, path, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: %d", step, rec.Code)
		}
		return rec.Body.String()
	}
	// The business's books, stock and orders, to compare before and after.
	state := func() string {
		t.Helper()
		var s string
		if err := pool.QueryRow(ctx, `SELECT
			(SELECT COUNT(*) FROM accounting_journals WHERE workspace_id = $1)::text || '|' ||
			COALESCE((SELECT string_agg(account_id::text || ':' || debit_cents || ':' || credit_cents, ',' ORDER BY id)
			          FROM accounting_lines WHERE workspace_id = $1), '') || '|' ||
			(SELECT string_agg(id::text || ':' || status || ':' || amount::text, ',' ORDER BY id) FROM invoices WHERE workspace_id = $1) || '|' ||
			(SELECT string_agg(id::text || ':' || status, ',' ORDER BY id) FROM orders WHERE workspace_id = $1) || '|' ||
			(SELECT string_agg(id::text || ':' || stock_quantity, ',' ORDER BY id) FROM products WHERE workspace_id = $1)`, ws).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}

	buyer, err := customers.CreateCustomer(ctx, domain.Customer{WorkspaceID: ws, FirstName: "Vera", LastName: "Void", Email: "vera@void.test"})
	if err != nil {
		t.Fatal(err)
	}
	tea, err := products.CreateProduct(ctx, domain.Product{WorkspaceID: ws, SKU: "TEA", Name: "Tea", Price: 10, Cost: 4, StockQuantity: 10})
	if err != nil {
		t.Fatal(err)
	}
	payLater := func() domain.Order {
		t.Helper()
		o, err := orders.CreateOrder(ctx, domain.Order{WorkspaceID: ws, CustomerID: buyer.ID, Items: []domain.OrderItem{{ProductID: tea.ID, Quantity: 1}}})
		if err != nil {
			t.Fatal(err)
		}
		return o
	}
	void := func(invoiceID int) {
		t.Helper()
		redirect("void invoice", do(ih, http.MethodPost, fmt.Sprintf("/invoices/%d/status", invoiceID), url.Values{"status": {"void"}}),
			fmt.Sprintf("/invoices?id=%d&done=void", invoiceID))
	}

	// Invoiced, then the invoice voided, before the goods go.
	first := payLater()
	firstInv, err := invoices.CreateInvoice(ctx, ws, first.ID)
	if err != nil {
		t.Fatal(err)
	}
	void(firstInv.ID)
	before := state()
	status := fmt.Sprintf("/orders/%d/status", first.ID)
	for try := 1; try <= 3; try++ {
		loc := redirect(fmt.Sprintf("fulfil try %d", try), do(oh, http.MethodPost, status, url.Values{"status": {"fulfilled"}}),
			fmt.Sprintf("/orders?id=%d&error=voided", first.ID))
		body := page("refused fulfil", loc)
		if !strings.Contains(body, "invoice was voided, and an order can&#39;t have a second invoice, so it was not marked fulfilled") ||
			!strings.Contains(body, "Nothing changed.") || !strings.Contains(body, "cancel this order and place a new one") {
			t.Fatalf("try %d: the refusal should say the invoice was voided and what to do", try)
		}
		if strings.Contains(body, "was marked fulfilled") || strings.Contains(body, "Its sale is on") {
			t.Fatalf("try %d: a refused fulfil should confirm no sale", try)
		}
		if got := state(); got != before {
			t.Fatalf("try %d changed the books, stock or orders:\n%s\nwant\n%s", try, got, before)
		}
	}

	// The way out the page gives: cancel it (its stock comes back) and
	// place a new order, whose fulfilment issues a live invoice.
	redirect("cancel", do(oh, http.MethodPost, status, url.Values{"status": {"cancelled"}}),
		fmt.Sprintf("/orders?id=%d&done=cancelled", first.ID))
	second := payLater()
	loc := redirect("fulfil new order", do(oh, http.MethodPost, fmt.Sprintf("/orders/%d/status", second.ID), url.Values{"status": {"fulfilled"}}),
		fmt.Sprintf("/orders?id=%d&done=fulfilled", second.ID))
	var live domain.Invoice
	if err := pool.QueryRow(ctx, `SELECT id, number FROM invoices WHERE order_id = $1 AND status <> 'void'`, second.ID).Scan(&live.ID, &live.Number); err != nil {
		t.Fatalf("fulfilling the new order issued no invoice: %v", err)
	}
	if body := page("fulfilled new order", loc); !strings.Contains(body, "was marked fulfilled. Its sale is on "+live.Code()+".") ||
		strings.Contains(body, "Its sale is on "+domain.Invoice{Number: firstInv.Number}.Code()+".") {
		t.Fatalf("the notice should name the live invoice %s only", live.Code())
	}

	// Its invoice voided afterwards: the notice no longer points at it.
	void(live.ID)
	if body := page("fulfilled, invoice voided later", loc); strings.Contains(body, "Its sale is on") || !strings.Contains(body, "was marked fulfilled.") {
		t.Fatal("a voided invoice should never be named as where the sale is")
	}
}
