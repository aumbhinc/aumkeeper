package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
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
	start := time.Now()
	rec := httptest.NewRecorder()
	asAccount(owner, handlers.NewPublishingHandler(pool)).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/online-store/products", nil))
	if took := time.Since(start); rec.Code != http.StatusOK || took > 5*time.Second {
		t.Fatalf("status %d after %s", rec.Code, took)
	}
	if !strings.Contains(rec.Body.String(), "1 other product share this name") {
		t.Error("the page no longer points out a shared name")
	}
}
