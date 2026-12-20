package main

import (
	"bytes"
	"context"
	"html"
	"image"
	"image/png"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"aumkeeper/api/handlers"
	"aumkeeper/db"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
)

func TestStorefrontPublicPickupDetails(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	t.Setenv("BASE_URL", "https://app.test")
	t.Setenv("STOREFRONT_BASE_DOMAIN", "")
	t.Setenv("STOREFRONT_ORDERS_ENABLED", "true")
	t.Setenv("CHECKOUT_SIGNING_KEY", strings.Repeat("a", 32))
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_public_pickup_details")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	repos := repository.New(pool)
	accounts := repository.NewAccountRepository(repos)
	app := secureHandler(buildRoutes(render.NewRenderer(loadTemplates(t), false), pool), false)
	signedIn := func(email, token string) *browser {
		t.Helper()
		acct := newAccount(t, ctx, pool, email)
		if err := accounts.CreateSession(ctx, acct.User.ID, scheduleTokenHash(token), time.Now().Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
		return &browser{t: t, app: app, cookies: map[string]string{handlers.SessionCookie: token}}
	}
	owner := signedIn("private-owner@example.test", strings.Repeat("o", 43))
	neighbor := signedIn("neighbor@example.test", strings.Repeat("n", 43))
	guest := &browser{t: t, app: app, cookies: map[string]string{}}
	const settings = "/online-store"
	const shop = "/shop/main-market"
	form := url.Values{
		"name": {"Main Market & Café"}, "slug": {"main-market"},
		"description": {"Neighborhood groceries <and more>."}, "email": {"store@example.test"},
	}
	owner.expect(http.MethodPost, settings, form, settings, "saved", "1")
	publish := url.Values{"action": {"publish"}}
	// One-tap Go Online (#1205): with no pickup address the store goes live
	// for browsing, but customers can't check out until there is one.
	owner.expect(http.MethodPost, settings, publish, settings, "saved", "live-later")
	if body := guest.page(shop); strings.Contains(body, `id="add-to-cart"`) || strings.Contains(body, shop+"/cart/checkout") {
		t.Fatal("a store with no pickup address offered checkout")
	}
	owner.expect(http.MethodPost, settings, url.Values{"action": {"unpublish"}}, settings, "saved", "private")
	if rec := guest.do(http.MethodGet, shop, nil); rec.Code != http.StatusNotFound {
		t.Fatalf("store stayed public after it was made private: %d", rec.Code)
	}

	address := "12 Main St, Suite #3 & Rear Entrance"
	form.Set("pickup-address", address)
	form.Set("phone", "+1 (212) 555-0142")
	form.Set("arrival-instructions", "Use the <east> door.")
	owner.expect(http.MethodPost, settings, form, settings, "saved", "1")
	form.Set("phone", "not a phone")
	if rec := owner.do(http.MethodPost, settings, form); rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid public phone was accepted: %d", rec.Code)
	}
	if body := owner.page(settings); !strings.Contains(html.UnescapeString(body), address) ||
		!strings.Contains(body, "555-0142") || strings.Contains(body, "not a phone") {
		t.Fatal("saved public details did not survive the failed edit")
	}

	upload := func(kind string, data []byte) *httptest.ResponseRecorder {
		t.Helper()
		var body bytes.Buffer
		multi := multipart.NewWriter(&body)
		file, err := multi.CreateFormFile("image", "branding.png")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := file.Write(data); err != nil {
			t.Fatal(err)
		}
		if err := multi.Close(); err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, "https://app.test"+settings+"/branding/"+kind, &body)
		req.Header.Set("Content-Type", multi.FormDataContentType())
		req.Header.Set("Origin", "https://app.test")
		req.AddCookie(&http.Cookie{Name: handlers.SessionCookie, Value: owner.cookies[handlers.SessionCookie]})
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, req)
		return rec
	}
	var brand bytes.Buffer
	if err := png.Encode(&brand, image.NewRGBA(image.Rect(0, 0, 4, 4))); err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"logo", "banner"} {
		if rec := upload(kind, brand.Bytes()); rec.Code != http.StatusSeeOther || !strings.Contains(rec.Header().Get("Location"), "saved=branding") {
			t.Fatalf("save %s: %d %q", kind, rec.Code, rec.Header().Get("Location"))
		}
		if rec := guest.do(http.MethodGet, shop+"/branding/"+kind, nil); rec.Code != http.StatusNotFound {
			t.Fatalf("private %s exposed: %d", kind, rec.Code)
		}
		if rec := neighbor.do(http.MethodGet, settings+"/preview/branding/"+kind, nil); rec.Code != http.StatusNotFound {
			t.Fatalf("neighbor %s preview: %d", kind, rec.Code)
		}
	}
	if rec := upload("logo", []byte("<svg></svg>")); !strings.Contains(rec.Header().Get("Location"), "image-invalid") {
		t.Fatal("untrusted image type was accepted")
	}
	if rec := upload("logo", make([]byte, (5<<20)+1)); !strings.Contains(rec.Header().Get("Location"), "image-large") {
		t.Fatal("oversized image was accepted")
	}
	verifyPublicCopy := func(body string) {
		t.Helper()
		for _, marker := range []string{
			"Main Market &amp; Café", "Neighborhood groceries &lt;and more&gt;.",
			"Use the &lt;east&gt; door.", "store@example.test",
		} {
			if !strings.Contains(body, marker) {
				t.Errorf("public view is missing %q", marker)
			}
		}
		if !strings.Contains(html.UnescapeString(body), "+1 (212) 555-0142") {
			t.Error("public view is missing the phone number")
		}
		directions := regexp.MustCompile(`href="(https://www[.]google[.]com/maps/search/[^"]+)"`).FindStringSubmatch(body)
		if len(directions) != 2 {
			t.Fatal("missing directions link")
		}
		link, err := url.Parse(html.UnescapeString(directions[1]))
		if err != nil || link.Query().Get("query") != address {
			t.Fatalf("directions did not preserve the address: %v, %v", link, err)
		}
		if strings.Contains(body, "private-owner@example.test") {
			t.Error("public view exposed the workspace’s private email")
		}
	}
	preview := owner.page(settings + "/preview")
	verifyPublicCopy(preview)
	if !strings.Contains(preview, "/online-store/preview/branding/logo") || strings.Contains(preview, `action="/shop/main-market/cart"`) {
		t.Fatal("merchant preview did not use private branding or exposed a checkout action")
	}
	owner.expect(http.MethodPost, settings, publish, settings, "saved", "live")
	page := guest.page(shop)
	verifyPublicCopy(page)
	if !strings.Contains(page, shop+"/branding/banner") {
		t.Fatal("public view omitted the banner")
	}
	for _, kind := range []string{"logo", "banner"} {
		rec := guest.do(http.MethodGet, shop+"/branding/"+kind, nil)
		if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "image/png" ||
			rec.Header().Get("X-Content-Type-Options") != "nosniff" || !bytes.Equal(rec.Body.Bytes(), brand.Bytes()) {
			t.Fatalf("public %s did not return the stored image: %d", kind, rec.Code)
		}
	}
	owner.expect(http.MethodPost, settings, url.Values{"action": {"unpublish"}}, settings, "saved", "private")
	if rec := guest.do(http.MethodGet, shop+"/branding/logo", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("unpublished logo still available: %d", rec.Code)
	}

	// Replay the migration against the previous schema inside a disposable
	// transaction. Existing live stores qualify for the compatibility path.
	neighbor.expect(http.MethodPost, settings, url.Values{"name": {"Neighbor Shop"}, "slug": {"neighbor-shop"}}, settings, "saved", "1")
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	for _, step := range []string{"down", "up"} {
		sql, err := os.ReadFile("../../db/migrations/202612140600_storefront_pickup_details." + step + ".sql")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, string(sql)); err != nil {
			t.Fatalf("%s migration: %v", step, err)
		}
		if step == "down" {
			var removed bool
			if err := tx.QueryRow(ctx, `SELECT to_regclass('storefront_brand_images') IS NULL`).Scan(&removed); err != nil || !removed {
				t.Fatalf("branding rollback: removed=%v, %v", removed, err)
			}
			if _, err := tx.Exec(ctx, `UPDATE storefronts SET enabled=true WHERE slug='main-market'`); err != nil {
				t.Fatal(err)
			}
		}
	}
	legacy, err := repository.PublicStorefront(ctx, tx, "main-market")
	if err != nil || !legacy.LegacyPickup || !legacy.PickupLocationReady() || legacy.PickupAddress != "" {
		t.Fatalf("existing live store lost pickup: %+v, %v", legacy, err)
	}
	var hiddenLegacy bool
	if err := tx.QueryRow(ctx, `SELECT legacy_pickup FROM storefronts WHERE slug='neighbor-shop'`).Scan(&hiddenLegacy); err != nil || hiddenLegacy {
		t.Fatalf("private storefront was grandfathered: %v, %v", hiddenLegacy, err)
	}
}
