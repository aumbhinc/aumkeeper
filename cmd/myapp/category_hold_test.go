package main

import (
	"context"
	"fmt"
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

// Changing one product's category can't let "publish everything" take a
// product online that its category keeps back, until the owner agrees (#1703).
func TestOneCategoryEditKeepsTheHold(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_category_hold")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	products := services.NewProductService(repository.NewProductRepository(repository.New(pool)))
	h := handlers.NewProductsHandler(render.NewRenderer(loadTemplates(t), false), products)
	h.Online = pool
	owner := newAccount(t, ctx, pool, "owner@hold.test")
	owner.Role = domain.RoleOwner
	member := owner
	member.Role = domain.RoleMember
	ws := owner.Workspace.ID

	add := func(ws int, name, category string) int {
		t.Helper()
		p, err := products.CreateProduct(ctx, domain.Product{WorkspaceID: ws, Name: name, Category: category, Price: 9, StockQuantity: 5, Status: domain.ProductStatusActive})
		if err != nil {
			t.Fatal(err)
		}
		return p.ID
	}
	pyramid := 0
	for _, n := range []string{"Marlboro Red", "Marlboro Gold", "Marlboro Menthol", "Pyramid Red 100"} {
		pyramid = add(ws, n, "TOB")
	}
	pretzels := add(ws, "Pretzels", "Snacks")
	// Another business's catalog is not read.
	other := newAccount(t, ctx, pool, "other@hold.test")
	for i := range 20 {
		add(other.Workspace.ID, fmt.Sprintf("Pretzels %d", i), "TOB")
	}

	save := func(acct domain.Account, id int, category string, more url.Values) (int, string) {
		t.Helper()
		p, err := products.GetProduct(ctx, ws, id)
		if err != nil {
			t.Fatal(err)
		}
		form := url.Values{"version": {p.UpdatedAt.UTC().Format(time.RFC3339Nano)}, "name": {p.Name}, "sku": {p.SKU}, "unit": {p.Unit},
			"price": {"9.00"}, "status": {p.Status}, "category": {category}}
		for k, v := range more {
			form[k] = v
		}
		req := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/products/%d", id), strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		asAccount(acct, h).ServeHTTP(rec, req)
		return rec.Code, html.UnescapeString(rec.Body.String())
	}
	category := func(id int) string {
		t.Helper()
		p, err := products.GetProduct(ctx, ws, id)
		if err != nil {
			t.Fatal(err)
		}
		return p.Category
	}
	online := func(id int) (on bool) {
		t.Helper()
		if err := pool.QueryRow(ctx, `SELECT online_published FROM products WHERE id = $1`, id).Scan(&on); err != nil {
			t.Fatal(err)
		}
		return on
	}

	code, page := save(owner, pyramid, "Counter", nil)
	if code != http.StatusUnprocessableEntity || !strings.Contains(page, "leaves out Pyramid Red 100, because") || !strings.Contains(page, `name="confirmRelease"`) || !strings.Contains(page, `value="Counter"`) {
		t.Errorf("moved out of the held category: %d, or the page doesn't ask and keep what was typed", code)
	}
	if code, page := save(member, pyramid, "Counter", url.Values{"confirmRelease": {"1"}}); code != http.StatusForbidden || !strings.Contains(page, "Ask an owner or admin") || strings.Contains(page, `name="confirmRelease"`) {
		t.Errorf("a member released it: %d", code)
	}
	if c := category(pyramid); c != "TOB" {
		t.Fatalf("saved without agreeing: %q", c)
	}
	if _, err := repository.PublishCatalog(ctx, pool, ws); err != nil {
		t.Fatal(err)
	}
	if online(pyramid) || !online(pretzels) {
		t.Fatal("publishing everything should take the pretzels and leave Pyramid Red 100")
	}
	// An edit that releases nothing never asks.
	if code, _ := save(owner, pretzels, "Salty snacks", nil); code != http.StatusSeeOther {
		t.Errorf("an ordinary category change: %d", code)
	}
	if code, _ := save(member, pyramid, "TOB", url.Values{"description": {"100s"}}); code != http.StatusSeeOther {
		t.Errorf("another field: %d", code)
	}
	// Agreed to, it is saved, and the owner's choice holds.
	if code, _ := save(owner, pyramid, "Counter", url.Values{"confirmRelease": {"1"}}); code != http.StatusSeeOther || category(pyramid) != "Counter" {
		t.Errorf("agreed: %d, category %q", code, category(pyramid))
	}
}
