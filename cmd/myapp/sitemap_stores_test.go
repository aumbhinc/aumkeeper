package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"aumkeeper/db"
	"aumkeeper/internal/render"
)

// TestSitemapListsOnlyLiveStores (#1198): a published store appears in
// /sitemap.xml with its address and last change, so a new customer website
// can be found and verified without asking the owner for the link. A private
// store never appears.
func TestSitemapListsOnlyLiveStores(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_sitemap_stores")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	live := newAccount(t, ctx, pool, "sitemap-live@example.test")
	private := newAccount(t, ctx, pool, "sitemap-private@example.test")
	for _, s := range []struct {
		ws      int
		slug    string
		enabled bool
	}{{live.Workspace.ID, "sitemap-live-glass", true}, {private.Workspace.ID, "sitemap-private-shop", false}} {
		if _, err := pool.Exec(ctx, `INSERT INTO storefronts (workspace_id, slug, display_name, enabled) VALUES ($1,$2,$2,$3)`, s.ws, s.slug, s.enabled); err != nil {
			t.Fatal(err)
		}
	}
	h := buildRoutes(render.NewRenderer(loadTemplates(t), false), pool)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/sitemap.xml", nil))
	body := rec.Body.String()
	if rec.Code != http.StatusOK || !strings.Contains(body, "<loc>https://aumkeeper.com/about</loc>") {
		t.Fatalf("sitemap: %d", rec.Code)
	}
	if !strings.Contains(body, "<url><loc>https://aumkeeper.com/shop/sitemap-live-glass</loc><lastmod>") {
		t.Error("a published store is missing from the sitemap")
	}
	if strings.Contains(body, "sitemap-private-shop") {
		t.Error("a private store is listed in the sitemap")
	}
}
