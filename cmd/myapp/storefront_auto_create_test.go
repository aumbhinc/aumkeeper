package main

import (
	"context"
	"net/http"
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
)

// TestStorefrontAutoCreate covers zero-friction onboarding (#1205): opening
// the online store creates a private store with a web address made from
// the business name, and one tap puts it live even before a pickup address
// is added, with checkout off until there is one.
func TestStorefrontAutoCreate(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	t.Setenv("BASE_URL", "https://app.test")
	t.Setenv("STOREFRONT_BASE_DOMAIN", "")
	t.Setenv("STOREFRONT_ORDERS_ENABLED", "true")
	t.Setenv("CHECKOUT_SIGNING_KEY", strings.Repeat("a", 32))
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_storefront_auto_create")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	accounts := repository.NewAccountRepository(repository.New(pool))
	app := secureHandler(buildRoutes(render.NewRenderer(loadTemplates(t), false), pool), false)
	business := func(email, name, token string) (*browser, int) {
		t.Helper()
		u, err := accounts.UpsertUser(ctx, email)
		if err != nil {
			t.Fatal(err)
		}
		ws, err := accounts.CreateWorkspace(ctx, u.ID, "Owner", domain.Workspace{Name: name})
		if err != nil {
			t.Fatal(err)
		}
		if err := accounts.CreateSession(ctx, u.ID, scheduleTokenHash(token), time.Now().Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
		return &browser{t: t, app: app, cookies: map[string]string{handlers.SessionCookie: token}}, ws.ID
	}
	first, firstWS := business("jared@example.test", "Kramer Glass", strings.Repeat("j", 43))
	second, secondWS := business("other@example.test", "Kramer Glass", strings.Repeat("k", 43))
	guest := &browser{t: t, app: app, cookies: map[string]string{}}

	page := first.page("/online-store")
	if !strings.Contains(page, "/shop/kramer-glass") || !strings.Contains(page, "Private: only you can see your store") {
		t.Fatal("opening the online store did not create a private store at /shop/kramer-glass")
	}
	if rec := guest.do(http.MethodGet, "/shop/kramer-glass", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("the automatic store was public before the owner chose to go online: %d", rec.Code)
	}
	// Opening the page again keeps the same store.
	first.page("/online-store")
	s, err := repository.OwnerStorefront(ctx, pool, firstWS)
	if err != nil || s.Slug != "kramer-glass" || s.DisplayName != "Kramer Glass" || s.Enabled {
		t.Fatalf("first store: %+v, %v", s, err)
	}

	// A second business with the same name gets its own address.
	second.page("/online-store")
	if s, err := repository.OwnerStorefront(ctx, pool, secondWS); err != nil || s.Slug != "kramer-glass-2" {
		t.Fatalf("second store: %+v, %v", s, err)
	}

	// One tap: live without a pickup address, no checkout yet.
	first.expect(http.MethodPost, "/online-store", url.Values{"action": {"publish"}}, "/online-store", "saved", "live-later")
	if !strings.Contains(first.page("/online-store?saved=live-later"), "Add a pickup address") {
		t.Error("going live without an address should say what to add for pickup orders")
	}
	shop := guest.page("/shop/kramer-glass")
	if !strings.Contains(shop, "Kramer Glass") || strings.Contains(shop, `id="add-to-cart"`) {
		t.Fatal("the live store should show the business and offer no checkout without a pickup address")
	}
	if rec := guest.do(http.MethodGet, "/shop/kramer-glass-2", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("another business's store went live: %d", rec.Code)
	}
}
