package main

import (
	"context"
	"html"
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

// End-to-end: barcodes and packs on the product page, a wholesale sale of
// cases scanned at the register, stock history, and cancelling it.
func TestProductCatalogFlow(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_catalog")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	repos := repository.New(pool)
	products := services.NewProductService(repository.NewProductRepository(repos))
	customers := services.NewCustomerService(repository.NewCustomerRepository(repos))
	orders := services.NewOrderService(repository.NewOrderRepository(repos), nil)
	r := render.NewRenderer(loadTemplates(t), false)
	mux := http.NewServeMux()
	ph := handlers.NewProductsHandler(r, products)
	mux.Handle("/products", ph)
	mux.Handle("/products/", ph)
	mux.Handle("/addproduct", handlers.NewAddProductHandler(r, products))
	oh := handlers.NewOrdersHandler(r, orders, customers, products, nil)
	for _, p := range []string{"/orders", "/orders/", "/addorder", "/addorder/"} {
		mux.Handle(p, oh)
	}

	owner := newAccount(t, ctx, pool, "owner@example.com")
	owner.Role = domain.RoleOwner
	member := owner
	member.Role = domain.RoleMember
	ws := owner.Workspace.ID

	send := func(acct domain.Account, method, target string, form url.Values) *httptest.ResponseRecorder {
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

	// Add a product with a barcode; a second one can't reuse it.
	if rec := send(owner, http.MethodPost, "/addproduct", url.Values{
		"family": {"Cola range"}, "variant": {"12 oz"}, "specifications": {"Flavor: Original"}, "manufacturer": {"Cola factory"}, "partNumber": {"MP-401"},
		"name": {"Cola 12 oz"}, "sku": {"COLA"}, "barcodes": {"049000028911"}, "brand": {"Coca-Cola"},
		"price": {"1.50"}, "wholesalePrice": {"1.10"}, "cost": {"0.60"}, "stockQuantity": {"48"}, "unit": {"can"}, "status": {"active"},
	}); rec.Code != http.StatusSeeOther {
		t.Fatalf("add product: %d %s", rec.Code, rec.Body.String())
	}
	if rec := send(owner, http.MethodPost, "/addproduct", url.Values{
		"name": {"Other"}, "barcodes": {"049000028911"}, "price": {"1"},
	}); rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "already used by Cola 12 oz") {
		t.Fatalf("duplicate barcode: %d", rec.Code)
	}
	list, _ := products.ListProducts(ctx, ws)
	cola := list[0]
	id := itoa(cola.ID)
	if len(cola.Barcodes) != 1 || cola.WholesalePrice == nil || *cola.WholesalePrice != 1.1 || cola.Brand != "Coca-Cola" {
		t.Fatalf("saved product: %+v", cola)
	}

	if cola.Attributes["Flavor"] != "Original" || cola.PartNumber != "MP-401" {
		t.Fatalf("missing specifications: %+v", cola)
	}
	if rec := send(owner, http.MethodGet, "/addproduct?variantOf="+id, nil); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `value="Cola range"`) || !strings.Contains(rec.Body.String(), `value="Cola factory"`) || strings.Contains(rec.Body.String(), "049000028911") || strings.Contains(rec.Body.String(), "MP-401") {
		t.Fatal("new variant must only inherit shared product fields")
	}
	if rec := send(owner, http.MethodPost, "/addproduct", url.Values{"family": {"COLA  RANGE"}, "variant": {"12 OZ"}, "name": {"Duplicate"}, "price": {"1"}}); rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "variant already exists") {
		t.Fatalf("duplicate variant status %d", rec.Code)
	}
	// A case of 24 with its own barcode; members can't add packs.
	pack := url.Values{"packId": {"0"}, "units": {"24"}, "packName": {"Case"}, "packPrice": {"30"}, "packWholesale": {"24"}, "packBarcodes": {"10049000028918"}}
	if rec := send(member, http.MethodPost, "/products/"+id+"/packs", pack); rec.Code != http.StatusForbidden {
		t.Fatalf("member pack: %d", rec.Code)
	}
	if rec := send(owner, http.MethodPost, "/products/"+id+"/packs", pack); rec.Code != http.StatusSeeOther {
		t.Fatalf("add pack: %d %s", rec.Code, rec.Body.String())
	}
	// Quantity price for singles.
	if rec := send(owner, http.MethodPost, "/products/"+id+"/tiers", url.Values{"pack": {"0"}, "tiers": {"10+ 1.25"}}); rec.Code != http.StatusSeeOther {
		t.Fatalf("tiers: %d %s", rec.Code, rec.Body.String())
	}
	if body := send(owner, http.MethodGet, "/products/lookup?code=10049000028918", nil).Body.String(); !strings.Contains(body, `"pack":"Case"`) {
		t.Fatalf("lookup pack barcode: %s", body)
	}

	// Edit with a stale version is a conflict; with the right one it's saved and logged.
	cola, _ = products.GetProduct(ctx, ws, cola.ID)
	edit := url.Values{"version": {cola.UpdatedAt.UTC().Format(time.RFC3339Nano)}, "name": {"Cola 12 oz can"}, "sku": {"COLA"},
		"barcodes": {"049000028911"}, "brand": {"Coca-Cola"}, "unit": {"can"}, "price": {"1.60"}, "wholesalePrice": {"1.10"},
		"cost": {"0.60"}, "status": {"active"}, "reorderLevel": {"24"}}
	stale := url.Values{}
	for k, v := range edit {
		stale[k] = v
	}
	stale.Set("version", time.Now().UTC().Format(time.RFC3339Nano))
	if rec := send(owner, http.MethodPost, "/products/"+id, stale); rec.Code != http.StatusConflict {
		t.Fatalf("stale edit: %d", rec.Code)
	}
	if rec := send(owner, http.MethodPost, "/products/"+id, edit); rec.Code != http.StatusSeeOther {
		t.Fatalf("edit: %d %s", rec.Code, rec.Body.String())
	}

	// Receive a delivery: 48 → 96.
	if rec := send(member, http.MethodPost, "/products/"+id+"/stock", url.Values{"reason": {"received"}, "quantity": {"48"}, "note": {"PO 77"}}); rec.Code != http.StatusSeeOther {
		t.Fatalf("receive: %d %s", rec.Code, rec.Body.String())
	}
	// The stock form preselects "received" only when opened from the
	// reorder list (?receive=1), and the receive link appears only when low.
	withReceive := send(owner, http.MethodGet, "/products/"+id+"?receive=1", nil).Body.String()
	if !strings.Contains(withReceive, `value="received" selected`) {
		t.Fatalf("receive=1 should preselect received")
	}
	plain := send(owner, http.MethodGet, "/products/"+id, nil).Body.String()
	if strings.Contains(plain, `value="received" selected`) || strings.Contains(plain, "Receive a delivery") {
		t.Fatalf("plain product page should not preselect or show the receive link at 96 in stock")
	}

	// A wholesale customer buys 2 cases and 12 singles.
	deli, err := customers.CreateCustomer(ctx, domain.Customer{WorkspaceID: ws, Company: "Deli", PriceLevel: domain.PriceLevelWholesale})
	if err != nil {
		t.Fatal(err)
	}
	cola, _ = products.GetProduct(ctx, ws, cola.ID)
	caseID := itoa(cola.Packs[0].ID)
	rec := send(owner, http.MethodPost, "/addorder", url.Values{
		"token": {"cat-1"}, "customer": {itoa(deli.ID)}, "action": {"save"},
		"product": {id, id}, "pack": {caseID, "0"}, "quantity": {"2", "12"}, "discount": {"", ""},
	})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("pack order: %d %s", rec.Code, rec.Body.String())
	}
	got, _ := orders.ListOrders(ctx, ws)
	o := got[0]
	// 2 cases × $24 wholesale + 12 cans × $1.10 wholesale (tier $1.25 isn't lower) = 61.20
	if o.Total != 61.2 || len(o.Items) != 2 || o.Items[0].PackUnits != 24 || o.Items[0].PriceNote != "Wholesale" || !strings.Contains(o.Items[0].Name, "Case") {
		t.Fatalf("pack order: %+v", o)
	}
	cola, _ = products.GetProduct(ctx, ws, cola.ID)
	if cola.StockQuantity != 96-48-12 {
		t.Fatalf("stock after pack sale: %d", cola.StockQuantity)
	}
	// Too many cases for the stock left (36 cans): refused, nothing taken.
	if rec := send(owner, http.MethodPost, "/addorder", url.Values{
		"token": {"cat-2"}, "customer": {itoa(deli.ID)}, "action": {"save"}, "product": {id}, "pack": {caseID}, "quantity": {"2"},
	}); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("over-stock pack order: %d", rec.Code)
	}

	// Cancel puts 60 cans back, with history.
	if rec := send(owner, http.MethodPost, "/orders/"+itoa(o.ID)+"/status", url.Values{"status": {"cancelled"}}); rec.Code != http.StatusSeeOther {
		t.Fatalf("cancel: %d", rec.Code)
	}
	page := html.UnescapeString(send(owner, http.MethodGet, "/products/"+id, nil).Body.String())
	for _, want := range []string{"Starting stock", "Received a delivery", "PO 77", "Sold", "Order cancelled", "+60", "−60",
		"Price $1.50 → $1.60", "Added Case (24 can) at $30.00", "Quantity prices for single can: 10+ $1.25", "Case"} {
		if !strings.Contains(page, want) {
			t.Errorf("product page missing %q", want)
		}
	}
	cola, _ = products.GetProduct(ctx, ws, cola.ID)
	if cola.StockQuantity != 96 {
		t.Fatalf("stock after cancel: %d", cola.StockQuantity)
	}
	// Members don't see cost.
	if page := send(member, http.MethodGet, "/products/"+id, nil).Body.String(); strings.Contains(page, "$0.60") {
		t.Error("members must not see cost")
	}
}
