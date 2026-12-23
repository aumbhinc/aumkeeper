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

// The order form, receipt, order page and lookup page show the service
// choice (#1154).
func TestOrderServiceTemplates(t *testing.T) {
	r := render.NewRenderer(loadTemplates(t), false)

	rec := httptest.NewRecorder()
	r.OK(rec, "addorder", &render.RenderData{Orders: render.OrdersView{
		Form:     render.OrderForm{Service: "takeaway"},
		Products: []render.OrderOption{{ID: 3, Label: "Rice (RICE)", Price: 12.99, Stock: 4}},
	}})
	body := rec.Body.String()
	for _, want := range []string{`name="service"`, `<option value="dine_in">Dine-in</option>`, `<option value="takeaway" selected>Takeaway</option>`} {
		if !strings.Contains(body, want) {
			t.Errorf("order form missing %q", want)
		}
	}

	// The saved draft keeps the service and only a choice the form offers
	// comes back (#1156).
	for _, want := range []string{`service: $("serviceInput").value`, `d.service === "dine_in" || d.service === "takeaway"`} {
		if !strings.Contains(body, want) {
			t.Errorf("sale-screen draft missing %q", want)
		}
	}

	rec = httptest.NewRecorder()
	r.OK(rec, "order_find", &render.RenderData{OrderFind: render.OrderFindView{Service: "dine_in"}})
	body = rec.Body.String()
	for _, want := range []string{`name="service"`, `<option value="dine_in" selected>Dine-in</option>`, "Any service"} {
		if !strings.Contains(body, want) {
			t.Errorf("order lookup missing %q", want)
		}
	}

	// A filter value that was not applied shows its message (#1156).
	rec = httptest.NewRecorder()
	r.OK(rec, "order_find", &render.RenderData{OrderFind: render.OrderFindView{Notice: "That service isn't one we know, so it was not applied."}})
	if !strings.Contains(rec.Body.String(), "it was not applied") {
		t.Error("order lookup should show its notice")
	}
}

