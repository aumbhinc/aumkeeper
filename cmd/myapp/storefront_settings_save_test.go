package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"

	"aumkeeper/api/handlers"
	"aumkeeper/db"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"

	"github.com/jackc/pgx/v5"
)

// #144: saving store settings through the real routes, as each kind of
// browser sends the form, then reloading the page. Bad fields get a
// message naming the problem, and one business can never change or see
// another's store.
func TestStorefrontSettingsSaveAndReload(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_storefront_settings_save")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	owner := newAccount(t, ctx, pool, "settings-owner@example.test")
	owner.Role = domain.RoleOwner
	other := newAccount(t, ctx, pool, "settings-other@example.test")
	other.Role = domain.RoleOwner

	// The site-wide security wrapper runs first, as in production.
	settings := handlers.NewMerchantStoreHandler(pool, "")
	send := func(acct domain.Account, form url.Values, headers map[string]string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "https://app.test/online-store", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		secureHandler(asAccount(acct, settings), false).ServeHTTP(rec, req)
		return rec
	}
	modern := map[string]string{"Sec-Fetch-Site": "same-origin", "Origin": "https://app.test"}
	// Browsers without Fetch Metadata (such as Safari before 16.4) send
	// only Origin. The site-wide check accepts them; the store page used
	// to answer 403 "Invalid request origin" to every save.
	noFetchMetadata := map[string]string{"Origin": "https://app.test"}
	reload := func(acct domain.Account) string {
		t.Helper()
		rec := httptest.NewRecorder()
		asAccount(acct, settings).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/online-store?saved=1", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("reload: %d", rec.Code)
		}
		return rec.Body.String()
	}
	stored := func(ws int) repository.Storefront {
		t.Helper()
		s, err := repository.OwnerStorefront(ctx, pool, ws)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}

	// Create, from a browser without Fetch Metadata.
	form := url.Values{"name": {"Corner Shop"}, "slug": {"Corner-Shop"}, "description": {"Fresh bagels"}, "email": {"hi@corner.test"}}
	if rec := send(owner, form, noFetchMetadata); rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/online-store?saved=1" {
		t.Fatalf("save without Sec-Fetch-Site: %d %q", rec.Code, rec.Body.String())
	}
	if s := stored(owner.Workspace.ID); s.Slug != "corner-shop" || s.DisplayName != "Corner Shop" || s.Description != "Fresh bagels" || s.ContactEmail != "hi@corner.test" || s.Enabled {
		t.Fatalf("created store: %+v", s)
	}
	if page := reload(owner); !strings.Contains(page, `value="Corner Shop"`) || !strings.Contains(page, "Fresh bagels") || !strings.Contains(page, "Saved.") {
		t.Error("reload does not show the saved details")
	}

	// Update, from a current browser; going live is kept.
	if err := repository.SetStorefrontLive(ctx, pool, owner.Workspace.ID, true); err != nil {
		t.Fatal(err)
	}
	form.Set("name", "Corner Shop & Café")
	form.Set("description", "")
	if rec := send(owner, form, modern); rec.Code != http.StatusSeeOther {
		t.Fatalf("update: %d %q", rec.Code, rec.Body.String())
	}
	if s := stored(owner.Workspace.ID); s.DisplayName != "Corner Shop & Café" || s.Description != "" || !s.Enabled {
		t.Fatalf("updated store: %+v", s)
	}

	// A post from another site is refused and changes nothing.
	evil := url.Values{"name": {"Hijacked"}, "slug": {"hijacked"}}
	for _, h := range []map[string]string{{"Sec-Fetch-Site": "cross-site"}, {"Origin": "https://evil.test"}} {
		if rec := send(owner, evil, h); rec.Code != http.StatusForbidden {
			t.Errorf("cross-site save %v: %d", h, rec.Code)
		}
	}
	if s := stored(owner.Workspace.ID); s.Slug != "corner-shop" {
		t.Fatalf("cross-site post changed the store: %+v", s)
	}

	// Each bad field gets its own message, and nothing is saved.
	bad := []struct {
		field, value, want string
	}{
		{"slug", "admin", "is reserved"},
		{"slug", "-corner", "lowercase letters"},
		{"name", " ", "Enter a store name"},
		{"name", strings.Repeat("é", 121), "120 characters"},
		{"description", strings.Repeat("x", 2001), "2,000 characters"},
		{"email", strings.Repeat("x", 255), "254 characters"},
		{"description", "nul\x00byte", "unsupported characters"},
	}
	for _, c := range bad {
		f := url.Values{"name": {"Corner Shop"}, "slug": {"corner-shop"}}
		f.Set(c.field, c.value)
		rec := send(owner, f, modern)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), c.want) {
			t.Errorf("%s=%.20q: %d, want 400 with %q", c.field, c.value, rec.Code, c.want)
		}
	}
	if s := stored(owner.Workspace.ID); s.DisplayName != "Corner Shop & Café" {
		t.Fatalf("invalid save changed the store: %+v", s)
	}

	// Another business cannot take the address, and its save never
	// touches the first store.
	taken := url.Values{"name": {"Copycat"}, "slug": {"corner-shop"}}
	if rec := send(other, taken, modern); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "already in use") {
		t.Fatalf("duplicate address: %d", rec.Code)
	}
	if _, err := repository.OwnerStorefront(ctx, pool, other.Workspace.ID); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("failed duplicate save left a store: %v", err)
	}
	if rec := send(other, url.Values{"name": {"Other Shop"}, "slug": {"other-shop"}}, modern); rec.Code != http.StatusSeeOther {
		t.Fatalf("second business save: %d", rec.Code)
	}
	if s := stored(owner.Workspace.ID); s.Slug != "corner-shop" || s.DisplayName != "Corner Shop & Café" {
		t.Fatalf("another business changed this store: %+v", s)
	}
	if page := reload(other); strings.Contains(page, "Corner Shop") || !strings.Contains(page, `value="Other Shop"`) {
		t.Error("settings page shows another business's store")
	}
	foreign := repository.Storefront{WorkspaceID: owner.Workspace.ID, Slug: "corner-shop", DisplayName: "Taken over"}
	if err := repository.SaveStorefrontDetails(ctx, pool, other.Workspace.ID, foreign); err == nil {
		t.Fatal("save for another workspace's store was accepted")
	}
}
