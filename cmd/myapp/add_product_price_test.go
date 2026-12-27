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

// Products > Add product asks for a price (#1619): a price left empty was
// saved as 0 and the item then sold for free. 0 typed by the owner still
// means free, and editing a free product is unchanged.
func TestAddProductNeedsAPrice(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_add_product_price")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	products := services.NewProductService(repository.NewProductRepository(repository.New(pool)))
	r := render.NewRenderer(loadTemplates(t), false)
	owner := newAccount(t, ctx, pool, "add-price-owner@example.com")
	owner.Role = domain.RoleOwner
	mux := http.NewServeMux()
	mux.Handle("/addproduct", asAccount(owner, handlers.NewAddProductHandler(r, products)))
	mux.Handle("/products/", asAccount(owner, handlers.NewProductsHandler(r, products)))
	send := func(method, target string, form url.Values) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, target, strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}
	list := func() []domain.Product {
		t.Helper()
		ps, err := products.ListProducts(ctx, owner.Workspace.ID)
		if err != nil {
			t.Fatal(err)
		}
		return ps
	}

	for _, tc := range []struct{ name, price, status, want string }{
		{"empty", "", "active", "Enter the selling price, including 0.00 for a free item."},
		{"only spaces", "   ", "active", "Enter the selling price, including 0.00 for a free item."},
		{"draft", "", "draft", "Enter the selling price, including 0.00 for a free item."},
		{"decimal comma", "1,50", "active", "Enter an amount such as 12.50"},
	} {
		rec := send(http.MethodPost, "/addproduct", url.Values{
			"name": {"Honey cake"}, "price": {tc.price}, "stockQuantity": {"7"}, "status": {tc.status},
		})
		body := rec.Body.String()
		if rec.Code != http.StatusUnprocessableEntity {
			t.Fatalf("%s price: status %d, location %q, want 422", tc.name, rec.Code, rec.Header().Get("Location"))
		}
		// The message sits on the price field, which the page focuses
		// (record_form_focus), and what was typed is still there.
		for _, want := range []string{
			`aria-invalid="true" aria-describedby="price-error"`, `id="price-error">` + tc.want,
			`value="Honey cake"`, `value="7"`, `value="` + tc.status + `" selected`, `id="picture-again"`,
		} {
			if !strings.Contains(body, want) {
				t.Errorf("%s price: page missing %q", tc.name, want)
			}
		}
		if ps := list(); len(ps) != 0 {
			t.Fatalf("%s price: saved anyway: %+v", tc.name, ps)
		}
	}

	// A typed price is saved, 0 included. Stock may still be left empty here.
	for i, tc := range []struct {
		price string
		want  float64
	}{{"0.00", 0}, {"0", 0}, {"$1.50", 1.5}} {
		name := "Sample " + strconv.Itoa(i)
		rec := send(http.MethodPost, "/addproduct", url.Values{"name": {name}, "price": {tc.price}, "status": {"active"}})
		if rec.Code != http.StatusSeeOther {
			t.Fatalf("price %q: status %d, want 303", tc.price, rec.Code)
		}
		ps := list()
		if len(ps) != i+1 {
			t.Fatalf("price %q: %d products, want %d", tc.price, len(ps), i+1)
		}
		for _, p := range ps {
			if p.Name == name && p.Price != tc.want {
				t.Errorf("price %q saved as %v, want %v", tc.price, p.Price, tc.want)
			}
		}
	}

	// Editing a free product: the field comes filled in, and saving another
	// change asks for nothing more.
	var free domain.Product
	for _, p := range list() {
		if p.Name == "Sample 0" {
			free = p
		}
	}
	target := "/products/" + strconv.Itoa(free.ID)
	if body := send(http.MethodGet, target, nil).Body.String(); !strings.Contains(body, `name="price" form="detailsForm" inputmode="decimal" value="0.00"`) {
		t.Fatal("edit page does not fill in the free product's price")
	}
	rec := send(http.MethodPost, target, url.Values{
		"sku": {free.SKU}, "name": {"Free sample"}, "unit": {free.Unit}, "status": {"active"},
		"price": {"0.00"}, "cost": {"0.00"}, "version": {free.UpdatedAt.Format(time.RFC3339Nano)},
	})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("edit a free product: status %d %s", rec.Code, rec.Body.String())
	}
	if after, err := products.GetProduct(ctx, owner.Workspace.ID, free.ID); err != nil || after.Name != "Free sample" || after.Price != 0 {
		t.Fatalf("free product after edit: %+v (%v)", after, err)
	}

	current, err := products.GetProduct(ctx, owner.Workspace.ID, free.ID)
	if err != nil {
		t.Fatal(err)
	}
	form := url.Values{"sku": {free.SKU}, "name": {"Free sample"}, "unit": {free.Unit}, "status": {"active"}, "price": {"0.00"}, "cost": {"0.00"}, "version": {current.UpdatedAt.Format(time.RFC3339Nano)}, "madeToOrder": {"1"}, "confirmBelowCost": {"1"}}
	if r := send(http.MethodPost, target, form); r.Code != http.StatusUnprocessableEntity || !strings.Contains(r.Body.String(), `name="confirmFreeDish"`) {
		t.Fatalf("missing free dish confirmation: %d", r.Code)
	}
	form.Set("confirmFreeDish", "1")
	if r := send(http.MethodPost, target, form); r.Code != http.StatusSeeOther {
		t.Fatalf("confirmed conversion: %d", r.Code)
	}
	dish, err := products.GetProduct(ctx, owner.Workspace.ID, free.ID)
	if err != nil || !dish.MadeToOrder {
		t.Fatalf("conversion failed: %v", err)
	}
	form.Del("confirmFreeDish")
	form.Set("version", dish.UpdatedAt.Format(time.RFC3339Nano))
	form.Set("name", "Free sample renamed")
	if r := send(http.MethodPost, target, form); r.Code != http.StatusSeeOther {
		t.Fatalf("unrelated edit: %d", r.Code)
	}
}
