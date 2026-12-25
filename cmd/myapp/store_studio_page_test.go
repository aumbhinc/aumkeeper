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

// The owner's Store Studio workflow (#932, #934): customize, preview,
// publish and restore without a developer; staff are refused; a stale page
// cannot publish a draft the owner did not see; customers only ever see
// published designs.
func TestStoreStudioOwnerWorkflow(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	t.Setenv("BASE_URL", "https://aumkeeper.test")
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_store_studio_page")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	owner := newAccount(t, ctx, pool, "studio-page-owner@example.test")
	owner.Role = domain.RoleOwner
	member := owner
	member.Role = domain.RoleMember
	ws := owner.Workspace.ID
	if err := repository.SaveStorefront(ctx, pool, ws, repository.Storefront{WorkspaceID: ws, Slug: "studio-page",
		DisplayName: "Studio Page", PickupAddress: "1 Main St", Enabled: true}); err != nil {
		t.Fatal(err)
	}

	studio := handlers.NewStoreStudioHandler(pool)
	public := secureHandler(buildRoutes(render.NewRenderer(loadTemplates(t), false), pool), false)
	page := func(acct domain.Account) (int, string) {
		t.Helper()
		rec := httptest.NewRecorder()
		asAccount(acct, studio).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/online-store/design", nil))
		return rec.Code, rec.Body.String()
	}
	post := func(acct domain.Account, form url.Values, site string) (int, string) {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/online-store/design", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Sec-Fetch-Site", site)
		rec := httptest.NewRecorder()
		asAccount(acct, studio).ServeHTTP(rec, req)
		return rec.Code, rec.Header().Get("Location")
	}
	shop := func() string {
		t.Helper()
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/shop/studio-page", nil)
		req.Host = "aumkeeper.test"
		public.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("/shop/studio-page: %d", rec.Code)
		}
		return rec.Body.String()
	}
	design := url.Values{"action": {"save"}, "revision": {"0"}, "accent": {"forest"}, "type": {"large"}, "headline": {"Fresh produce daily"},
		"subline": {"Order ahead"}, "section-hero": {"1"}, "section-products": {"2"}, "section-pickup": {"3"}, "section-categories": {"0"}}

	// Staff cannot open or change the Studio; cross-site posts are blocked.
	if code, _ := page(member); code != http.StatusForbidden {
		t.Fatalf("member GET: %d", code)
	}
	if code, _ := post(member, design, "same-origin"); code != http.StatusForbidden {
		t.Fatalf("member POST: %d", code)
	}
	if code, _ := post(owner, design, "cross-site"); code != http.StatusForbidden {
		t.Fatalf("cross-site POST: %d", code)
	}

	// The owner opens the page, saves a draft, and customers see no change.
	if code, body := page(owner); code != http.StatusOK || !strings.Contains(body, "No draft yet") || !strings.Contains(body, "Preview draft") {
		t.Fatalf("owner GET: %d", code)
	}
	if code, loc := post(owner, design, "same-origin"); code != http.StatusSeeOther || loc != "/online-store/design?done=saved" {
		t.Fatalf("save: %d %s", code, loc)
	}
	if s := shop(); strings.Contains(s, "Fresh produce daily") || strings.Contains(s, "data-type") {
		t.Fatal("saving a draft changed the live store")
	}
	_, body := page(owner)
	if !strings.Contains(body, "You have unpublished changes") || !strings.Contains(body, `value="Fresh produce daily"`) ||
		!strings.Contains(body, `<option value="forest" selected>`) || !strings.Contains(body, `<option value="large" selected>`) ||
		!strings.Contains(body, `name="revision" value="1"`) {
		t.Fatal("the page does not show the saved draft")
	}

	// Invalid input is refused with a message, and changes nothing.
	bad := url.Values{"action": {"save"}, "revision": {"1"}, "accent": {"#ff0000"}, "section-products": {"1"}}
	if code, loc := post(owner, bad, "same-origin"); code != http.StatusSeeOther || loc != "/online-store/design?error=invalid" {
		t.Fatalf("invalid save: %d %s", code, loc)
	}
	// Only the approved type scales: no font names, CSS or markup (#924).
	for _, ty := range []string{"comic-sans", `large" onload="x`, "font-family:serif"} {
		v := url.Values{"action": {"save"}, "revision": {"1"}, "type": {ty}, "section-products": {"1"}}
		if _, loc := post(owner, v, "same-origin"); loc != "/online-store/design?error=invalid" {
			t.Fatalf("type %q: %s", ty, loc)
		}
	}
	hidden := url.Values{"action": {"save"}, "revision": {"1"}, "section-products": {"0"}}
	if _, loc := post(owner, hidden, "same-origin"); loc != "/online-store/design?error=invalid" {
		t.Fatalf("hiding products: %s", loc)
	}

	// A page opened before another change cannot publish: revision 0 is stale.
	if _, loc := post(owner, url.Values{"action": {"publish"}, "revision": {"0"}}, "same-origin"); loc == "/online-store/design?done=published" {
		t.Fatal("published with a stale revision")
	}
	if _, loc := post(owner, url.Values{"action": {"publish"}, "revision": {"7"}}, "same-origin"); loc != "/online-store/design?error=conflict" {
		t.Fatalf("stale publish: %s", loc)
	}

	// Publish the reviewed draft: customers see it.
	if _, loc := post(owner, url.Values{"action": {"publish"}, "revision": {"1"}}, "same-origin"); loc != "/online-store/design?done=published" {
		t.Fatalf("publish: %s", loc)
	}
	live := shop()
	if !strings.Contains(live, "Fresh produce daily") || !strings.Contains(live, `data-accent="forest"`) || !strings.Contains(live, `data-type="large"`) || strings.Contains(live, `class="shop-search"`) {
		t.Fatal("the live store does not show the published design")
	}

	// A second design, published, then restore version 1.
	second := url.Values{"action": {"save"}, "revision": {"0"}, "accent": {"plum"}, "headline": {"Holiday hours"},
		"section-hero": {"1"}, "section-pickup": {"2"}, "section-categories": {"3"}, "section-products": {"4"}}
	if _, loc := post(owner, second, "same-origin"); loc != "/online-store/design?done=saved" {
		t.Fatalf("second save: %s", loc)
	}
	if _, loc := post(owner, url.Values{"action": {"publish"}, "revision": {"2"}}, "same-origin"); loc != "/online-store/design?done=published" {
		t.Fatalf("second publish: %s", loc)
	}
	if s := shop(); !strings.Contains(s, "Holiday hours") || strings.Contains(s, "data-type") {
		t.Fatal("second design (standard text size) not live")
	}
	_, body = page(owner)
	if !strings.Contains(body, "Version 2</strong> · live now") || !strings.Contains(body, "Restore version 1") {
		t.Fatal("history does not list both versions")
	}
	if code, _ := post(member, url.Values{"action": {"rollback"}, "version": {"1"}}, "same-origin"); code != http.StatusForbidden {
		t.Fatal("staff restored a version")
	}
	if _, loc := post(owner, url.Values{"action": {"rollback"}, "version": {"1"}}, "same-origin"); loc != "/online-store/design?done=restored" {
		t.Fatalf("restore: %s", loc)
	}
	live = shop()
	if !strings.Contains(live, "Fresh produce daily") || !strings.Contains(live, `data-type="large"`) || strings.Contains(live, "Holiday hours") {
		t.Fatal("restore did not bring back version 1")
	}
	if _, loc := post(owner, url.Values{"action": {"rollback"}, "version": {"99"}}, "same-origin"); loc != "/online-store/design?error=version" {
		t.Fatalf("restore missing version: %s", loc)
	}
	if code, _ := post(owner, url.Values{"action": {"explode"}}, "same-origin"); code != http.StatusBadRequest {
		t.Fatalf("unknown action: %d", code)
	}
}
