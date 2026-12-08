package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"

	"aumkeeper/api/handlers"
	"aumkeeper/db"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

func TestOrdersWithoutDB(t *testing.T) {
	h := handlers.NewOrdersHandler(render.NewRenderer(loadTemplates(t), false), nil, nil, nil, nil)

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/orders", nil))
	if !strings.Contains(rec.Body.String(), "Orders are unavailable right now") {
		t.Error("orders page should explain it is unavailable without a DB")
	}
	for _, path := range []string{"/addorder", "/orders/1/status"} {
		rec = httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, path, nil))
		if rec.Code != http.StatusServiceUnavailable {
			t.Errorf("POST %s without DB: want 503, got %d", path, rec.Code)
		}
	}
}

func TestOrderTemplatesRenderData(t *testing.T) {
	r := render.NewRenderer(loadTemplates(t), false)

	rec := httptest.NewRecorder()
	r.OK(rec, "orders", &render.RenderData{Orders: render.OrdersView{
		SelectedID: 2,
		Notice:     "ORD-0002 was placed.",
		Rows: []render.OrderRow{
			{ID: 2, Code: "ORD-0002", Customer: "Acme", Date: "Dec 6, 2026", Status: "open", StatusLabel: "Open", Total: 38.97, Open: true, Selected: true,
				Items: []render.OrderItemRow{{SKU: "RICE", Name: "Rice", Quantity: 3, UnitPrice: 12.99, LineTotal: 38.97}}},
			{ID: 1, Code: "ORD-0001", Customer: "Ann Lee", Date: "Dec 5, 2026", Status: "cancelled", Total: 5},
		},
	}})
	body := rec.Body.String()
	for _, want := range []string{"ORD-0002 was placed.", "$38.97", `action="/orders/2/status"`, "Mark fulfilled", "Ann Lee",
		`name="viewport"`, `data-id="2" data-selected="1" hidden`, `<span class="st open">Open</span>`, "3 × $12.99"} {
		if !strings.Contains(body, want) {
			t.Errorf("orders page missing %q", want)
		}
	}
	if strings.Contains(body, `action="/orders/1/status"`) {
		t.Error("a cancelled order must not offer status buttons")
	}
	if strings.Count(body, `data-selected="1" hidden`) != 1 {
		t.Error("only the order asked for should open")
	}

	rec = httptest.NewRecorder()
	r.RenderStatus(rec, http.StatusUnprocessableEntity, "addorder", &render.RenderData{
		Errors: map[string]string{"items": "Not enough stock: only 1 of Rice left."},
		Orders: render.OrdersView{
			Form:      render.OrderForm{CustomerID: 7, OrderDate: "2026-12-06", Lines: []render.OrderLine{{ProductID: 3, Quantity: "5"}}},
			Customers: []render.OrderOption{{ID: 7, Label: "Acme"}},
			Products:  []render.OrderOption{{ID: 3, Label: "Rice (RICE)", Price: 12.99, Stock: 1}},
		},
	})
	body = rec.Body.String()
	for _, want := range []string{"Not enough stock: only 1 of Rice left.", `value="7" selected`, `<option value="3" selected>`, `data-id="3"`, `data-price="12.99"`, `data-stock="1"`, `value="5"`, `value="2026-12-06"`} {
		if !strings.Contains(body, want) {
			t.Errorf("add order form missing %q", want)
		}
	}
}

