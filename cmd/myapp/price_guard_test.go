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

// A selling price under the product's cost is not saved until the owner
// confirms it, on both the add and the edit forms (#435).
func TestBelowCostNeedsConfirmation(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_below_cost")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	repos := repository.New(pool)
	products := services.NewProductService(repository.NewProductRepository(repos))
	r := render.NewRenderer(loadTemplates(t), false)
	owner := newAccount(t, ctx, pool, "below-cost-owner@example.com")
	owner.Role = domain.RoleOwner
	mux := http.NewServeMux()
	mux.Handle("/addproduct", asAccount(owner, handlers.NewAddProductHandler(r, products)))
	post := func(target string, form url.Values) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, target, strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}
	base := url.Values{"sku": {"BC-1"}, "name": {"Oat milk"}, "unit": {"each"}, "status": {"active"}, "price": {"4.00"}, "cost": {"4.50"}}

	rec := post("/addproduct", base)
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "below what you pay") {
		t.Fatalf("below-cost price saved without confirmation: %d", rec.Code)
	}
	if list, _ := products.ListProducts(ctx, owner.Workspace.ID); len(list) != 0 {
		t.Fatal("product was created without confirmation")
	}

	confirmed := url.Values{}
	for k, v := range base {
		confirmed[k] = v
	}
	confirmed.Set("confirmBelowCost", "1")
	if rec := post("/addproduct", confirmed); rec.Code != http.StatusSeeOther {
		t.Fatalf("confirmed below-cost price: %d %s", rec.Code, rec.Body.String())
	}

	// Editing an existing product's prices is checked the same way.
	saved, err := products.CreateProductAs(ctx, domain.Product{WorkspaceID: owner.Workspace.ID, SKU: "BC-2", Name: "Bread", Unit: "each", Status: domain.ProductStatusActive, Price: 5, Cost: 4}, domain.User{})
	if err != nil {
		t.Fatal(err)
	}
	cur, err := products.GetProduct(ctx, owner.Workspace.ID, saved.ID)
	if err != nil {
		t.Fatal(err)
	}
	mux.Handle("/products/", asAccount(owner, handlers.NewProductsHandler(r, products)))
	edit := url.Values{"sku": {"BC-2"}, "name": {"Bread"}, "unit": {"each"}, "status": {"active"},
		"price": {"3.50"}, "cost": {"4.00"}, "version": {cur.UpdatedAt.Format("2006-01-02T15:04:05.999999999Z07:00")}}
	target := "/products/" + strconv.Itoa(saved.ID)
	rec = post(target, edit)
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "below what you pay") {
		t.Fatalf("edit below cost saved without confirmation: %d", rec.Code)
	}
	if after, _ := products.GetProduct(ctx, owner.Workspace.ID, saved.ID); after.Price != 5 {
		t.Fatalf("price changed without confirmation: %v", after.Price)
	}
	edit.Set("confirmBelowCost", "1")
	if rec := post(target, edit); rec.Code != http.StatusSeeOther {
		t.Fatalf("confirmed edit: %d %s", rec.Code, rec.Body.String())
	}
}
