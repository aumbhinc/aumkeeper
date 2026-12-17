package main

import (
	"context"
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
)

// Store menu (#926): the owner picks and orders links to their own store's
// pages in the draft; the preview shows them; the live store changes only
// when the draft is published; another workspace is never affected.
func TestStoreStudioNavigation(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	t.Setenv("BASE_URL", "https://aumkeeper.test")
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_store_studio_nav")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	owner := newAccount(t, ctx, pool, "studio-nav-owner@example.test")
	owner.Role = domain.RoleOwner
	member := owner
	member.Role = domain.RoleMember
	other := newAccount(t, ctx, pool, "studio-nav-other@example.test")
	other.Role = domain.RoleOwner
	ws := owner.Workspace.ID
	for _, s := range []repository.Storefront{
		{WorkspaceID: ws, Slug: "nav-shop", DisplayName: "Nav Shop", PickupAddress: "1 Main St", Enabled: true},
		{WorkspaceID: other.Workspace.ID, Slug: "nav-other", DisplayName: "Nav Other", PickupAddress: "2 Main St", Enabled: true},
	} {
		if err := repository.SaveStorefront(ctx, pool, s.WorkspaceID, s); err != nil {
			t.Fatal(err)
		}
	}

	studio := handlers.NewStoreStudioHandler(pool)
	preview := handlers.NewStorefrontPreviewHandler(pool, true)
	public := secureHandler(buildRoutes(render.NewRenderer(loadTemplates(t), false), pool), false)
	post := func(acct domain.Account, form url.Values) (int, string) {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/online-store/design", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Sec-Fetch-Site", "same-origin")
		rec := httptest.NewRecorder()
		asAccount(acct, studio).ServeHTTP(rec, req)
		return rec.Code, rec.Header().Get("Location")
	}
	get := func(h http.Handler, acct domain.Account, target string) string {
		t.Helper()
		rec := httptest.NewRecorder()
		asAccount(acct, h).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, target, nil))
		return rec.Body.String()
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
	const menu = `class="shop-nav"`

	// Saving a menu goes to the draft only.
	design := url.Values{"action": {"save"}, "revision": {"0"}, "section-hero": {"1"}, "section-pickup": {"2"}, "section-categories": {"3"}, "section-products": {"4"},
		"nav-home": {"2"}, "nav-label-home": {"Tamales & more"}, "nav-order": {"1"}, "nav-label-order": {""}}
	if code, loc := post(member, design); code != http.StatusForbidden {
		t.Fatalf("member save: %d %s", code, loc)
	}
	if code, loc := post(owner, design); code != http.StatusSeeOther || loc != "/online-store/design?done=saved" {
		t.Fatalf("save: %d %s", code, loc)
	}
	if strings.Contains(shop("nav-shop"), menu) {
		t.Fatal("saving a draft changed the live store")
	}

	// The preview shows the menu, in the owner's order, with escaped text,
	// and never links to the live cart or order pages.
	page := get(preview, owner, "/online-store/preview?draft=1")
	i, j := strings.Index(page, "Check my order"), strings.Index(page, "Tamales &amp; more")
	if !strings.Contains(page, menu) || i < 0 || j < 0 || i > j || strings.Contains(page, "Tamales & more") {
		t.Fatal("draft preview does not show the menu in order with escaped text")
	}
	if strings.Contains(page, "/shop/nav-shop") || strings.Contains(page, "/cart") || !strings.Contains(page, `href="/online-store/preview?draft=1"`) {
		t.Error("draft preview menu must stay inside the preview")
	}
	if strings.Contains(get(preview, owner, "/online-store/preview"), menu) {
		t.Error("the plain preview shows the draft menu")
	}
	if strings.Contains(get(preview, other, "/online-store/preview?draft=1"), "Tamales") {
		t.Error("another workspace sees the menu")
	}

	// The studio page shows the saved menu for editing.
	if body := get(studio, owner, "/online-store/design"); !strings.Contains(body, `value="Tamales &amp; more"`) {
		t.Error("the Studio page does not show the saved menu")
	}

	// Invalid menus are refused and change nothing.
	for name, bad := range map[string]url.Values{
		"markup":   {"nav-home": {"1"}, "nav-label-home": {"<b>Shop</b>"}},
		"too long": {"nav-home": {"1"}, "nav-label-home": {strings.Repeat("a", domain.MaxStoreNavLabelRunes+1)}},
		"position": {"nav-home": {"9"}},
	} {
		bad.Set("action", "save")
		bad.Set("revision", "1")
		bad.Set("section-products", "1")
		if _, loc := post(owner, bad); loc != "/online-store/design?error=invalid" {
			t.Errorf("%s: %s", name, loc)
		}
	}

	// Publishing makes the menu live, for this store only.
	if _, loc := post(owner, url.Values{"action": {"publish"}, "revision": {"1"}}); loc != "/online-store/design?done=published" {
		t.Fatalf("publish: %s", loc)
	}
	live := shop("nav-shop")
	if !strings.Contains(live, menu) || !strings.Contains(live, `href="/shop/nav-shop"`) || !strings.Contains(live, "Tamales &amp; more") {
		t.Error("the published menu is not live")
	}
	if other := shop("nav-other"); strings.Contains(other, menu) || strings.Contains(other, "Tamales") {
		t.Error("another store shows this store's menu")
	}
}