// End-to-end: real templates, handler, services and database.
// Runs only against a disposable database (TEST_DATABASE_URL).
func TestOrdersFlow(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_orders")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}

	repos := repository.New(pool)
	customers := services.NewCustomerService(repository.NewCustomerRepository(repos))
	products := services.NewProductService(repository.NewProductRepository(repos))
	orders := services.NewOrderService(repository.NewOrderRepository(repos), nil)
	h := handlers.NewOrdersHandler(render.NewRenderer(loadTemplates(t), false), orders, customers, products, nil)

	owner := newAccount(t, ctx, pool, "owner@example.com")
	other := newAccount(t, ctx, pool, "other@example.com")
	ws := owner.Workspace.ID

	cust, err := customers.CreateCustomer(ctx, domain.Customer{WorkspaceID: ws, Company: "Acme"})
	if err != nil {
		t.Fatal(err)
	}
	rice, err := products.CreateProduct(ctx, domain.Product{WorkspaceID: ws, SKU: "RICE", Name: "Rice", Price: 12.99, StockQuantity: 5})
	if err != nil {
		t.Fatal(err)
	}

	do := func(acct domain.Account, method, target string, form url.Values) *httptest.ResponseRecorder {
		t.Helper()
		var req *http.Request
		if form != nil {
			req = httptest.NewRequest(method, target, strings.NewReader(form.Encode()))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		} else {
			req = httptest.NewRequest(method, target, nil)
		}
		rec := httptest.NewRecorder()
		asAccount(acct, h).ServeHTTP(rec, req)
		return rec
	}
	// The form lists the workspace's customer and product.
	if body := do(owner, http.MethodGet, "/addorder", nil).Body.String(); !strings.Contains(body, "Acme") || !strings.Contains(body, "Rice (RICE)") {
		t.Fatal("add order form should list customers and products")
	}

	// Too many: refused with the form shown again.
	rec := do(owner, http.MethodPost, "/addorder", url.Values{
		"customer": {itoa(cust.ID)}, "orderDate": {"2026-12-06"},
		"product": {itoa(rice.ID), ""}, "quantity": {"9", ""},
	})
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "only 5 of Rice left") {
		t.Fatalf("short stock: %d", rec.Code)
	}

	// Place an order.
	rec = do(owner, http.MethodPost, "/addorder", url.Values{
		"customer": {itoa(cust.ID)}, "orderDate": {"2026-12-06"}, "notes": {"Back door"},
		"product": {itoa(rice.ID), ""}, "quantity": {"2", ""},
	})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("place order: want 303, got %d: %s", rec.Code, rec.Body.String())
	}
	loc := rec.Header().Get("Location")
	body := do(owner, http.MethodGet, loc, nil).Body.String()
	for _, want := range []string{"ORD-0001 was placed.", "Acme", "$25.98", "Back door", "Mark fulfilled"} {
		if !strings.Contains(body, want) {
			t.Errorf("orders page missing %q", want)
		}
	}
	if list, _ := products.ListProducts(ctx, ws); list[0].StockQuantity != 3 {
		t.Fatalf("stock after order: %d", list[0].StockQuantity)
	}

	// Another workspace cannot see or change it.
	if body := do(other, http.MethodGet, "/orders", nil).Body.String(); strings.Contains(body, "ORD-0001") {
		t.Error("other workspace must not see owner's orders")
	}
	id := strings.TrimPrefix(strings.Split(loc, "&")[0], "/orders?id=")
	if rec := do(other, http.MethodPost, "/orders/"+id+"/status", url.Values{"status": {"cancelled"}}); rec.Code != http.StatusNotFound {
		t.Fatalf("other workspace cancel: want 404, got %d", rec.Code)
	}

	// Cancel: stock goes back; a second change is refused.
	rec = do(owner, http.MethodPost, "/orders/"+id+"/status", url.Values{"status": {"cancelled"}})
	if rec.Code != http.StatusSeeOther || !strings.Contains(rec.Header().Get("Location"), "done=cancelled") {
		t.Fatalf("cancel: %d %s", rec.Code, rec.Header().Get("Location"))
	}
	if list, _ := products.ListProducts(ctx, ws); list[0].StockQuantity != 5 {
		t.Fatalf("stock after cancel: %d", list[0].StockQuantity)
	}
	rec = do(owner, http.MethodPost, "/orders/"+id+"/status", url.Values{"status": {"fulfilled"}})
	if !strings.Contains(rec.Header().Get("Location"), "error=status") {
		t.Fatalf("second change should be refused, got %s", rec.Header().Get("Location"))
	}
}

func TestInvoicesWithoutDB(t *testing.T) {
	h := handlers.NewInvoicesHandler(render.NewRenderer(loadTemplates(t), false), nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/invoices", nil))
	if !strings.Contains(rec.Body.String(), "Invoices are unavailable right now") {
		t.Error("invoices page should explain it is unavailable without a DB")
	}
	for _, path := range []string{"/invoices", "/invoices/1/status"} {
		rec = httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, path, nil))
		if rec.Code != http.StatusServiceUnavailable {
			t.Errorf("POST %s without DB: want 503, got %d", path, rec.Code)
		}
	}
}

