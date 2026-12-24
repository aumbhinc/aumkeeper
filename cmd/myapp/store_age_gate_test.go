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
	"time"

	"aumkeeper/db"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
)

// An owner turns on a 21+ age check for their online store (#1166). A
// visitor sees the check, labeled as their own statement, before the store
// or a product page; after saying yes they see the store, which says ID is
// checked at pickup. Off, nothing changes. Members can't change it.
func TestStoreAgeGate(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	// Shop pages are served on the app's own host (BASE_URL).
	t.Setenv("BASE_URL", "https://app.test")
	t.Setenv("STOREFRONT_BASE_DOMAIN", "")
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_store_age_gate")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	owner := newAccount(t, ctx, pool, "gate-owner@example.test")
	products := repository.NewProductRepository(repository.New(pool))
	p, err := products.Create(ctx, domain.Product{WorkspaceID: owner.Workspace.ID, Name: "Glass pipe", SKU: "PIPE", Price: 20, Status: "active"}, owner.User)
	if err != nil {
		t.Fatal(err)
	}
	if err := repository.SaveStorefront(ctx, pool, owner.Workspace.ID, repository.Storefront{
		WorkspaceID: owner.Workspace.ID, Slug: "gate-shop", DisplayName: "Gate Shop", Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	if err := repository.SetStorefrontLive(ctx, pool, owner.Workspace.ID, true); err != nil {
		t.Fatal(err)
	}
	if err := repository.SaveOnlinePublishing(ctx, pool, owner.Workspace.ID, p.ID,
		repository.OnlinePublishing{Published: true, Inquiry: true}); err != nil {
		t.Fatal(err)
	}

	accounts := repository.NewAccountRepository(repository.New(pool))
	token := strings.Repeat("g", 43)
	if err := accounts.CreateSession(ctx, owner.User.ID, scheduleTokenHash(token), time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	app := secureHandler(buildRoutes(render.NewRenderer(loadTemplates(t), false), pool), false)
	office := &browser{t: t, app: app, cookies: map[string]string{"aumkeeper_session": token}}
	visitor := &browser{t: t, app: app, cookies: map[string]string{}}
	store, product := "/shop/gate-shop", "/shop/gate-shop/p/"+strconv.Itoa(p.ID)

	// Off: the store shows as before.
	if page := visitor.page(store); !strings.Contains(page, "Glass pipe") || strings.Contains(page, "or older?") {
		t.Fatal("store without an age check should show its products")
	}
	if !strings.Contains(office.page("/online-store"), `id="age-gate"`) {
		t.Fatal("online store settings should offer the age check")
	}

	// Only 18 or 21.
	if rec := office.do(http.MethodPost, "/online-store", url.Values{"action": {"age-gate"}, "age": {"16"}}); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("age 16: status %d", rec.Code)
	}
	if rec := office.do(http.MethodPost, "/online-store", url.Values{"action": {"age-gate"}, "age": {"21"}}); rec.Code != http.StatusSeeOther {
		t.Fatalf("age 21: status %d", rec.Code)
	}

	// On: the store and a product page ask first, and say what the answer is.
	for _, path := range []string{store, product} {
		page := visitor.page(path)
		for _, want := range []string{"Are you 21 or older?", "not an ID check", `action="/shop/gate-shop/age"`} {
			if !strings.Contains(page, want) {
				t.Errorf("%s: gate lacks %q", path, want)
			}
		}
		if strings.Contains(page, "Glass pipe") {
			t.Errorf("%s: shown before the age check", path)
		}
	}

	// Saying yes remembers the answer and returns to the page asked for.
	rec := visitor.do(http.MethodPost, store+"/age", url.Values{"confirm": {"yes"}, "next": {product}})
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != product {
		t.Fatalf("confirm: status %d location %q", rec.Code, rec.Header().Get("Location"))
	}
	if !strings.Contains(rec.Header().Get("Set-Cookie"), "aum_age_gate-shop=21") {
		t.Fatalf("confirm cookie = %q", rec.Header().Get("Set-Cookie"))
	}
	if page := visitor.page(store); !strings.Contains(page, "Glass pipe") || !strings.Contains(page, "ID is checked at pickup") {
		t.Error("after confirming, the store should show, saying ID is checked at pickup")
	}

	// Raising the check to a higher age asks again; an answer for 18 doesn't do for 21.
	stale := &browser{t: t, app: app, cookies: map[string]string{"aum_age_gate-shop": "18"}}
	if !strings.Contains(stale.page(store), "Are you 21 or older?") {
		t.Error("an 18 answer should not open a 21 store")
	}

	// A member can't change it; the owner can turn it off.
	clerk := addMember(t, ctx, pool, accounts, app, owner.Workspace.ID, "gate-clerk@example.test", domain.RoleMember, "k")
	if rec := clerk.do(http.MethodPost, "/online-store", url.Values{"action": {"age-gate"}, "age": {""}}); rec.Code != http.StatusForbidden {
		t.Fatalf("member: status %d", rec.Code)
	}
	if rec := office.do(http.MethodPost, "/online-store", url.Values{"action": {"age-gate"}, "age": {""}}); rec.Code != http.StatusSeeOther {
		t.Fatalf("turn off: status %d", rec.Code)
	}
	fresh := &browser{t: t, app: app, cookies: map[string]string{}}
	if page := fresh.page(store); strings.Contains(page, "or older?") || strings.Contains(page, "ID is checked at pickup") {
		t.Error("age check still shown after turning it off")
	}
}

// On a store's own subdomain (or custom domain) the age check's answer must
// reach its handler too, or a visitor could never get in (review of #1291).
func TestStoreAgeGateOnStoreSubdomain(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	t.Setenv("BASE_URL", "https://aumkeeper.test")
	t.Setenv("STOREFRONT_BASE_DOMAIN", "shops.aumkeeper.test")
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_store_age_gate_host")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	owner := newAccount(t, ctx, pool, "gate-host@example.test")
	if err := repository.SaveStorefront(ctx, pool, owner.Workspace.ID, repository.Storefront{
		WorkspaceID: owner.Workspace.ID, Slug: "gatehost", DisplayName: "Gate Host", Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	if err := repository.SetStorefrontLive(ctx, pool, owner.Workspace.ID, true); err != nil {
		t.Fatal(err)
	}
	if err := repository.SetStorefrontAgeGate(ctx, pool, owner.Workspace.ID, 21); err != nil {
		t.Fatal(err)
	}
	app := secureHandler(buildRoutes(render.NewRenderer(loadTemplates(t), false), pool), false)
	const host = "https://gatehost.shops.aumkeeper.test"
	get := func(cookie string) string {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, host+"/", nil)
		if cookie != "" {
			req.AddCookie(&http.Cookie{Name: "aum_age_gatehost", Value: cookie})
		}
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET / on the store host: %d", rec.Code)
		}
		return rec.Body.String()
	}
	if !strings.Contains(get(""), "Are you 21 or older?") {
		t.Fatal("the store host should ask first")
	}
	req := httptest.NewRequest(http.MethodPost, host+"/shop/gatehost/age", strings.NewReader(url.Values{"confirm": {"yes"}, "next": {"/shop/gatehost"}}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", host)
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther || !strings.Contains(rec.Header().Get("Set-Cookie"), "aum_age_gatehost=21") {
		t.Fatalf("answer on the store host: status %d cookie %q", rec.Code, rec.Header().Get("Set-Cookie"))
	}
	if page := get("21"); strings.Contains(page, "or older?") || !strings.Contains(page, "ID is checked at pickup") {
		t.Error("after answering, the store host should show the store")
	}
}