// End-to-end: a counter order records dine-in or takeaway, it shows on the
// order and receipt, it filters on the lookup page, a bad value is refused,
// and another business sees none of it.
func TestOrderServiceFlow(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_order_service")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	repos := repository.New(pool)
	customers := services.NewCustomerService(repository.NewCustomerRepository(repos))
	products := services.NewProductService(repository.NewProductRepository(repos))
	orders := services.NewOrderService(repository.NewOrderRepository(repos), nil)
	timeline := services.NewOrderTimelineService(repository.NewOrderRepository(repos), repository.NewOrderTimelineRepository(repos))
	rd := render.NewRenderer(loadTemplates(t), false)
	oh := handlers.NewOrdersHandler(rd, orders, customers, products, nil)
	th := handlers.NewOrderTimelineHandler(rd, timeline, nil)
	mux := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/orders/find" || strings.HasSuffix(r.URL.Path, "/timeline") {
			th.ServeHTTP(w, r)
			return
		}
		oh.ServeHTTP(w, r)
	})

	owner := newAccount(t, ctx, pool, "owner-service@example.com")
	other := newAccount(t, ctx, pool, "other-service@example.com")
	ws := owner.Workspace.ID
	cust, err := customers.CreateCustomer(ctx, domain.Customer{WorkspaceID: ws, Company: "Table Four"})
	if err != nil {
		t.Fatal(err)
	}
	rice, err := products.CreateProduct(ctx, domain.Product{WorkspaceID: ws, SKU: "PLATE", Name: "Plate", Price: 9, StockQuantity: 20})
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
		asAccount(acct, mux).ServeHTTP(rec, req)
		return rec
	}
	place := func(service string) int {
		t.Helper()
		form := url.Values{
			"customer": {itoa(cust.ID)}, "orderDate": {"2026-12-06"},
			"product": {itoa(rice.ID)}, "quantity": {"1"},
		}
		if service != "" {
			form.Set("service", service)
		}
		rec := do(owner, http.MethodPost, "/addorder", form)
		if rec.Code != http.StatusSeeOther {
			t.Fatalf("place %q order: want 303, got %d: %s", service, rec.Code, rec.Body.String())
		}
		m := regexp.MustCompile(`id=(\d+)`).FindStringSubmatch(rec.Header().Get("Location"))
		if m == nil {
			t.Fatalf("no order id in %q", rec.Header().Get("Location"))
		}
		n := 0
		for _, c := range m[1] {
			n = n*10 + int(c-'0')
		}
		return n
	}

	dineIn := place(domain.OrderServiceDineIn)
	takeaway := place(domain.OrderServiceTakeaway)
	unstated := place("")

	// Each value reads back; no choice stays empty.
	for id, want := range map[int]string{dineIn: "dine_in", takeaway: "takeaway", unstated: ""} {
		got, err := orders.GetOrder(ctx, ws, id)
		if err != nil {
			t.Fatal(err)
		}
		if got.Service != want {
			t.Errorf("order %d service = %q, want %q", id, got.Service, want)
		}
	}

	// A value the form does not offer is refused, with the form shown again
	// and nothing placed.
	rec := do(owner, http.MethodPost, "/addorder", url.Values{
		"customer": {itoa(cust.ID)}, "orderDate": {"2026-12-06"}, "service": {"patio"},
		"product": {itoa(rice.ID)}, "quantity": {"1"},
	})
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "Choose Dine-in or Takeaway") {
		t.Fatalf("bad service: %d %s", rec.Code, rec.Body.String())
	}
	if list, err := orders.ListOrders(ctx, ws); err != nil || len(list) != 3 {
		t.Fatalf("a refused order must not be saved: %d orders, %v", len(list), err)
	}

	// An online pickup order keeps service "" but reads as takeaway (#1156).
	pickup := place("")
	if _, err := pool.Exec(ctx, `UPDATE orders SET channel = $1 WHERE id = $2 AND workspace_id = $3`, domain.OrderChannelOnlinePickup, pickup, ws); err != nil {
		t.Fatal(err)
	}
	if got, err := orders.GetOrder(ctx, ws, pickup); err != nil || got.Service != "" {
		t.Fatalf("online pickup must keep service empty: %q %v", got.Service, err)
	}
	const pickupLabel = "Takeaway (online pickup)"
	if body := do(owner, http.MethodGet, "/orders?id="+itoa(pickup), nil).Body.String(); !strings.Contains(body, pickupLabel) {
		t.Error("order page should show the pickup as takeaway")
	}
	if body := do(owner, http.MethodGet, "/orders/"+itoa(pickup)+"/receipt", nil).Body.String(); !strings.Contains(body, pickupLabel) {
		t.Error("receipt should show the pickup as takeaway")
	}
	if body := do(owner, http.MethodGet, "/orders/"+itoa(pickup)+"/timeline", nil).Body.String(); !strings.Contains(body, pickupLabel) {
		t.Error("order history should show the pickup as takeaway")
	}
	if body := do(owner, http.MethodGet, "/orders/"+itoa(takeaway)+"/timeline", nil).Body.String(); strings.Contains(body, pickupLabel) {
		t.Error("a counter takeaway order is not an online pickup")
	}

	// The order page and the receipt show it.
	if body := do(owner, http.MethodGet, "/orders?id="+itoa(dineIn), nil).Body.String(); !strings.Contains(body, "Dine-in") {
		t.Error("order page should show Dine-in")
	}
	if body := do(owner, http.MethodGet, "/orders/"+itoa(takeaway)+"/receipt", nil).Body.String(); !strings.Contains(body, "Takeaway") {
		t.Error("receipt should show Takeaway")
	}
	if body := do(owner, http.MethodGet, "/orders/"+itoa(dineIn)+"/timeline", nil).Body.String(); !strings.Contains(body, "Dine-in") {
		t.Error("order history should show Dine-in")
	}

	// The lookup page filters by service.
	link := func(id int) string { return `href="/orders/` + itoa(id) + `/timeline"` }
	body := do(owner, http.MethodGet, "/orders/find?service=dine_in", nil).Body.String()
	if !strings.Contains(body, link(dineIn)) || strings.Contains(body, link(takeaway)) || strings.Contains(body, link(unstated)) {
		t.Errorf("dine-in filter: %s", body)
	}
	body = do(owner, http.MethodGet, "/orders/find?service=takeaway", nil).Body.String()
	if !strings.Contains(body, link(takeaway)) || strings.Contains(body, link(dineIn)) || strings.Contains(body, link(unstated)) {
		t.Errorf("takeaway filter: %s", body)
	}
	// The Takeaway filter includes the online pickup, labelled as such;
	// Dine-in does not.
	if !strings.Contains(body, link(pickup)) || !strings.Contains(body, pickupLabel) {
		t.Errorf("takeaway filter should include the online pickup: %s", body)
	}
	if body := do(owner, http.MethodGet, "/orders/find?service=dine_in", nil).Body.String(); strings.Contains(body, link(pickup)) {
		t.Errorf("dine-in filter must not include the online pickup: %s", body)
	}
	// An unknown filter value is not applied and the page says so (200, like
	// the page's other messages). With nothing else to search for, nothing
	// is listed; with a search, it runs without the service filter.
	const notice = "it was not applied"
	rec = do(owner, http.MethodGet, "/orders/find?service=patio", nil)
	body = rec.Body.String()
	if rec.Code != http.StatusOK || !strings.Contains(body, notice) {
		t.Errorf("unknown service filter: want 200 and a message, got %d: %s", rec.Code, body)
	}
	if strings.Contains(body, link(dineIn)) || strings.Contains(body, link(takeaway)) || strings.Contains(body, link(unstated)) {
		t.Errorf("unknown service filter listed orders: %s", body)
	}
	body = do(owner, http.MethodGet, "/orders/find?service=patio&q=Table", nil).Body.String()
	if !strings.Contains(body, notice) || !strings.Contains(body, link(dineIn)) || !strings.Contains(body, link(takeaway)) {
		t.Errorf("unknown service with a search should search without the filter: %s", body)
	}
	for _, valid := range []string{"/orders/find?service=takeaway", "/orders/find"} {
		if strings.Contains(do(owner, http.MethodGet, valid, nil).Body.String(), notice) {
			t.Errorf("%s should not show the unknown-service message", valid)
		}
	}

	// Another business cannot see or filter these orders by service.
	for _, service := range []string{"dine_in", "takeaway"} {
		body = do(other, http.MethodGet, "/orders/find?service="+service, nil).Body.String()
		if strings.Contains(body, link(dineIn)) || strings.Contains(body, link(takeaway)) || strings.Contains(body, link(unstated)) || strings.Contains(body, link(pickup)) {
			t.Errorf("other business filtered %s: %s", service, body)
		}
	}
	if rec := do(other, http.MethodGet, "/orders/"+itoa(dineIn)+"/timeline", nil); rec.Code != http.StatusNotFound {
		t.Errorf("other business timeline: want 404, got %d", rec.Code)
	}
	if rec := do(other, http.MethodGet, "/orders/"+itoa(pickup)+"/timeline", nil); rec.Code != http.StatusNotFound {
		t.Errorf("other business pickup timeline: want 404, got %d", rec.Code)
	}
	if rec := do(other, http.MethodGet, "/orders/"+itoa(dineIn)+"/receipt", nil); rec.Code != http.StatusNotFound {
		t.Errorf("other business receipt: want 404, got %d", rec.Code)
	}
}
