package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"aumkeeper/api/handlers"
	"aumkeeper/db"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
)

// The review lists missing store details and products that cannot be
// ordered for pickup, using only the signed-in business's own data.
func TestCatalogReviewStoreAndAvailability(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_catalog_store_review")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	owner := newAccount(t, ctx, pool, "store-review-owner@example.test")
	owner.Role = domain.RoleOwner
	other := newAccount(t, ctx, pool, "store-review-other@example.test")
	other.Role = domain.RoleOwner
	products := repository.NewProductRepository(repository.New(pool))
	add := func(a domain.Account, name, sku string) int {
		t.Helper()
		p, err := products.Create(ctx, domain.Product{WorkspaceID: a.Workspace.ID, Name: name, SKU: sku, Price: 5, Status: "active"}, a.User)
		if err != nil {
			t.Fatal(err)
		}
		return p.ID
	}
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	get := func(a domain.Account) string {
		t.Helper()
		rec := httptest.NewRecorder()
		asAccount(a, handlers.NewPublishingHandler(pool)).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/online-store/products", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET: %d", rec.Code)
		}
		return rec.Body.String()
	}
	has := func(body, want string, present bool) {
		t.Helper()
		if strings.Contains(body, want) != present {
			t.Errorf("page contains %q = %v, want %v", want, !present, present)
		}
	}

	// The other business has a store with no address or contact, and a
	// published product that cannot be ordered. None of it is ours.
	exec(`INSERT INTO storefronts (workspace_id, slug, display_name, enabled, pickup_paused) VALUES ($1,'other-shop','Other',true,true)`, other.Workspace.ID)
	otherProduct := add(other, "Theirs", "T1")
	exec(`UPDATE products SET online_published=true, online_pickup=false WHERE id=$1`, otherProduct)

	// Missing: we have no store yet.
	body := get(owner)
	has(body, "isnYour store isn't set up yet#39;t set up yet", true)
	has(body, "No pickup address", false)
	has(body, "Pickup orders are paused", false)
	has(body, "Not offered for pickup", false)

	// Missing: a store with no address and no contact details.
	exec(`INSERT INTO storefronts (workspace_id, slug, display_name, enabled) VALUES ($1,'our-shop','Ours',false)`, owner.Workspace.ID)
	body = get(owner)
	has(body, "isnYour store isn't set up yet#39;t set up yet", false)
	has(body, "No pickup address", true)
	has(body, "No phone or email", true)
	has(body, `href="/online-store#store-details"`, true)
	has(body, "Pickup orders are paused", false)

	// Present: address and a phone are enough to clear both.
	exec(`UPDATE storefronts SET pickup_address='1 Main St', public_phone='555 0100' WHERE workspace_id=$1`, owner.Workspace.ID)
	body = get(owner)
	has(body, "No pickup address", false)
	has(body, "No phone or email", false)
	has(body, "Your store", false)

	// A paused store is flagged, and resuming clears it.
	exec(`UPDATE storefronts SET pickup_paused=true WHERE workspace_id=$1`, owner.Workspace.ID)
	has(get(owner), "Pickup orders are paused", true)
	exec(`UPDATE storefronts SET pickup_paused=false WHERE workspace_id=$1`, owner.Workspace.ID)
	has(get(owner), "Pickup orders are paused", false)

	// Availability: a published product without pickup is blocked and
	// counted once; the other business's identical product is not counted.
	ours := add(owner, "Ours", "O1")
	exec(`UPDATE products SET online_published=true, online_pickup=false WHERE id=$1`, ours)
	body = get(owner)
	has(body, "Not offered for pickup", true)
	has(body, `href="#product-`, true)
	has(body, "1 in your catalog can&#39;t be sold yet", true)
	has(body, "Theirs", false)

	exec(`UPDATE products SET online_pickup=true WHERE id=$1`, ours)
	has(get(owner), "Not offered for pickup", false)
}
