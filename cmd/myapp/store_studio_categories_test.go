package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"sort"
	"strings"
	"testing"

	"aumkeeper/api/handlers"
	"aumkeeper/db"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
)

// Store Studio category order and visibility (#927): saved in the draft
// only, shown by the draft preview, scoped to the owner's own workspace,
// escaped, and live for customers only after publishing.
func TestStoreStudioCategories(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	t.Setenv("BASE_URL", "https://aumkeeper.test")
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_store_studio_categories")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	owner := newAccount(t, ctx, pool, "studio-cat-owner@example.test")
	owner.Role = domain.RoleOwner
	member := owner
	member.Role = domain.RoleMember
	other := newAccount(t, ctx, pool, "studio-cat-other@example.test")
	other.Role = domain.RoleOwner
	ws := owner.Workspace.ID
	for _, a := range []struct {
		ws         int
		slug, name string
	}{{ws, "cat-shop", "Cat Shop"}, {other.Workspace.ID, "cat-other", "Cat Other"}} {
		if err := repository.SaveStorefront(ctx, pool, a.ws, repository.Storefront{WorkspaceID: a.ws, Slug: a.slug,
			DisplayName: a.name, PickupAddress: "1 Main St", Enabled: true}); err != nil {
			t.Fatal(err)
		}
	}
	products := repository.NewProductRepository(repository.New(pool))
	add := func(wsID int, sku, category string) {
		t.Helper()
		p, err := products.Create(ctx, domain.Product{WorkspaceID: wsID, SKU: sku, Name: "Item " + sku, Category: category,
			Unit: "each", StockQuantity: 5, Status: domain.ProductStatusActive}, domain.User{})
		if err != nil {
			t.Fatal(err)
		}
		if err := repository.SaveOnlinePublishing(ctx, pool, wsID, p.ID, repository.OnlinePublishing{Published: true, PriceCents: 350, Pickup: true}); err != nil {
			t.Fatal(err)
		}
	}
	add(ws, "A1", "Bakery")
	add(ws, "D1", "Drinks")
	add(ws, "P1", "Produce")
	add(other.Workspace.ID, "S1", "Secret Category")
	add(other.Workspace.ID, "S2", "Another Secret")

	studio := handlers.NewStoreStudioHandler(pool)
	preview := handlers.NewStorefrontPreviewHandler(pool, true)
	public := secureHandler(buildRoutes(render.NewRenderer(loadTemplates(t), false), pool), false)
	get := func(acct domain.Account, h http.Handler, target string) (int, string) {
		t.Helper()
		rec := httptest.NewRecorder()
		asAccount(acct, h).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, target, nil))
		return rec.Code, rec.Body.String()
	}
	post := func(acct domain.Account, form url.Values) (int, string) {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/online-store/design", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Sec-Fetch-Site", "same-origin")
		rec := httptest.NewRecorder()
		asAccount(acct, studio).ServeHTTP(rec, req)
		return rec.Code, rec.Header().Get("Location")
	}
	shop := func() string {
		t.Helper()
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/shop/cat-shop", nil)
		req.Host = "aumkeeper.test"
		public.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("/shop/cat-shop: %d", rec.Code)
		}
		return rec.Body.String()
	}
	options := func(page string) []string {
		// The category names the page lists, in page order.
		var out []string
		for _, c := range []string{"Bakery", "Drinks", "Produce"} {
			if strings.Contains(page, ">"+c+"<") {
				out = append(out, c)
			}
		}
		sort.SliceStable(out, func(a, b int) bool { return strings.Index(page, ">"+out[a]+"<") < strings.Index(page, ">"+out[b]+"<") })
		return out
	}

	// The Studio page lists this store's categories and nobody else's.
	code, page := get(owner, studio, "/online-store/design")
	if code != http.StatusOK || !strings.Contains(page, `name="cat_name" value="Bakery"`) {
		t.Fatalf("studio page: %d", code)
	}
	if strings.Contains(page, "Secret Category") || strings.Contains(page, "Another Secret") {
		t.Fatal("the Studio lists another workspace's categories")
	}

	// Save a draft: Produce first, Drinks hidden. Forged names are dropped.
	form := url.Values{"action": {"save"}, "revision": {"0"},
		"section-hero": {"1"}, "section-pickup": {"2"}, "section-categories": {"3"}, "section-products": {"4"},
		"cat_name": {"Bakery", "Drinks", "Produce", "Secret Category", `<b>x</b>`},
		"cat_pos":  {"2", "0", "1", "1", "1"}}
	if c, loc := post(member, form); c != http.StatusForbidden {
		t.Fatalf("member save: %d %s", c, loc)
	}
	if _, loc := post(owner, form); loc != "/online-store/design?done=saved" {
		t.Fatalf("save: %s", loc)
	}
	d, err := repository.LoadStudioDraft(ctx, pool, ws)
	if err != nil {
		t.Fatal(err)
	}
	if got := d.Theme.Categories.Order(); strings.Join(got, "|") != "Produce|Bakery" || strings.Join(d.Theme.Categories.Hidden(), "|") != "Drinks" {
		t.Fatalf("draft categories = %q", d.Theme.Categories)
	}

	// Invalid input changes nothing.
	bad := url.Values{"action": {"save"}, "revision": {"1"}, "section-products": {"1"},
		"cat_name": {"Bakery"}, "cat_pos": {"9"}}
	if _, loc := post(owner, bad); loc != "/online-store/design?error=invalid" {
		t.Fatalf("invalid save: %s", loc)
	}

	// The draft preview shows the change; the plain preview and the live
	// store are unchanged and still list every category.
	_, draftPage := get(owner, preview, "/online-store/preview?draft=1")
	if got := options(draftPage); strings.Join(got, "|") != "Produce|Bakery" {
		t.Fatalf("draft preview categories = %v", got)
	}
	_, plain := get(owner, preview, "/online-store/preview")
	live := shop()
	if strings.Join(options(live), "|") != "Bakery|Drinks|Produce" || strings.Join(options(plain), "|") != "Bakery|Drinks|Produce" {
		t.Fatalf("live store or plain preview changed: %v", options(live))
	}
	if !strings.Contains(draftPage, "Item D1") {
		t.Error("hiding a category must not hide its products")
	}
	if _, theirs := get(other, preview, "/online-store/preview?draft=1"); strings.Contains(theirs, "Produce") || strings.Contains(theirs, "Bakery") {
		t.Error("another workspace sees this draft or its categories")
	}

	// Publishing makes it live for customers.
	if _, loc := post(owner, url.Values{"action": {"publish"}, "revision": {"1"}}); loc != "/online-store/design?done=published" {
		t.Fatalf("publish: %s", loc)
	}
	live = shop()
	if strings.Join(options(live), "|") != "Produce|Bakery" || !strings.Contains(live, "Item D1") {
		t.Fatalf("published categories = %v", options(live))
	}
}
