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
	"time"

	"aumkeeper/api/handlers"
	"aumkeeper/db"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

// A product with units on hand can't become made to order (#1433), and none
// can while the release that brings it rolls out.
func TestMadeToOrderSafeguards(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "made_to_order_safeguards")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	owner := newAccount(t, ctx, pool, "owner@safeguards.example")
	owner.Role = domain.RoleOwner
	renderer := render.NewRenderer(loadTemplates(t), false)
	svc := services.NewProductService(repository.NewProductRepository(repository.New(pool)))
	add := asAccount(owner, handlers.NewAddProductHandler(renderer, svc))
	pages := asAccount(owner, handlers.NewProductsHandler(renderer, svc))
	send := func(h http.Handler, method, path string, form url.Values) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, "https://app.test"+path, strings.NewReader(form.Encode()))
		if method == http.MethodPost {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	soup, err := svc.CreateProduct(ctx, domain.Product{WorkspaceID: owner.Workspace.ID, Name: "Soup", Price: 5, Cost: 2, StockQuantity: 97})
	if err != nil {
		t.Fatal(err)
	}
	path := "/products/" + strconv.Itoa(soup.ID)
	save := func(made bool) *httptest.ResponseRecorder {
		t.Helper()
		p, err := svc.GetProduct(ctx, owner.Workspace.ID, soup.ID)
		if err != nil {
			t.Fatal(err)
		}
		form := url.Values{"sku": {p.SKU}, "name": {p.Name}, "price": {"5.00"}, "cost": {"2.00"}, "status": {p.Status},
			"reorderLevel": {"0"}, "version": {p.UpdatedAt.Format(time.RFC3339Nano)}}
		if made {
			form.Set("madeToOrder", "1")
		}
		return send(pages, http.MethodPost, path, form)
	}
	state := func() (tracked bool, units int) {
		t.Helper()
		if err := pool.QueryRow(ctx, `SELECT track_stock, stock_quantity FROM products WHERE id = $1`, soup.ID).Scan(&tracked, &units); err != nil {
			t.Fatal(err)
		}
		return tracked, units
	}
	const box = `name="madeToOrder"`

	if rec := save(true); rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "There are still 97 on hand.") {
		t.Errorf("with 97 on hand: status %d", rec.Code)
	}
	if tracked, units := state(); !tracked || units != 97 {
		t.Fatalf("a refused change: tracked %v, %d units", tracked, units)
	}
	if rec := save(false); rec.Code != http.StatusSeeOther {
		t.Errorf("other details can still be saved: status %d", rec.Code)
	}
	if _, err := svc.AdjustStock(ctx, owner.Workspace.ID, soup.ID, services.StockChange{Reason: domain.StockDamaged, Quantity: 97}, owner.User); err != nil {
		t.Fatal(err)
	}

	// Held: not offered, and refused if it is sent anyway.
	domain.HoldDishes(true)
	t.Cleanup(func() { domain.HoldDishes(false) })
	for _, p := range []string{path, "/addproduct"} {
		h := pages
		if p == "/addproduct" {
			h = add
		}
		if rec := send(h, http.MethodGet, p, nil); rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), box) {
			t.Errorf("%s offers made to order while it is held (status %d)", p, rec.Code)
		}
	}
	if rec := save(true); rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "opens with the next update") {
		t.Errorf("held, existing product: status %d", rec.Code)
	}
	if rec := send(add, http.MethodPost, "/addproduct", url.Values{"name": {"Wings"}, "price": {"9.00"}, "status": {"active"}, "madeToOrder": {"1"}}); rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "opens with the next update") {
		t.Errorf("held, new product: status %d", rec.Code)
	}
	if tracked, _ := state(); !tracked {
		t.Fatal("made to order while it is held")
	}

	// Open, and nothing on hand.
	domain.HoldDishes(false)
	if body := send(pages, http.MethodGet, path, nil).Body.String(); !strings.Contains(body, box) {
		t.Error("the product page should offer made to order")
	}
	if rec := save(true); rec.Code != http.StatusSeeOther {
		t.Errorf("with none on hand: status %d", rec.Code)
	}
	if tracked, units := state(); tracked || units != 0 {
		t.Errorf("tracked %v, %d units, want made to order and 0", tracked, units)
	}
	// Units that come back later, from a sale made before, aren't forgotten.
	const left = "from before are still in your inventory value"
	if body := send(pages, http.MethodGet, path, nil).Body.String(); strings.Contains(body, left) {
		t.Error("nothing is left, so nothing to say")
	}
	if _, err := pool.Exec(ctx, `UPDATE products SET stock_quantity = 2 WHERE id = $1`, soup.ID); err != nil {
		t.Fatal(err)
	}
	if body := send(pages, http.MethodGet, path, nil).Body.String(); !strings.Contains(body, left) {
		t.Error("two units came back, and the page doesn't say so")
	}
	// Holding it again leaves a dish as it is.
	domain.HoldDishes(true)
	if rec := save(true); rec.Code != http.StatusSeeOther {
		t.Errorf("saving a dish while it is held: status %d", rec.Code)
	}
	if tracked, _ := state(); tracked {
		t.Error("holding must not change a dish")
	}
}
