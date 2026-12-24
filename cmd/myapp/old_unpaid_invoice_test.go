package main

import (
	"context"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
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

// Every counter sale makes an invoice, so a busy shop issues 200 in days.
// An unpaid invoice older than that must stay on the Invoices page, in its
// totals and in reminders, and take its payment; any old invoice must open
// from a link and print (#1485).
func TestOldUnpaidInvoiceStaysCollectable(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_old_unpaid_invoice")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	owner := newAccount(t, ctx, pool, "old-invoice-owner@example.test")
	owner.Role = domain.RoleOwner
	ws := owner.Workspace.ID
	stranger := newAccount(t, ctx, pool, "old-invoice-stranger@example.test")
	stranger.Role = domain.RoleOwner

	repos := repository.New(pool)
	orders := services.NewOrderService(repository.NewOrderRepository(repos), nil)
	invoices := services.NewInvoiceService(repository.NewInvoiceRepository(repos), nil)
	ana, err := services.NewCustomerService(repository.NewCustomerRepository(repos)).CreateCustomer(ctx, domain.Customer{WorkspaceID: ws, FirstName: "Ana", LastName: "Owes"})
	if err != nil {
		t.Fatal(err)
	}
	rice, err := services.NewProductService(repository.NewProductRepository(repos)).CreateProduct(ctx, domain.Product{WorkspaceID: ws, SKU: "RICE", Name: "Rice", Price: 10, StockQuantity: 50})
	if err != nil {
		t.Fatal(err)
	}
	issue := func(units int) domain.Invoice {
		t.Helper()
		o, err := orders.CreateOrder(ctx, domain.Order{WorkspaceID: ws, CustomerID: ana.ID, Items: []domain.OrderItem{{ProductID: rice.ID, Quantity: units}}})
		if err != nil {
			t.Fatal(err)
		}
		inv, err := invoices.CreateInvoice(ctx, ws, o.ID)
		if err != nil {
			t.Fatal(err)
		}
		return inv
	}
	oldPaid, oldUnpaid := issue(1), issue(3)
	if err := invoices.SetInvoiceStatus(ctx, ws, oldPaid.ID, domain.InvoiceStatusPaid); err != nil {
		t.Fatal(err)
	}
	// 205 newer paid sales.
	if _, err := pool.Exec(ctx, `
		WITH o AS (
			INSERT INTO orders (workspace_id, number, customer_id, order_date, status, subtotal, total)
			SELECT $1, 1000 + g, $2, CURRENT_DATE, 'fulfilled', 5, 5 FROM generate_series(1, 205) g RETURNING id, number
		)
		INSERT INTO invoices (workspace_id, number, order_id, issue_date, due_date, amount, amount_paid, status, paid_on)
		SELECT $1, number, id, CURRENT_DATE, CURRENT_DATE, 5, 5, 'paid', CURRENT_DATE FROM o`, ws, ana.ID); err != nil {
		t.Fatal(err)
	}

	owed := func() float64 {
		t.Helper()
		list, err := invoices.ListInvoices(ctx, ws)
		if err != nil {
			t.Fatal(err)
		}
		var sum float64
		for _, inv := range list {
			if inv.Status == domain.InvoiceStatusUnpaid {
				sum += inv.Balance()
			}
		}
		return math.Round(sum*100) / 100
	}
	if got := owed(); got != 30 {
		t.Errorf("listed invoices owe %.2f, want the old unpaid 30.00", got)
	}

	h := handlers.NewInvoicesHandler(render.NewRenderer(loadTemplates(t), false), invoices)
	do := func(acct domain.Account, method, path string, form url.Values) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(form.Encode()))
		if method == http.MethodPost {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		rec := httptest.NewRecorder()
		asAccount(acct, h).ServeHTTP(rec, req)
		return rec
	}
	unpaidID, paidID := strconv.Itoa(oldUnpaid.ID), strconv.Itoa(oldPaid.ID)
	payPath := "/invoices/" + unpaidID + "/payments"
	body := do(owner, http.MethodGet, "/invoices", nil).Body.String()
	if !strings.Contains(body, payPath) {
		t.Error("the invoices page has no payment form for the old unpaid invoice")
	}
	if !strings.Contains(body, `<small>Outstanding</small><b class="num">$30.00</b>`) {
		t.Error("Outstanding should be $30.00")
	}
	// A paid one from long ago is not listed on its own, but opens from a link.
	if strings.Contains(body, oldPaid.Code()+"<") {
		t.Error("an old paid invoice should not be listed unasked")
	}
	if body := do(owner, http.MethodGet, "/invoices?id="+paidID, nil).Body.String(); !strings.Contains(body, oldPaid.Code()) {
		t.Error("a link to an old paid invoice should open it")
	}
	for _, id := range []string{unpaidID, paidID} {
		if code := do(owner, http.MethodGet, "/invoices/"+id+".pdf", nil).Code; code != http.StatusOK {
			t.Errorf("PDF of old invoice %s: %d", id, code)
		}
		// Asking by number never reaches another business's invoice.
		if code := do(stranger, http.MethodGet, "/invoices/"+id+".pdf", nil).Code; code != http.StatusNotFound {
			t.Errorf("another business's PDF of invoice %s: %d", id, code)
		}
		if body := do(stranger, http.MethodGet, "/invoices?id="+id, nil).Body.String(); strings.Contains(body, "Ana Owes") {
			t.Error("another business sees the invoice")
		}
	}

	rec := do(owner, http.MethodPost, payPath, url.Values{"amount": {"30"}, "method": {"cash"}, "requestKey": {"old-unpaid-invoice-1"}})
	if loc := rec.Header().Get("Location"); !strings.HasSuffix(loc, "&done=payment") {
		t.Fatalf("payment redirect %q", loc)
	}
	if got := owed(); got != 0 {
		t.Errorf("after payment %.2f still owed", got)
	}
	// Now paid and older than the newest 200: the confirmation still shows.
	if body := do(owner, http.MethodGet, "/invoices?id="+unpaidID+"&done=payment", nil).Body.String(); !strings.Contains(body, "is paid in full") {
		t.Error("the payment is not confirmed on the page")
	}
}
