package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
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
	for _, want := range []string{"Not enough stock: only 1 of Rice left.", `value="7" selected`, `value="3" data-price="12.99" selected`, `value="5"`, `value="2026-12-06"`} {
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

// End-to-end point of sale: walk-in customer, discounts, sales tax, split
// payment with change, receipt, a repeated submit, and who may discount.
func TestPOSSaleFlow(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_pos")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	repos := repository.New(pool)
	customers := services.NewCustomerService(repository.NewCustomerRepository(repos))
	products := services.NewProductService(repository.NewProductRepository(repos))
	orders := services.NewOrderService(repository.NewOrderRepository(repos), nil)
	invoices := services.NewInvoiceService(repository.NewInvoiceRepository(repos), nil)
	r := render.NewRenderer(loadTemplates(t), false)
	mux := http.NewServeMux()
	oh := handlers.NewOrdersHandler(r, orders, customers, products, nil)
	for _, p := range []string{"/orders", "/orders/", "/addorder", "/addorder/"} {
		mux.Handle(p, oh)
	}
	ih := handlers.NewInvoicesHandler(r, invoices)
	mux.Handle("/invoices", ih)

	owner := newAccount(t, ctx, pool, "owner@example.com")
	owner.Role = domain.RoleOwner
	ws := owner.Workspace.ID
	member := owner
	member.Role = domain.RoleMember

	rice, _ := products.CreateProduct(ctx, domain.Product{WorkspaceID: ws, SKU: "RICE", Name: "Rice", Price: 12.99, StockQuantity: 10})
	tea, _ := products.CreateProduct(ctx, domain.Product{WorkspaceID: ws, SKU: "TEA", Name: "Tea", Price: 6.25, StockQuantity: 10})

	send := func(acct domain.Account, method, target string, form url.Values, accept string) *httptest.ResponseRecorder {
		t.Helper()
		var req *http.Request
		if form != nil {
			req = httptest.NewRequest(method, target, strings.NewReader(form.Encode()))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		} else {
			req = httptest.NewRequest(method, target, nil)
		}
		if accept != "" {
			req.Header.Set("Accept", accept)
		}
		rec := httptest.NewRecorder()
		asAccount(acct, mux).ServeHTTP(rec, req)
		return rec
	}

	// The page works with no customers at all: sales go to walk-ins.
	body := send(owner, http.MethodGet, "/addorder", nil, "").Body.String()
	for _, want := range []string{"New sale", "Walk-in customer", `name="token"`, "Rice", `data-can-discount="1"`} {
		if !strings.Contains(body, want) {
			t.Errorf("sale page missing %q", want)
		}
	}

	// Owners set the tax rate; members can't.
	if rec := send(member, http.MethodPost, "/addorder/tax", url.Values{"rate": {"8.25"}}, "application/json"); rec.Code != http.StatusForbidden {
		t.Fatalf("member tax rate: %d", rec.Code)
	}
	if rec := send(owner, http.MethodPost, "/addorder/tax", url.Values{"rate": {"31"}}, "application/json"); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("tax rate 31: %d", rec.Code)
	}
	if rec := send(owner, http.MethodPost, "/addorder/tax", url.Values{"rate": {"8.25"}}, "application/json"); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"rate":8.25`) {
		t.Fatalf("tax rate: %d %s", rec.Code, rec.Body.String())
	}

	// rice 2 × 12.99 = 25.98 − 10% (2.60) = 23.38; tea 3 × 6.25 = 18.75
	// subtotal 42.13 − 5.00 = 37.13; tax 8.25% = 3.06; total 40.19
	sale := url.Values{
		"token": {"tok-1"}, "customer": {"walkin"}, "action": {"charge"},
		"product": {itoa(rice.ID), itoa(tea.ID)}, "quantity": {"2", "3"}, "discount": {"10%", ""},
		"orderDiscount": {"5"},
		"payMethod":     {"card", "cash"}, "payAmount": {"20.00", "20.19"}, "payRef": {"4242", ""}, "tendered": {"40"},
	}

	// A member may not discount.
	if rec := send(member, http.MethodPost, "/addorder", sale, ""); rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "Only an owner or admin") {
		t.Fatalf("member discount: %d", rec.Code)
	}
	// Payments that don't add up: refused, nothing saved.
	bad := url.Values{}
	for k, v := range sale {
		bad[k] = v
	}
	bad["payAmount"] = []string{"20.00", "10.00"}
	if rec := send(owner, http.MethodPost, "/addorder", bad, ""); rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "$40.19") {
		t.Fatalf("short payment: %d", rec.Code)
	}
	if list, _ := products.ListProducts(ctx, ws); list[0].StockQuantity != 10 || list[1].StockQuantity != 10 {
		t.Fatal("a refused sale must not take stock")
	}

	// A charge with an empty or whitespace-only token is refused, and
	// nothing is written: no order, payment, journal or stock change.
	for _, tc := range []struct{ name, token string }{{"empty", ""}, {"whitespace", "  \t "}} {
		name := tc.name
		noToken := url.Values{}
		for k, v := range sale {
			noToken[k] = v
		}
		noToken["token"] = []string{tc.token}
		rec := send(owner, http.MethodPost, "/addorder", noToken, "")
		if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "missing its one-time key") {
			t.Fatalf("%s token: %d %s", name, rec.Code, rec.Body.String())
		}
		var nOrders, nPayments, nJournals int
		if err := pool.QueryRow(ctx, `
			SELECT (SELECT COUNT(*) FROM orders WHERE workspace_id = $1),
				(SELECT COUNT(*) FROM invoice_payments WHERE workspace_id = $1),
				(SELECT COUNT(*) FROM accounting_journals WHERE workspace_id = $1)`, ws).Scan(&nOrders, &nPayments, &nJournals); err != nil {
			t.Fatal(err)
		}
		if nOrders != 0 || nPayments != 0 || nJournals != 0 {
			t.Fatalf("%s token wrote %d orders, %d payments, %d journals", name, nOrders, nPayments, nJournals)
		}
		if list, _ := products.ListProducts(ctx, ws); list[0].StockQuantity != 10 || list[1].StockQuantity != 10 {
			t.Fatalf("%s token changed stock", name)
		}
	}

	// A request cancelled before commit leaves the token available for retry.
	request := httptest.NewRequest(http.MethodPost, "/addorder", strings.NewReader(sale.Encode()))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	disconnected, cancel := context.WithCancel(request.Context())
	cancel()
	asAccount(owner, mux).ServeHTTP(httptest.NewRecorder(), request.WithContext(disconnected))
	lookup := func() *httptest.ResponseRecorder {
		return send(owner, http.MethodGet, "/addorder/placed?token=tok-1", nil, "application/json")
	}
	if status := lookup(); status.Code != http.StatusOK || !strings.Contains(status.Body.String(), `"id":0`) {
		t.Fatalf("lookup after a disconnect before commit: %d %s", status.Code, status.Body)
	}

	// Lose the successful response at the client and recover by token.
	rec := send(owner, http.MethodPost, "/addorder", sale, "")
	if rec.Code != http.StatusSeeOther || !strings.HasSuffix(rec.Header().Get("Location"), "/receipt") {
		t.Fatalf("sale: %d %s %s", rec.Code, rec.Header().Get("Location"), rec.Body.String())
	}
	receipt := rec.Header().Get("Location")
	body = send(owner, http.MethodGet, receipt, nil, "").Body.String()
	for _, want := range []string{"Sale complete", "Walk-in customer", "$40.19", "$42.13", "−$5.00", "Sales tax (8.25%)", "$3.06", "Card · 4242", "Change due", "$19.81", "−$2.60 off"} {
		if !strings.Contains(body, want) {
			t.Errorf("receipt missing %q", want)
		}
	}

	// The same form sent again shows the same sale and charges nothing.
	rec = send(owner, http.MethodPost, "/addorder", sale, "")
	if rec.Header().Get("Location") != receipt+"?again=1" {
		t.Fatalf("resubmit: %d %s", rec.Code, rec.Header().Get("Location"))
	}
	if status := lookup(); status.Code != http.StatusOK || status.Header().Get("Cache-Control") != "no-store" ||
		!strings.Contains(status.Body.String(), `"code":"ORD-0001"`) {
		t.Fatalf("lookup after a disconnect after commit: %d %s", status.Code, status.Body)
	}
	list, _ := orders.ListOrders(ctx, ws)
	if len(list) != 1 {
		t.Fatalf("want 1 order, got %d", len(list))
	}
	o := list[0]
	if o.Status != domain.OrderStatusFulfilled || o.Subtotal != 42.13 || o.Discount != 5 || o.Tax != 3.06 || o.Total != 40.19 || o.TaxRate != 8.25 {
		t.Fatalf("stored sale: %+v", o)
	}
	if p, _ := products.ListProducts(ctx, ws); p[0].StockQuantity != 8 || p[1].StockQuantity != 7 {
		t.Fatalf("stock after sale: %d %d", p[0].StockQuantity, p[1].StockQuantity)
	}
	invs, _ := invoices.ListInvoices(ctx, ws)
	if len(invs) != 1 || invs[0].Status != domain.InvoiceStatusPaid || invs[0].Amount != 40.19 || len(invs[0].Payments) != 2 ||
		!strings.Contains(invs[0].Payments[1].Note, "change $19.81") {
		t.Fatalf("invoice: %+v", invs)
	}

	// A double tap while a fresh submission is in flight must converge on
	// the same receipt, even though both requests can reach the server.
	concurrent := url.Values{
		"token": {"concurrent-sale"}, "customer": {"walkin"}, "action": {"charge"},
		"product": {itoa(tea.ID)}, "quantity": {"1"},
		"payMethod": {"cash"}, "payAmount": {"6.77"},
	}
	replies := make(chan *httptest.ResponseRecorder, 4)
	start := make(chan struct{})
	for range cap(replies) {
		go func() {
			<-start
			replies <- send(owner, http.MethodPost, "/addorder", concurrent, "")
		}()
	}
	close(start)
	var concurrentReceipt string
	writes := 0
	for range cap(replies) {
		reply := <-replies
		path, duplicate := strings.CutSuffix(reply.Header().Get("Location"), "?again=1")
		if reply.Code != http.StatusSeeOther || !strings.HasSuffix(path, "/receipt") ||
			(concurrentReceipt != "" && path != concurrentReceipt) {
			t.Fatalf("concurrent sale response: %d %q %s", reply.Code, path, reply.Body)
		}
		concurrentReceipt = path
		if !duplicate {
			writes++
		}
	}
	var sales, payments, movements int
	err := pool.QueryRow(ctx, `
		SELECT COUNT(*),
			(SELECT COUNT(*) FROM invoice_payments p JOIN invoices i ON i.id = p.invoice_id
			 JOIN orders o ON o.id = i.order_id WHERE o.workspace_id = $1 AND o.client_token = $2),
			(SELECT COUNT(*) FROM stock_movements s JOIN orders o ON o.id = s.order_id
			 WHERE o.workspace_id = $1 AND o.client_token = $2)
		FROM orders WHERE workspace_id = $1 AND client_token = $2`, ws, "concurrent-sale").Scan(&sales, &payments, &movements)
	if err != nil || writes != 1 || sales != 1 || payments != 1 || movements != 1 {
		t.Fatalf("concurrent sale: %d writes, %d orders, %d payments, %d movements, err %v", writes, sales, payments, movements, err)
	}

	// A second walk-in sale reuses the one walk-in customer; it's hidden
	// from the customer picker but listed under Customers.
	rec = send(owner, http.MethodPost, "/addorder", url.Values{
		"token": {"tok-2"}, "customer": {"walkin"}, "action": {"charge"}, "taxExempt": {"1"},
		"product": {itoa(tea.ID)}, "quantity": {"1"}, "payMethod": {"cash"}, "payAmount": {"6.25"},
	}, "")
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("tax-free sale: %d %s", rec.Code, rec.Body.String())
	}
	cs, _ := customers.ListCustomers(ctx, ws)
	if len(cs) != 1 || !cs[0].WalkIn {
		t.Fatalf("walk-in customers: %+v", cs)
	}
	if body := send(owner, http.MethodGet, "/addorder", nil, "").Body.String(); strings.Contains(body, `class="opt cust"`) {
		t.Error("the walk-in customer must not be listed as a regular customer")
	}

	// Saving for later still works as before and goes to the orders list.
	cust, _ := customers.CreateCustomer(ctx, domain.Customer{WorkspaceID: ws, Company: "Acme"})
	rec = send(member, http.MethodPost, "/addorder", url.Values{
		"token": {"tok-3"}, "customer": {itoa(cust.ID)}, "action": {"save"},
		"product": {itoa(rice.ID)}, "quantity": {"1"},
	}, "")
	if rec.Code != http.StatusSeeOther || !strings.Contains(rec.Header().Get("Location"), "done=added") {
		t.Fatalf("save for later: %d %s", rec.Code, rec.Header().Get("Location"))
	}
	if body := send(owner, http.MethodGet, rec.Header().Get("Location"), nil, "").Body.String(); !strings.Contains(body, "Sales tax (8.25%)") || !strings.Contains(body, "$14.06") {
		t.Error("orders page should show the saved order's tax and total ($12.99 + $1.07)")
	}

	// The receipt previews a partial return without recording it.
	publicOrder, err := orders.GetOrder(ctx, ws, o.ID)
	if err != nil {
		t.Fatal(err)
	}
	line := itoa(publicOrder.Items[0].ID)
	refund := url.Values{
		"token": {"return-1"}, "kind": {domain.SaleRefund}, "reason": {"Customer return"},
		"quantity-" + line: {"1"}, "restock-" + line: {"1"},
	}
	if denied := send(member, http.MethodPost, receipt, refund, ""); denied.Code != http.StatusForbidden {
		t.Fatalf("member refund: %d", denied.Code)
	}
	preview := send(owner, http.MethodPost, receipt, refund, "")
	match := regexp.MustCompile(`name="confirmation" value="([a-f0-9]{64})"`).FindStringSubmatch(preview.Body.String())
	if preview.Code != http.StatusOK || len(match) != 2 || !strings.Contains(preview.Body.String(), "Review refund") {
		t.Fatalf("refund preview: %d, confirmation present: %t", preview.Code, len(match) == 2)
	}
	refund.Set("confirmation", match[1])
	for i := 0; i < 2; i++ {
		recorded := send(owner, http.MethodPost, receipt, refund, "")
		if recorded.Code != http.StatusSeeOther || recorded.Header().Get("Location") != receipt+"?reversed=1" {
			t.Fatalf("record or replay refund: %d %s", recorded.Code, recorded.Header().Get("Location"))
		}
	}
	reloaded, err := orders.GetOrder(ctx, ws, o.ID)
	if err != nil || len(reloaded.Reversals) != 1 || reloaded.Items[0].Reversed != 1 {
		t.Fatalf("reloaded reversal: %+v, %v", reloaded, err)
	}
	if p, _ := products.ListProducts(ctx, ws); p[0].StockQuantity != 8 {
		t.Fatalf("stock after partial restock and replay: %d", p[0].StockQuantity)
	}

}
