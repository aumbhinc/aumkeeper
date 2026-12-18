package main

import (
	"context"
	"net/http"
	"net/http/httptest"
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

// Promotion banner (#929): the owner saves it to the draft only, the draft
// preview shows it escaped, the live store shows it only after publishing
// and only between its dates, and another workspace never sees it.
func TestStorePromoBanner(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	t.Setenv("BASE_URL", "https://aumkeeper.test")
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_store_promo")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	owner := newAccount(t, ctx, pool, "promo-owner@example.test")
	owner.Role = domain.RoleOwner
	other := newAccount(t, ctx, pool, "promo-other@example.test")
	other.Role = domain.RoleOwner
	ws := owner.Workspace.ID
	for _, s := range []struct {
		ws         int
		slug, name string
	}{{ws, "promo-shop", "Promo Shop"}, {other.Workspace.ID, "promo-other", "Other Shop"}} {
		if err := repository.SaveStorefront(ctx, pool, s.ws, repository.Storefront{WorkspaceID: s.ws, Slug: s.slug,
			DisplayName: s.name, PickupAddress: "1 Main St", Enabled: true}); err != nil {
			t.Fatal(err)
		}
	}
	studio := handlers.NewStoreStudioHandler(pool)
	preview := handlers.NewStorefrontPreviewHandler(pool, true)
	public := secureHandler(buildRoutes(render.NewRenderer(loadTemplates(t), false), pool), false)
	post := func(acct domain.Account, form url.Values) string {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/online-store/design", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Sec-Fetch-Site", "same-origin")
		rec := httptest.NewRecorder()
		asAccount(acct, studio).ServeHTTP(rec, req)
		return rec.Header().Get("Location")
	}
	view := func(acct domain.Account, target string) string {
		t.Helper()
		rec := httptest.NewRecorder()
		asAccount(acct, preview).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, target, nil))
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

	today := time.Now().UTC()
	day := func(d int) string { return today.AddDate(0, 0, d).Format("2006-01-02") }
	form := func(text, link, starts, ends string) url.Values {
		return url.Values{"action": {"save"}, "revision": {"0"}, "section-hero": {"1"}, "section-pickup": {"2"},
			"section-categories": {"3"}, "section-products": {"4"},
			"promo_text": {text}, "promo_link": {link}, "promo_starts": {starts}, "promo_ends": {ends}}
	}

	// Invalid banners are refused and nothing is saved.
	for name, f := range map[string]url.Values{
		"markup":      form("<script>x</script>", "", day(-1), day(30)),
		"javascript":  form("Sale", "javascript:alert(1)", day(-1), day(30)),
		"no dates":    form("Sale", "", "", ""),
		"end earlier": form("Sale", "", day(5), day(1)),
	} {
		if loc := post(owner, f); loc != "/online-store/design?error=invalid" {
			t.Errorf("%s: redirect %q", name, loc)
		}
	}
	if d, err := repository.LoadStudioDraft(ctx, pool, ws); err != nil || d.Revision != 0 {
		t.Fatalf("invalid banner was saved: %+v %v", d, err)
	}

	// A valid banner is saved to the draft; text is escaped when shown.
	if loc := post(owner, form("Tamales & atole 2x1", "https://example.com/menu?a=1&b=2", day(-1), day(30))); loc != "/online-store/design?done=saved" {
		t.Fatalf("save: %q", loc)
	}
	draft := view(owner, "/online-store/preview?draft=1")
	if !strings.Contains(draft, "Tamales &amp; atole 2x1") || !strings.Contains(draft, `href="https://example.com/menu?a=1&amp;b=2"`) {
		t.Error("draft preview should show the escaped banner and link")
	}

	// The live store, the plain preview and another workspace are unchanged.
	for name, body := range map[string]string{
		"live store": shop("promo-shop"), "plain preview": view(owner, "/online-store/preview"),
		"other shop": shop("promo-other"), "other draft": view(other, "/online-store/preview?draft=1"),
	} {
		if strings.Contains(body, "atole") || strings.Contains(body, "shop-promo") {
			t.Errorf("%s shows the draft banner", name)
		}
	}

	// Publishing shows it on the live store, only between its dates.
	set := func(theme string) {
		t.Helper()
		if _, err := pool.Exec(ctx, `UPDATE storefronts SET theme = $2 WHERE workspace_id = $1`, ws, theme); err != nil {
			t.Fatal(err)
		}
	}
	set(`{"promo":{"text":"Open late","starts":"` + day(-1) + `","ends":"` + day(1) + `"}}`)
	if live := shop("promo-shop"); !strings.Contains(live, "Open late") || strings.Contains(shop("promo-other"), "Open late") {
		t.Error("published banner should show on its own store only")
	}
	set(`{"promo":{"text":"Open late","starts":"` + day(10) + `","ends":"` + day(12) + `"}}`)
	if strings.Contains(shop("promo-shop"), "Open late") {
		t.Error("banner shows before its start date")
	}
	set(`{"promo":{"text":"Open late","starts":"` + day(-12) + `","ends":"` + day(-10) + `"}}`)
	if strings.Contains(shop("promo-shop"), "Open late") {
		t.Error("banner shows after its end date")
	}
	// The owner's plain preview matches customers; the draft preview marks a scheduled banner.
	if strings.Contains(view(owner, "/online-store/preview"), "Open late") {
		t.Error("plain preview shows an ended banner")
	}
}
