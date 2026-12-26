package main

import (
	"context"
	"html"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"aumkeeper/api/handlers"
	"aumkeeper/db"
	"aumkeeper/internal/domain"
)

// Products online opens for a store with thousands of finished products: a
// photo, stock and a price each (#1543). Comparing every name with every
// other took this many past the database's 15-second limit.
func TestPublishingOpensLargeCatalog(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_publishing_large")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	owner := newAccount(t, ctx, pool, "large-catalog@example.test")
	owner.Role = domain.RoleOwner
	ws := owner.Workspace.ID
	// Other shops come first and the statistics are refreshed before this one
	// fills up, as after an import: Postgres then expects no products here.
	for _, q := range []string{
		`INSERT INTO workspaces (name) SELECT 'Shop ' || n FROM generate_series(1, 10) n`,
		`INSERT INTO products (workspace_id, sku, name, price, stock_quantity, status)
			SELECT w.id, 'S' || n, 'Product ' || n, 5, 10, 'active' FROM workspaces w, generate_series(1, 200) n WHERE w.name LIKE 'Shop %'`,
		`INSERT INTO product_images (product_id, workspace_id, content_type, data, width, height)
			SELECT id, workspace_id, 'image/png', '\x00', 1, 1 FROM products`,
		`ANALYZE products, product_images`,
	} {
		if _, err := pool.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	for _, q := range []string{
		`INSERT INTO products (workspace_id, sku, name, price, stock_quantity, status)
			SELECT $1, 'L' || n, 'Product ' || n, 5, 10, 'active' FROM generate_series(1, 5000) n`,
		`INSERT INTO products (workspace_id, sku, name, price, stock_quantity, status)
			SELECT $1, 'TWIN', ' product 1 ', 5, 10, 'active'`,
		`INSERT INTO product_images (product_id, workspace_id, content_type, data, width, height)
			SELECT id, workspace_id, 'image/png', '\x00', 1, 1 FROM products WHERE workspace_id = $1`,
	} {
		if _, err := pool.Exec(ctx, q, ws); err != nil {
			t.Fatal(err)
		}
	}
	page := func(path string) string {
		t.Helper()
		start := time.Now()
		rec := httptest.NewRecorder()
		asAccount(owner, handlers.NewPublishingHandler(pool)).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if took := time.Since(start); rec.Code != http.StatusOK || took > 5*time.Second {
			t.Fatalf("%s: status %d after %s", path, rec.Code, took)
		}
		return rec.Body.String()
	}
	if !strings.Contains(page("/online-store/products"), "1 other product share this name") {
		t.Error("the page no longer points out a shared name")
	}
	// "More products" stays in the list being reviewed.
	next := regexp.MustCompile(`href="(\?after=\d+&amp;show=waiting)">More products`).FindStringSubmatch(page("/online-store/products?show=waiting"))
	if next == nil {
		t.Fatal("More products leaves the list of those not yet online")
	}
	if !strings.Contains(page("/online-store/products"+html.UnescapeString(next[1])), "Show all products") {
		t.Error("page 2 is no longer the list of those not yet online")
	}
}