func TestInvoiceTemplateRendersData(t *testing.T) {
	rec := httptest.NewRecorder()
	render.NewRenderer(loadTemplates(t), false).OK(rec, "invoices", &render.RenderData{Invoices: render.InvoicesView{
		SelectedID: 2, Business: "Corner Store", Outstanding: 30, Overdue: 25.98,
		Rows: []render.InvoiceRow{
			{ID: 2, Code: "INV-0002", OrderID: 5, OrderCode: "ORD-0005", Customer: "Ann Lee", BillTo: []string{"Acme", "Austin, Texas 78701"},
				IssueDate: "Nov 1, 2026", DueDate: "Dec 1, 2026", Amount: 25.98, Status: "overdue", StatusLabel: "Overdue", Open: true, Selected: true,
				Items: []render.OrderItemRow{{SKU: "RICE", Name: "Rice", Quantity: 2, UnitPrice: 12.99, LineTotal: 25.98}}},
			{ID: 1, Code: "INV-0001", Customer: "Bob", Amount: 4.02, Status: "paid", PaidOn: "Nov 3, 2026"},
		},
	}})
	body := rec.Body.String()
	for _, want := range []string{"Corner Store", "Austin, Texas 78701", "badge overdue", `action="/invoices/2/status"`, "Mark paid", "$25.98", `href="/orders?id=5"`, "Paid Nov 3, 2026",
		`name="viewport"`, `data-id="2" data-selected="1" hidden`, `data-tags="overdue unpaid"`, "Download PDF", `href="/invoices/2.pdf"`} {
		if !strings.Contains(body, want) {
			t.Errorf("invoices page missing %q", want)
		}
	}
	if strings.Contains(body, `action="/invoices/1/status"`) {
		t.Error("a paid invoice must not offer status buttons")
	}
}

// End-to-end: order → invoice → cancel refused → paid.
func TestInvoicesFlow(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_invoices")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	repos := repository.New(pool)
	customers := services.NewCustomerService(repository.NewCustomerRepository(repos))
	products := services.NewProductService(repository.NewProductRepository(repos))
	orderSvc := services.NewOrderService(repository.NewOrderRepository(repos), nil)
	r := render.NewRenderer(loadTemplates(t), false)
	owner := newAccount(t, ctx, pool, "owner@example.com")
	ws := owner.Workspace.ID

	mux := http.NewServeMux()
	oh := handlers.NewOrdersHandler(r, orderSvc, customers, products, nil)
	ih := handlers.NewInvoicesHandler(r, services.NewInvoiceService(repository.NewInvoiceRepository(repos), nil))
	mux.Handle("/orders", oh)
	mux.Handle("/orders/", oh)
	mux.Handle("/invoices", ih)
	mux.Handle("/invoices/", ih)
	h := asAccount(owner, mux)

	cust, _ := customers.CreateCustomer(ctx, domain.Customer{WorkspaceID: ws, Company: "Acme", City: "Austin"})
	rice, _ := products.CreateProduct(ctx, domain.Product{WorkspaceID: ws, SKU: "RICE", Name: "Rice", Price: 12.99, StockQuantity: 5})
	order, err := orderSvc.CreateOrder(ctx, domain.Order{WorkspaceID: ws, CustomerID: cust.ID, Items: []domain.OrderItem{{ProductID: rice.ID, Quantity: 2}}})
	if err != nil {
		t.Fatal(err)
	}

	post := func(target string, form url.Values) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, target, strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	get := func(target string) string {
		t.Helper()
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, target, nil))
		return rec.Body.String()
	}

	if !strings.Contains(get("/orders"), "Create invoice") {
		t.Fatal("open order should offer Create invoice")
	}
	rec := post("/invoices", url.Values{"order": {itoa(order.ID)}})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("create invoice: %d", rec.Code)
	}
	loc := rec.Header().Get("Location")
	body := get(loc)
	for _, want := range []string{"INV-0001 was issued for ORD-0001.", "Acme", "Austin", "$25.98", "Mark paid"} {
		if !strings.Contains(body, want) {
			t.Errorf("invoices page missing %q", want)
		}
	}
	if !strings.Contains(get("/orders"), "View INV-0001") {
		t.Error("invoiced order should link to its invoice")
	}

	// Cancelling the invoiced order is refused with an explanation.
	rec = post("/orders/"+itoa(order.ID)+"/status", url.Values{"status": {"cancelled"}})
	if !strings.Contains(rec.Header().Get("Location"), "error=invoiced") || !strings.Contains(get(rec.Header().Get("Location")), "Void the invoice") {
		t.Fatalf("cancel invoiced order: %s", rec.Header().Get("Location"))
	}

	id := strings.TrimPrefix(strings.Split(loc, "&")[0], "/invoices?id=")
	rec = post("/invoices/"+id+"/status", url.Values{"status": {"paid"}})
	if !strings.Contains(rec.Header().Get("Location"), "done=paid") {
		t.Fatalf("mark paid: %s", rec.Header().Get("Location"))
	}
	if body := get(rec.Header().Get("Location")); !strings.Contains(body, "INV-0001 was marked paid.") || strings.Contains(body, `action="/invoices/`+id+`/status"`) {
		t.Error("paid invoice should be confirmed and offer no more status buttons")
	}
}
