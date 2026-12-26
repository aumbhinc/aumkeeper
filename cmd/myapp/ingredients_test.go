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

	"aumkeeper/api/handlers"
	"aumkeeper/db"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

// An owner lists what a dish uses; members and other businesses can't
// (#1529).
func TestIngredientsPage(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_ingredients")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	repos := repository.New(pool)
	products := repository.NewProductRepository(repos)
	h := handlers.NewProductsHandler(render.NewRenderer(loadTemplates(t), false), services.NewProductService(products))
	h.Ingredients = services.NewIngredientService(repository.NewDishIngredientRepository(repos))

	owner := newAccount(t, ctx, pool, "owner@example.com")
	owner.Role = domain.RoleOwner
	member := owner
	member.Role = domain.RoleMember
	other := newAccount(t, ctx, pool, "other@example.com")
	other.Role = domain.RoleOwner
	add := func(p domain.Product) int {
		t.Helper()
		p.WorkspaceID, p.Unit, p.Status = owner.Workspace.ID, "each", domain.ProductStatusActive
		made, err := products.Create(ctx, p, owner.User)
		if err != nil {
			t.Fatal(err)
		}
		return made.ID
	}
	dish := add(domain.Product{SKU: "MEAL", Name: "Two piece meal", Price: 10, Cost: 4, MadeToOrder: true})
	piece := add(domain.Product{SKU: "PIECE", Name: "<b>Chicken</b> piece", Price: 3, Cost: 1.10, StockQuantity: 10})

	page := fmt.Sprintf("/products/%d/ingredients", dish)
	do := func(acct domain.Account, method, target string, form url.Values) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, target, strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		asAccount(acct, h).ServeHTTP(rec, req)
		return rec
	}
	use := func(units string) url.Values {
		return url.Values{"ingredient": {fmt.Sprint(piece)}, "units": {units}}
	}

	if body := do(owner, http.MethodGet, page+"?q=chicken", nil).Body.String(); !strings.Contains(body, "Nothing yet") || !strings.Contains(body, "&lt;b&gt;Chicken") || strings.Contains(body, "<b>Chicken") {
		t.Error("the search should offer the piece, escaped")
	}
	for _, bad := range []string{"", "0", "-1", "1.5", "1001", "two"} {
		if rec := do(owner, http.MethodPost, page, use(bad)); rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "whole number") {
			t.Errorf("units %q: %d", bad, rec.Code)
		}
	}
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		if rec := do(member, method, page, use("2")); rec.Code != http.StatusForbidden {
			t.Errorf("member %s: %d", method, rec.Code)
		}
		if rec := do(other, method, page, use("2")); rec.Code != http.StatusNotFound {
			t.Errorf("another business %s: %d", method, rec.Code)
		}
	}
	if loc := do(owner, http.MethodPost, page, use("2")).Header().Get("Location"); loc != page+"?msg=saved" {
		t.Fatalf("add: %q", loc)
	}
	if body := do(owner, http.MethodGet, page, nil).Body.String(); !strings.Contains(body, "$2.20 for one dish") {
		t.Error("the page should show what one dish costs")
	}
	detail := fmt.Sprintf("/products/%d", dish)
	if body := do(owner, http.MethodGet, detail, nil).Body.String(); !strings.Contains(body, "It uses 1 tracked ingredient:") {
		t.Error("the product page should say its ingredients are tracked")
	}
	if body := do(member, http.MethodGet, detail, nil).Body.String(); strings.Contains(body, page) {
		t.Error("a member should not be sent to a page they can't open")
	}
	remove := use("2")
	remove.Set("remove", "1")
	do(owner, http.MethodPost, page, remove)
	if body := do(owner, http.MethodGet, page, nil).Body.String(); !strings.Contains(body, "Nothing yet") {
		t.Error("the ingredient should be gone")
	}
}
