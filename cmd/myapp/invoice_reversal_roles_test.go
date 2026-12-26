package main

import (
	"context"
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

// Removing a recorded payment or voiding an invoice takes money or a bill
// back, so, like reversing a sale, only owners and admins may (#547).
// Members still see invoices and their payments.
func TestInvoiceReversalRoles(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_invoice_reversal_roles")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	count := func(sql string, args ...any) int {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx, sql, args...).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	owner := newAccount(t, ctx, pool, "reversal-owner@example.test")
	owner.Role = domain.RoleOwner
	admin, member := owner, owner
	admin.Role, member.Role = domain.RoleAdmin, domain.RoleMember
	ws := owner.Workspace.ID

	repos := repository.New(pool)
	customers := services.NewCustomerService(repository.NewCustomerRepository(repos))
	products := services.NewProductService(repository.NewProductRepository(repos))
	orders := services.NewOrderService(repository.NewOrderRepository(repos), nil)
	invoices := services.NewInvoiceService(repository.NewInvoiceRepository(repos), nil)
	carl, err := customers.CreateCustomer(ctx, domain.Customer{WorkspaceID: ws, FirstName: "Carl", LastName: "Reversal", Email: "carl@reversal.test"})
	if err != nil {
		t.Fatal(err)
	}
	rice, err := products.CreateProduct(ctx, domain.Product{WorkspaceID: ws, SKU: "RICE", Name: "Rice", Price: 10, StockQuantity: 20})
	if err != nil {
		t.Fatal(err)
	}
	newInvoice := func() int {
		t.Helper()
		o, err := orders.CreateOrder(ctx, domain.Order{WorkspaceID: ws, CustomerID: carl.ID, Items: []domain.OrderItem{{ProductID: rice.ID, Quantity: 1}}})
		if err != nil {
			t.Fatal(err)
		}
		inv, err := invoices.CreateInvoice(ctx, ws, o.ID)
		if err != nil {
			t.Fatal(err)
		}
		return inv.ID
	}
	paidPart, unpaid := newInvoice(), newInvoice()
	var paymentID int
	if err := pool.QueryRow(ctx, `INSERT INTO invoice_payments (workspace_id, invoice_id, paid_on, amount, method) VALUES ($1, $2, CURRENT_DATE, 4, 'check') RETURNING id`, ws, paidPart).Scan(&paymentID); err != nil {
		t.Fatal(err)
	}

	if _, err := pool.Exec(ctx, `UPDATE invoices SET amount_paid = 4 WHERE id = $1`, paidPart); err != nil {
		t.Fatal(err)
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
	paid := strconv.Itoa(paidPart)
	removePath := "/invoices/" + paid + "/payments/" + strconv.Itoa(paymentID) + "/delete"
	voidPath := "/invoices/" + strconv.Itoa(unpaid) + "/status"
	payments := `SELECT count(*) FROM invoice_payments WHERE id = $1`
	open := `SELECT count(*) FROM invoices WHERE id = $1 AND status = 'unpaid'`

	// Members see the invoice and its payment, without the controls.
	page := do(member, http.MethodGet, "/invoices?id="+paid, nil)
	if page.Code != http.StatusOK || !strings.Contains(page.Body.String(), "Paid ") {
		t.Fatalf("member invoice page: %d", page.Code)
	}
	if body := page.Body.String(); strings.Contains(body, removePath) || strings.Contains(body, "Void invoice") {
		t.Error("members should not be offered Remove payment or Void invoice")
	}
	if body := do(owner, http.MethodGet, "/invoices?id="+paid, nil).Body.String(); !strings.Contains(body, removePath) {
		t.Error("owners should be offered Remove payment")
	}

	// A member's attempts are refused, explained and change nothing.
	if loc := do(member, http.MethodPost, removePath, nil).Header().Get("Location"); loc != "/invoices?id="+paid+"&error=role" {
		t.Errorf("member removes a payment: redirect %q", loc)
	}
	if loc := do(member, http.MethodPost, voidPath, url.Values{"status": {"void"}}).Header().Get("Location"); !strings.HasSuffix(loc, "&error=role") {
		t.Errorf("member voids an invoice: redirect %q", loc)
	}
	if count(payments, paymentID) != 1 || count(open, unpaid) != 1 {
		t.Fatal("a member's reversal changed the invoice")
	}
	if body := do(member, http.MethodGet, "/invoices?id="+paid+"&error=role", nil).Body.String(); !strings.Contains(body, "Only an owner or administrator can remove a payment or void an invoice.") {
		t.Error("the refusal should be explained")
	}

	// Changing an invoice's dates moves the sale in the books (#1766), so it
	// follows the same rule.
	datesPath := "/invoices/" + strconv.Itoa(unpaid) + "/dates"
	unpaidPage := "/invoices?id=" + strconv.Itoa(unpaid)
	if strings.Contains(do(member, http.MethodGet, unpaidPage, nil).Body.String(), datesPath) {
		t.Error("members should not be offered Change dates")
	}
	if !strings.Contains(do(owner, http.MethodGet, unpaidPage, nil).Body.String(), datesPath) {
		t.Error("owners should be offered Change dates")
	}
	if strings.Contains(do(owner, http.MethodGet, "/invoices?id="+paid, nil).Body.String(), "/invoices/"+paid+"/dates") {
		t.Error("an invoice with payments should not offer Change dates")
	}
	var issued string
	if err := pool.QueryRow(ctx, `SELECT issue_date::text FROM invoices WHERE id = $1`, unpaid).Scan(&issued); err != nil {
		t.Fatal(err)
	}
	dated := `SELECT count(*) FROM invoices WHERE id = $1 AND due_date = '2030-01-25'`
	form := url.Values{"issue_date": {issued}, "due_date": {"2030-01-25"}}
	if loc := do(member, http.MethodPost, datesPath, form).Header().Get("Location"); !strings.HasSuffix(loc, "&error=dates_role") || count(dated, unpaid) != 0 {
		t.Errorf("member changes the dates: redirect %q", loc)
	}
	for issue, want := range map[string]string{"2020-01-01": "dates", "2029-01-01": "dates", "": "dates", "2026-01-01": "dates_order"} {
		if loc := do(owner, http.MethodPost, datesPath, url.Values{"issue_date": {issue}, "due_date": {"2030-01-25"}}).Header().Get("Location"); !strings.HasSuffix(loc, "&error="+want) || count(dated, unpaid) != 0 {
			t.Errorf("issue date %q: redirect %q, want error=%s", issue, loc, want)
		}
	}
	if loc := do(admin, http.MethodPost, datesPath, form).Header().Get("Location"); !strings.HasSuffix(loc, "&done=dates") || count(dated, unpaid) != 1 {
		t.Errorf("admin changes the dates: redirect %q", loc)
	}
	if body := do(admin, http.MethodGet, unpaidPage+"&done=dates", nil).Body.String(); !strings.Contains(body, "due Jan 25, 2030") {
		t.Error("the new dates should be confirmed")
	}

	// Admins may.
	if loc := do(admin, http.MethodPost, voidPath, url.Values{"status": {"void"}}).Header().Get("Location"); !strings.HasSuffix(loc, "&done=void") {
		t.Errorf("admin voids an invoice: redirect %q", loc)
	}
	if count(open, unpaid) != 0 {
		t.Error("the admin's void was not saved")
	}
}

// A payment form brought back with Back and edited must not look saved
// (#583): the repeat of the same form records once, a changed one is
// refused with a message, and the invoices page is never cached.
func TestInvoicePaymentFormKeyReuse(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_invoice_payment_key")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	owner := newAccount(t, ctx, pool, "paykey-owner@example.test")
	owner.Role = domain.RoleOwner
	ws := owner.Workspace.ID
	repos := repository.New(pool)
	customers := services.NewCustomerService(repository.NewCustomerRepository(repos))
	products := services.NewProductService(repository.NewProductRepository(repos))
	orders := services.NewOrderService(repository.NewOrderRepository(repos), nil)
	invoices := services.NewInvoiceService(repository.NewInvoiceRepository(repos), nil)
	carl, err := customers.CreateCustomer(ctx, domain.Customer{WorkspaceID: ws, FirstName: "Pay", LastName: "Key", Email: "paykey@example.test"})
	if err != nil {
		t.Fatal(err)
	}
	rice, err := products.CreateProduct(ctx, domain.Product{WorkspaceID: ws, SKU: "RICE", Name: "Rice", Price: 10, StockQuantity: 50})
	if err != nil {
		t.Fatal(err)
	}
	o, err := orders.CreateOrder(ctx, domain.Order{WorkspaceID: ws, CustomerID: carl.ID, Items: []domain.OrderItem{{ProductID: rice.ID, Quantity: 10}}})
	if err != nil {
		t.Fatal(err)
	}
	inv, err := invoices.CreateInvoice(ctx, ws, o.ID)
	if err != nil {
		t.Fatal(err)
	}
	h := handlers.NewInvoicesHandler(render.NewRenderer(loadTemplates(t), false), invoices)
	do := func(method, path string, form url.Values) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(form.Encode()))
		if method == http.MethodPost {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		rec := httptest.NewRecorder()
		asAccount(owner, h).ServeHTTP(rec, req)
		return rec
	}
	id := strconv.Itoa(inv.ID)
	if cc := do(http.MethodGet, "/invoices?id="+id, nil).Header().Get("Cache-Control"); !strings.Contains(cc, "no-store") {
		t.Errorf("invoices page Cache-Control = %q, want no-store", cc)
	}
	pay := func(amount string) string {
		return do(http.MethodPost, "/invoices/"+id+"/payments", url.Values{
			"amount": {amount}, "method": {"cash"}, "requestKey": {"form-key-handler-001"}}).Header().Get("Location")
	}
	rows := func() (n int) {
		_ = pool.QueryRow(ctx, `SELECT count(*) FROM invoice_payments WHERE invoice_id = $1`, inv.ID).Scan(&n)
		return
	}
	if loc := pay("4"); loc != "/invoices?id="+id+"&done=payment" {
		t.Fatalf("first payment: %q", loc)
	}
	if loc := pay("4"); loc != "/invoices?id="+id+"&done=payment" || rows() != 1 {
		t.Fatalf("exact repeat: %q, %d rows", loc, rows())
	}
	loc := pay("2")
	if loc != "/invoices?id="+id+"&error=request_key_used" || rows() != 1 {
		t.Fatalf("changed amount: %q, %d rows", loc, rows())
	}
	body := do(http.MethodGet, loc, nil).Body.String()
	if !strings.Contains(body, "nothing new was saved") {
		t.Error("the page does not explain that nothing was saved")
	}
}
