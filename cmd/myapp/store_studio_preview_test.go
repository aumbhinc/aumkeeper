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
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
)

// Store Studio (#921–#923, #931): the owner previews a draft look; the live
// store keeps the published look until it is published, other workspaces
// and non-managers never see the draft, and nothing is orderable from it.
func TestStoreStudioDraftPreview(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	t.Setenv("BASE_URL", "https://aumkeeper.test")
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_store_studio")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	owner := newAccount(t, ctx, pool, "studio-owner@example.test")
	owner.Role = domain.RoleOwner
	member := owner
	member.Role = domain.RoleMember
	other := newAccount(t, ctx, pool, "studio-other@example.test")
	other.Role = domain.RoleOwner

	ws := owner.Workspace.ID
	if err := repository.SaveStorefront(ctx, pool, ws, repository.Storefront{WorkspaceID: ws, Slug: "studio-shop",
		DisplayName: "Studio Shop", PickupAddress: "1 Main St", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if err := repository.SaveStorefront(ctx, pool, other.Workspace.ID, repository.Storefront{WorkspaceID: other.Workspace.ID,
		Slug: "other-shop", DisplayName: "Other Shop", PickupAddress: "2 Main St", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	products := repository.NewProductRepository(repository.New(pool))
	p, err := products.Create(ctx, domain.Product{WorkspaceID: ws, SKU: "TAM", Name: "Tamal", Category: "Food",
		Unit: "each", StockQuantity: 5, Status: domain.ProductStatusActive}, domain.User{})
	if err != nil {
		t.Fatal(err)
	}
	if err := repository.SaveOnlinePublishing(ctx, pool, ws, p.ID, repository.OnlinePublishing{Published: true, PriceCents: 350, Pickup: true}); err != nil {
		t.Fatal(err)
	}

	preview := handlers.NewStorefrontPreviewHandler(pool, true)
	public := secureHandler(buildRoutes(render.NewRenderer(loadTemplates(t), false), pool), false)
	get := func(acct domain.Account, target string) *httptest.ResponseRecorder {
		t.Helper()
		rec := httptest.NewRecorder()
		asAccount(acct, preview).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, target, nil))
		return rec
	}
	shop := func(slug string) string {
		t.Helper()
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/shop/"+slug, nil)
		req.Host = "aumkeeper.test"
		public.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("/shop/%s: %d", slug, rec.Code)
		}
		return rec.Body.String()
	}
	order := func(page string, marks ...string) bool {
		last := -1
		for _, m := range marks {
			i := strings.Index(page, m)
			if i < last {
				return false
			}
			last = i
		}
		return true
	}

	// With no theme, the live page keeps today's look and order.
	live := shop("studio-shop")
	if strings.Contains(live, "data-accent") || strings.Contains(live, "data-type") || !order(live, "shop-intro-heading", `class="shop-search"`, "products-heading") {
		t.Fatal("default theme changed the live store")
	}

	// The owner saves a draft.
	draft := domain.StoreTheme{Accent: "forest", Type: "large", Hero: domain.StoreHero{Headline: "Tamales & atole", Subline: "Warm every morning"},
		SEO:      domain.StoreSEO{Title: "Draft search title", Description: "Draft search description"},
		Sections: domain.SectionOrder("hero", "products")}
	if _, err := repository.SaveStudioDraft(ctx, pool, ws, owner.User, draft, 0); err != nil {
		t.Fatal(err)
	}

	// The draft preview shows it, and cannot take orders.
	rec := get(owner, "/online-store/preview?draft=1")
	page := rec.Body.String()
	if rec.Code != http.StatusOK || !strings.Contains(page, `data-accent="forest"`) || !strings.Contains(page, `data-type="large"`) || !strings.Contains(page, "Draft preview") ||
		!strings.Contains(page, "Tamales &amp; atole") || !strings.Contains(page, "Warm every morning") || !strings.Contains(page, "Tamal") {
		t.Fatalf("draft preview: %d", rec.Code)
	}
	if !order(page, "Tamales &amp; atole", "products-heading") || strings.Contains(page, "shop-intro-heading") {
		t.Error("draft preview should follow the draft's section order and hide left-out sections")
	}
	if !strings.Contains(page, "<title>Preview: Draft search title</title>") || !strings.Contains(page, `name="description" content="Draft search description"`) {
		t.Error("draft preview should show the draft's search title and description")
	}
	if strings.Contains(page, `action="/shop/`) || strings.Contains(page, "/cart") || rec.Header().Get("X-Robots-Tag") != "noindex" {
		t.Error("draft preview must not be orderable or indexable")
	}

	// The plain preview, the live store and the other shop keep the
	// published look.
	for name, body := range map[string]string{
		"preview":    get(owner, "/online-store/preview").Body.String(),
		"live store": shop("studio-shop"),
		"other shop": shop("other-shop"),
	} {
		if strings.Contains(body, "data-accent") || strings.Contains(body, "data-type") || strings.Contains(body, "Tamales") || strings.Contains(body, "Draft preview") || strings.Contains(body, "Draft search") {
			t.Errorf("%s shows the draft", name)
		}
	}

	// Only managers, and only for their own workspace.
	if code := get(member, "/online-store/preview?draft=1").Code; code != http.StatusForbidden {
		t.Errorf("member draft preview: %d", code)
	}
	if body := get(other, "/online-store/preview?draft=1").Body.String(); strings.Contains(body, "Tamales") || strings.Contains(body, "forest") {
		t.Error("another workspace sees the draft")
	}

	// A published theme is what customers see.
	if _, err := pool.Exec(ctx, `UPDATE storefronts SET theme = '{"accent":"teal","hero":{"headline":"Now open"}}' WHERE workspace_id = $1`, ws); err != nil {
		t.Fatal(err)
	}
	live = shop("studio-shop")
	if !strings.Contains(live, `data-accent="teal"`) || !strings.Contains(live, "Now open") || strings.Contains(live, "Tamales") {
		t.Error("live store should render the published theme and not the draft")
	}
}
