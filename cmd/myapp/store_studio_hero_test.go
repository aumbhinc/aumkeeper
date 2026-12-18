package main

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/png"
	"mime/multipart"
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
	"aumkeeper/internal/services"
)

// Store Studio hero (#925): the owner sets a picture, headline and button in
// the draft. Pictures are checked like every store picture, text is escaped,
// only the owner's own workspace is touched, the preview shows the change,
// and the live store stays as it was until the draft is published.
func TestStoreStudioHero(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	t.Setenv("BASE_URL", "https://aumkeeper.test")
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_store_studio_hero")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	owner := newAccount(t, ctx, pool, "hero-owner@example.test")
	owner.Role = domain.RoleOwner
	member := owner
	member.Role = domain.RoleMember
	other := newAccount(t, ctx, pool, "hero-other@example.test")
	other.Role = domain.RoleOwner
	ws := owner.Workspace.ID
	for acct, slug := range map[*domain.Account]string{&owner: "hero-shop", &other: "hero-other"} {
		id := acct.Workspace.ID
		if err := repository.SaveStorefront(ctx, pool, id, repository.Storefront{WorkspaceID: id, Slug: slug,
			DisplayName: slug, PickupAddress: "1 Main St", Enabled: true}); err != nil {
			t.Fatal(err)
		}
	}

	studio := handlers.NewStoreStudioHandler(pool)
	heroImage := handlers.NewStoreStudioHeroImageHandler(pool)
	preview := handlers.NewStorefrontPreviewHandler(pool, true)
	public := secureHandler(buildRoutes(render.NewRenderer(loadTemplates(t), false), pool), false)

	save := func(acct domain.Account, form url.Values) string {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/online-store/design", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Sec-Fetch-Site", "same-origin")
		rec := httptest.NewRecorder()
		asAccount(acct, studio).ServeHTTP(rec, req)
		return rec.Header().Get("Location")
	}
	upload := func(acct domain.Account, data []byte, site string) (int, string) {
		t.Helper()
		var body bytes.Buffer
		mw := multipart.NewWriter(&body)
		part, _ := mw.CreateFormFile("image", "hero.png")
		part.Write(data)
		mw.Close()
		req := httptest.NewRequest(http.MethodPost, "/online-store/design/hero-image", &body)
		req.Header.Set("Content-Type", mw.FormDataContentType())
		req.Header.Set("Sec-Fetch-Site", site)
		rec := httptest.NewRecorder()
		asAccount(acct, heroImage).ServeHTTP(rec, req)
		return rec.Code, rec.Header().Get("Location")
	}
	getPicture := func(acct domain.Account) *httptest.ResponseRecorder {
		t.Helper()
		rec := httptest.NewRecorder()
		asAccount(acct, heroImage).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/online-store/design/hero-image", nil))
		return rec
	}
	previewPage := func(acct domain.Account, target string) (int, string) {
		t.Helper()
		rec := httptest.NewRecorder()
		asAccount(acct, preview).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, target, nil))
		return rec.Code, rec.Body.String()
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

	img := image.NewRGBA(image.Rect(0, 0, 4, 2))
	img.Set(1, 1, color.RGBA{R: 200, A: 255})
	var pngBytes bytes.Buffer
	if err := png.Encode(&pngBytes, img); err != nil {
		t.Fatal(err)
	}

	// The draft: headline with markup characters, subline and button.
	form := url.Values{"action": {"save"}, "revision": {"0"}, "headline": {`Tamales & "atole"`}, "subline": {"Warm every morning"},
		"button_label": {"Shop now"}, "button_target": {"products"},
		"section-hero": {"1"}, "section-pickup": {"2"}, "section-categories": {"3"}, "section-products": {"4"}}
	if loc := save(owner, form); loc != "/online-store/design?done=saved" {
		t.Fatalf("save: %s", loc)
	}

	// Validation: markup, a URL or half a button are refused and change nothing.
	for name, bad := range map[string]url.Values{
		"markup in text": {"button_label": {"<b>Go</b>"}, "button_target": {"products"}},
		"url target":     {"button_label": {"Go"}, "button_target": {"https://evil.example/"}},
		"script target":  {"button_label": {"Go"}, "button_target": {"javascript:alert(1)"}},
		"text only":      {"button_label": {"Go"}},
		"target only":    {"button_target": {"products"}},
		"too long":       {"button_label": {strings.Repeat("a", 25)}, "button_target": {"products"}},
	} {
		bad.Set("action", "save")
		bad.Set("revision", "1")
		bad.Set("section-products", "1")
		if loc := save(owner, bad); loc != "/online-store/design?error=invalid" {
			t.Errorf("%s: %s", name, loc)
		}
	}

	// Pictures: the same checks as other store pictures.
	if code, loc := upload(owner, pngBytes.Bytes(), "cross-site"); code != http.StatusForbidden {
		t.Errorf("cross-site upload: %d %s", code, loc)
	}
	if code, _ := upload(member, pngBytes.Bytes(), "same-origin"); code != http.StatusForbidden {
		t.Errorf("member upload: %d", code)
	}
	if code, loc := upload(owner, []byte("<html><script>alert(1)</script></html>"), "same-origin"); code != http.StatusSeeOther || loc != "/online-store/design?hero=image-invalid" {
		t.Errorf("not a picture: %d %s", code, loc)
	}
	if code, loc := upload(owner, bytes.Repeat([]byte{0}, services.MaxProductImageBytes+1), "same-origin"); code != http.StatusSeeOther || loc != "/online-store/design?hero=image-large" {
		t.Errorf("too large: %d %s", code, loc)
	}
	if has, _ := repository.HasStudioHeroImage(ctx, pool, ws); has {
		t.Fatal("a refused picture was stored")
	}
	if code, loc := upload(owner, pngBytes.Bytes(), "same-origin"); code != http.StatusSeeOther || loc != "/online-store/design?hero=saved" {
		t.Fatalf("upload: %d %s", code, loc)
	}

	// The picture is served to its owner only, with safe headers.
	rec := getPicture(owner)
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "image/png" || rec.Header().Get("X-Content-Type-Options") != "nosniff" || !bytes.Equal(rec.Body.Bytes(), pngBytes.Bytes()) {
		t.Fatalf("owner GET: %d %s", rec.Code, rec.Header().Get("Content-Type"))
	}
	if code := getPicture(member).Code; code != http.StatusForbidden {
		t.Errorf("member GET: %d", code)
	}
	if code := getPicture(other).Code; code != http.StatusNotFound {
		t.Errorf("another workspace GET: %d", code)
	}

	// The draft preview shows the picture, headline (escaped) and button.
	code, draftPage := previewPage(owner, "/online-store/preview?draft=1")
	if code != http.StatusOK || !strings.Contains(draftPage, `src="/online-store/design/hero-image"`) || !strings.Contains(draftPage, "Tamales &amp; &#34;atole&#34;") ||
		!strings.Contains(draftPage, `href="#products-heading">Shop now</a>`) {
		t.Fatalf("draft preview: %d", code)
	}
	if strings.Contains(draftPage, `Tamales & "atole"`) {
		t.Error("headline was not escaped")
	}
	// Nothing leaks to the live store, the plain preview or another shop.
	for name, body := range map[string]string{
		"live store": shop("hero-shop"), "other shop": shop("hero-other"),
		"plain preview": func() string { _, b := previewPage(owner, "/online-store/preview"); return b }(),
		"other draft":   func() string { _, b := previewPage(other, "/online-store/preview?draft=1"); return b }(),
	} {
		if strings.Contains(body, "hero-image") || strings.Contains(body, "Shop now") || strings.Contains(body, "atole") {
			t.Errorf("%s shows the draft hero", name)
		}
	}
	if code, _ := previewPage(member, "/online-store/preview?draft=1"); code != http.StatusForbidden {
		t.Errorf("member draft preview: %d", code)
	}

	// Publishing makes the reviewed draft, picture included, live.
	d, err := repository.LoadStudioDraft(ctx, pool, ws)
	if err != nil || d.Revision < 2 || d.Theme.Hero.ButtonTarget != "products" {
		t.Fatalf("draft: %+v %v", d, err)
	}
	form = url.Values{"action": {"publish"}, "revision": {"1"}}
	if loc := save(owner, form); loc != "/online-store/design?error=conflict" {
		t.Fatalf("stale publish: %s", loc)
	}
	if has, _ := repository.HasStudioHeroImage(ctx, pool, ws); !has {
		t.Fatal("a refused publish dropped the draft picture")
	}
	form.Set("revision", itoa(d.Revision))
	if loc := save(owner, form); loc != "/online-store/design?done=published" {
		t.Fatalf("publish: %s", loc)
	}
	live := shop("hero-shop")
	if !strings.Contains(live, "/shop/hero-shop/branding/banner") || !strings.Contains(live, `href="#products-heading">Shop now</a>`) || strings.Contains(live, "design/hero-image") {
		t.Error("the live store does not show the published hero")
	}
	if has, _ := repository.HasStudioHeroImage(ctx, pool, ws); has {
		t.Error("the draft picture should be gone after publishing")
	}
	if _, _, err := repository.PreviewStorefrontBrand(ctx, pool, other.Workspace.ID, "banner"); err == nil {
		t.Error("another workspace's banner changed")
	}

	// Discarding the draft discards its picture and leaves the live banner.
	if code, _ := upload(owner, pngBytes.Bytes(), "same-origin"); code != http.StatusSeeOther {
		t.Fatal("second upload")
	}
	if loc := save(owner, url.Values{"action": {"discard"}}); loc != "/online-store/design?done=discarded" {
		t.Fatalf("discard: %s", loc)
	}
	if has, _ := repository.HasStudioHeroImage(ctx, pool, ws); has {
		t.Error("discard kept the draft picture")
	}
	if !strings.Contains(shop("hero-shop"), "/shop/hero-shop/branding/banner") {
		t.Error("discard changed the live banner")
	}
}
