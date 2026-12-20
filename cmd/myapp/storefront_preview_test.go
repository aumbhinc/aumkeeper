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
)

// #391: saving store details never makes a store public; the owner
// previews it as a customer while it is private, then puts it live or
// makes it private with explicit actions. A preview only ever shows the
// owner's own store, and nothing can be ordered from it.
func TestStorefrontDraftPreviewAndPublish(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	// Public shop pages only answer on the app's own host.
	t.Setenv("BASE_URL", "https://aumkeeper.test")
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_storefront_preview")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	owner := newAccount(t, ctx, pool, "preview-owner@example.test")
	owner.Role = domain.RoleOwner
	other := newAccount(t, ctx, pool, "preview-other@example.test")
	other.Role = domain.RoleOwner
	member := owner
	member.Role = domain.RoleMember

	settings := handlers.NewMerchantStoreHandler(pool, "")
	preview := handlers.NewStorefrontPreviewHandler(pool, false)
	previewMux := http.NewServeMux()
	previewMux.Handle("GET /online-store/preview", preview)
	previewMux.Handle("GET /online-store/preview/photo/{id}", preview)
	public := secureHandler(buildRoutes(render.NewRenderer(loadTemplates(t), false), pool), false)

	post := func(acct domain.Account, form url.Values) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/online-store", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Sec-Fetch-Site", "same-origin")
		rec := httptest.NewRecorder()
		asAccount(acct, settings).ServeHTTP(rec, req)
		return rec
	}
	get := func(acct domain.Account, h http.Handler, target string) *httptest.ResponseRecorder {
		t.Helper()
		rec := httptest.NewRecorder()
		asAccount(acct, h).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, target, nil))
		return rec
	}
	publicGet := func(target string) int {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, target, nil)
		req.Host = "aumkeeper.test"
		public.ServeHTTP(rec, req)
		return rec.Code
	}
	isLive := func() bool {
		t.Helper()
		s, err := repository.OwnerStorefront(ctx, pool, owner.Workspace.ID)
		if err != nil {
			t.Fatal(err)
		}
		return s.Enabled
	}

	// Opening the page creates the store automatically (#1205), private,
	// with a web address made from the business name. Saving details, even
	// with the old "enabled" field sent, keeps it private.
	if page := get(owner, settings, "/online-store").Body.String(); strings.Contains(page, `name="enabled"`) || !strings.Contains(page, "Private: only you can see your store") {
		t.Error("new store page should show an automatic private store and no publish checkbox in the details form")
	}
	if isLive() {
		t.Fatal("the automatic store must start private")
	}
	details := url.Values{"name": {"Corner Shop"}, "slug": {"corner-shop"}, "email": {"hi@corner.test"}, "enabled": {"yes"}}
	if rec := post(owner, details); rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/online-store?saved=1" {
		t.Fatalf("save details: %d %q", rec.Code, rec.Header().Get("Location"))
	}
	if isLive() {
		t.Fatal("saving a new store's details made it public")
	}
	if code := publicGet("/shop/corner-shop"); code != http.StatusNotFound {
		t.Errorf("private store is public: %d", code)
	}
	page := get(owner, settings, "/online-store?saved=1").Body.String()
	for _, want := range []string{"Private: only you can see your store", "/shop/corner-shop", "No products are for sale online yet", "Preview as a customer", "Put my store live", "has not changed"} {
		if !strings.Contains(page, want) {
			t.Errorf("private store page missing %q", want)
		}
	}

	// Publish a product with a picture, and one for the other business.
	products := repository.NewProductRepository(repository.New(pool))
	addProduct := func(ws int, name string) int {
		t.Helper()
		p, err := products.Create(ctx, domain.Product{WorkspaceID: ws, SKU: name, Name: name, Category: "Grocery",
			Unit: "each", StockQuantity: 5, Status: domain.ProductStatusActive}, domain.User{})
		if err != nil {
			t.Fatal(err)
		}
		if err := repository.SaveOnlinePublishing(ctx, pool, ws, p.ID, repository.OnlinePublishing{Published: true, PriceCents: 450, Pickup: true}); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `INSERT INTO product_images (product_id, workspace_id, content_type, data, width, height, thumb)
			VALUES ($1, $2, 'image/png', 'full', 1, 1, 'small')`, p.ID, ws); err != nil {
			t.Fatal(err)
		}
		return p.ID
	}
	bagel := addProduct(owner.Workspace.ID, "Bagel")
	secret := addProduct(other.Workspace.ID, "Other shop secret")

	// The preview shows the private store as customers would see it,
	// with its own picture route and no cart.
	rec := get(owner, previewMux, "/online-store/preview")
	page = rec.Body.String()
	if rec.Code != http.StatusOK || !strings.Contains(page, "Bagel") || !strings.Contains(page, "$4.50") || !strings.Contains(page, "Only you can see this") {
		t.Fatalf("preview of a private store: %d", rec.Code)
	}
	if strings.Contains(page, "Other shop secret") || strings.Contains(page, `action="/shop/`) || strings.Contains(page, "/cart") {
		t.Error("preview must show only this store and must not link to a cart")
	}
	if !strings.Contains(page, "/online-store/preview/photo/"+strconv.Itoa(bagel)) {
		t.Error("preview should load pictures through the preview route")
	}
	if code := get(owner, previewMux, "/online-store/preview/photo/"+strconv.Itoa(bagel)).Code; code != http.StatusOK {
		t.Errorf("own picture in preview: %d", code)
	}
	if code := publicGet("/shop/corner-shop/photo/" + strconv.Itoa(bagel)); code != http.StatusNotFound {
		t.Errorf("private store's picture is public: %d", code)
	}

	// Only managers, and only their own workspace.
	if code := get(member, previewMux, "/online-store/preview").Code; code != http.StatusForbidden {
		t.Errorf("member preview: %d", code)
	}
	if code := get(owner, previewMux, "/online-store/preview/photo/"+strconv.Itoa(secret)).Code; code != http.StatusNotFound {
		t.Errorf("another workspace's picture through preview: %d", code)
	}
	if code := get(other, previewMux, "/online-store/preview").Code; code != http.StatusSeeOther {
		t.Errorf("preview with no store should go to settings: %d", code)
	}
	if code := post(member, url.Values{"action": {"publish"}}).Code; code != http.StatusForbidden {
		t.Errorf("member publish: %d", code)
	}

	// Explicit publish, confirmed on the page.
	if loc := post(owner, url.Values{"action": {"publish"}}).Header().Get("Location"); loc != "/online-store?saved=live" {
		t.Fatalf("publish: %q", loc)
	}
	if !isLive() || publicGet("/shop/corner-shop") != http.StatusOK || publicGet("/shop/corner-shop/photo/"+strconv.Itoa(bagel)) != http.StatusOK {
		t.Fatal("store and its pictures should be public after publishing")
	}
	page = get(owner, settings, "/online-store?saved=live").Body.String()
	for _, want := range []string{"Your store is live", "Live: customers can see your store", "1 product for sale online", "Make store private", "View live store"} {
		if !strings.Contains(page, want) {
			t.Errorf("live store page missing %q", want)
		}
	}

	// Saving details keeps a live store live, even without the old field.
	delete(details, "enabled")
	details.Set("name", "Corner Shop & Deli")
	if rec := post(owner, details); rec.Code != http.StatusSeeOther {
		t.Fatalf("save live store details: %d", rec.Code)
	}
	if !isLive() {
		t.Fatal("saving details took a live store down")
	}

	// Explicit make-private.
	if loc := post(owner, url.Values{"action": {"unpublish"}}).Header().Get("Location"); loc != "/online-store?saved=private" {
		t.Fatalf("make private: %q", loc)
	}
	if isLive() || publicGet("/shop/corner-shop") != http.StatusNotFound {
		t.Fatal("store should be hidden after making it private")
	}
	if !strings.Contains(get(owner, settings, "/online-store?saved=private").Body.String(), "Your store is now private") {
		t.Error("make-private should be confirmed")
	}

	// Publishing before a store exists does nothing.
	if loc := post(other, url.Values{"action": {"publish"}}).Header().Get("Location"); loc != "/online-store" {
		t.Errorf("publish with no store: %q", loc)
	}
	if _, err := repository.OwnerStorefront(ctx, pool, other.Workspace.ID); err == nil {
		t.Error("publish created a store")
	}
}
