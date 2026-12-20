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
	"regexp"
	"strings"
	"testing"

	"aumkeeper/api/handlers"
	"aumkeeper/db"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
)

// TestGoOnlineInFourSteps is the zero-friction onboarding path (#1204):
// emailed link, business name, product photo, Go Online. Without Aum the
// owner types the product name; the store, its address and a showcase item
// customers can ask about are created by the Go Online tap, and the funnel
// records each step with the seconds since sign-in.
func TestGoOnlineInFourSteps(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	const origin = "https://app.test"
	t.Setenv("BASE_URL", origin)
	t.Setenv("APP_ENV", "production")
	t.Setenv("STOREFRONT_BASE_DOMAIN", "")
	t.Setenv("ADMIN_EMAILS", "")
	t.Setenv("STOREFRONT_ORDERS_ENABLED", "true")
	t.Setenv("CHECKOUT_SIGNING_KEY", strings.Repeat("q", 32))
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_go_online")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	mailer := &captureMailer{}
	app := secureHandler(buildRoutesWithMailer(render.NewRenderer(loadTemplates(t), false), pool, mailer), false)

	signIn := func(email string) *browser {
		t.Helper()
		b := &browser{t: t, app: app, cookies: map[string]string{}}
		b.expect(http.MethodPost, "/auth/start", url.Values{"email": {email}}, "/auth/check-email", "", "")
		token := regexp.MustCompile(regexp.QuoteMeta(origin+"/auth/verify?token=") + `([^\s]+)`).FindStringSubmatch(mailer.sent[len(mailer.sent)-1].Body)
		if token == nil {
			t.Fatal("sign-in email has no link")
		}
		b.expect(http.MethodPost, "/auth/verify", url.Values{"token": {token[1]}}, "/onboarding", "", "")
		return b
	}
	owner := signIn("lotus@example.test")

	// Step 2: one question. The full form is one link away.
	setup := owner.page("/onboarding")
	for _, want := range []string{`name="quick" value="1"`, `id="businessName"`, `href="/onboarding?details=1"`, `name="timeZone"`} {
		if !strings.Contains(setup, want) {
			t.Fatalf("quick setup page missing %q", want)
		}
	}
	for _, unwanted := range []string{`id="fullName"`, `id="salesTaxRate"`, `name="industry"`} {
		if strings.Contains(setup, unwanted) {
			t.Fatalf("quick setup page still asks %q", unwanted)
		}
	}
	if rec := owner.do(http.MethodPost, "/onboarding", url.Values{"quick": {"1"}, "businessName": {" "}}); rec.Code != http.StatusUnprocessableEntity ||
		!strings.Contains(rec.Body.String(), "Enter your business name.") || strings.Contains(rec.Body.String(), "Enter your name.") {
		t.Fatalf("blank quick setup: %d, want 422 asking only for the business name", rec.Code)
	}
	// A zone the device sent that the app refuses is dropped, not shown.
	owner.expect(http.MethodPost, "/onboarding", url.Values{"quick": {"1"}, "businessName": {"Lotus Bakery"}, "timeZone": {"Mars/Olympus"}},
		handlers.GoOnlinePhotoPath, "", "")

	// Step 3: the photo.
	if body := owner.page(handlers.GoOnlinePhotoPath); !strings.Contains(body, `capture="environment"`) || !strings.Contains(body, "Lotus Bakery") {
		t.Fatal("photo step does not open the camera for this business")
	}
	review := uploadPhoto(t, owner, handlers.GoOnlinePhotoPath)
	u, err := url.Parse(review)
	if err != nil || u.Path != handlers.GoOnlineReviewPath || u.Query().Get("id") == "" {
		t.Fatalf("photo upload redirect %q, want the review step", review)
	}
	productID := u.Query().Get("id")
	var status string
	if err := pool.QueryRow(ctx, `SELECT status FROM products WHERE id = $1`, productID).Scan(&status); err != nil || status != "draft" {
		t.Fatalf("product after photo: status %q (%v), want draft", status, err)
	}
	if body := owner.page(review); !strings.Contains(body, "Give your product a name") || !strings.Contains(body, "/products/"+productID+"/image") {
		t.Fatal("review step does not show the photo and ask for a name")
	}

	// Step 4: review and Go Online.
	if rec := owner.do(http.MethodPost, handlers.GoOnlineReviewPath, url.Values{"id": {productID}, "name": {""}}); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("Go Online without a name: %d, want 422", rec.Code)
	}
	if rec := owner.do(http.MethodPost, handlers.GoOnlineReviewPath, url.Values{"id": {productID}, "name": {"Honey cake"}, "price": {"abc"}}); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("Go Online with a bad price: %d, want 422", rec.Code)
	}
	owner.expect(http.MethodPost, handlers.GoOnlineReviewPath,
		url.Values{"id": {productID}, "name": {"Honey cake"}, "description": {"Baked this morning."}, "category": {"Bakery"}},
		handlers.GoOnlineLivePath, "", "")

	var slug string
	var live, published, inquiry, timeZoneSet bool
	var price float64
	if err := pool.QueryRow(ctx, `
		SELECT s.slug, s.enabled, p.status, p.online_published, p.online_inquiry, COALESCE(p.online_price, -1), w.time_zone <> ''
		FROM products p JOIN storefronts s ON s.workspace_id = p.workspace_id JOIN workspaces w ON w.id = p.workspace_id
		WHERE p.id = $1`, productID).Scan(&slug, &live, &status, &published, &inquiry, &price, &timeZoneSet); err != nil {
		t.Fatal(err)
	}
	if slug != "lotus-bakery" || !live || status != "active" || !published || !inquiry || price != 0 || timeZoneSet {
		t.Fatalf("after Go Online: slug=%q live=%t status=%q published=%t inquiry=%t price=%v tz=%t", slug, live, status, published, inquiry, price, timeZoneSet)
	}

	done := owner.page(handlers.GoOnlineLivePath)
	for _, want := range []string{"/shop/lotus-bakery", "Add prices", "Take orders for pickup", "Add your logo"} {
		if !strings.Contains(done, want) {
			t.Fatalf("live page missing %q", want)
		}
	}
	shopper := &browser{t: t, app: app, cookies: map[string]string{}}
	shop := shopper.page("/shop/lotus-bakery")
	for _, want := range []string{"Honey cake", "Price on request", "Request a quote", "Ask us"} {
		if !strings.Contains(shop, want) {
			t.Fatalf("public showcase store missing %q", want)
		}
	}
	if strings.Contains(shop, "Online ordering is paused") {
		t.Fatal("a showcase store must invite questions, not say ordering is paused")
	}

	// The funnel has each step once, timed from the sign-in link.
	var steps int
	if err := pool.QueryRow(ctx, `
		SELECT count(*) FROM growth_conversion_events e JOIN storefronts s USING (workspace_id)
		WHERE s.slug = 'lotus-bakery' AND e.event_type IN ('first_product_photo', 'went_online')
		AND e.seconds_from_signin BETWEEN 0 AND 600`).Scan(&steps); err != nil || steps != 2 {
		t.Fatalf("funnel steps recorded: %d (%v), want 2 timed steps", steps, err)
	}

	// Another business cannot open this product's review step.
	other := signIn("other@example.test")
	other.expect(http.MethodPost, "/onboarding", url.Values{"quick": {"1"}, "businessName": {"Lotus Bakery"}}, handlers.GoOnlinePhotoPath, "", "")
	other.expect(http.MethodGet, handlers.GoOnlineReviewPath+"?id="+productID, nil, handlers.GoOnlinePhotoPath, "", "")
	if rec := other.do(http.MethodPost, handlers.GoOnlineReviewPath, url.Values{"id": {productID}, "name": {"Stolen"}}); rec.Code != http.StatusSeeOther {
		t.Fatalf("Go Online on another business's product: %d, want redirect", rec.Code)
	}
	// The same business name gets its own address.
	review = uploadPhoto(t, other, handlers.GoOnlinePhotoPath)
	u, _ = url.Parse(review)
	other.expect(http.MethodPost, handlers.GoOnlineReviewPath, url.Values{"id": {u.Query().Get("id")}, "name": {"Bread"}, "price": {"4.50"}}, handlers.GoOnlineLivePath, "", "")
	var otherSlug string
	if err := pool.QueryRow(ctx, `SELECT s.slug FROM storefronts s JOIN products p USING (workspace_id) WHERE p.id = $1`, u.Query().Get("id")).Scan(&otherSlug); err != nil || otherSlug != "lotus-bakery-2" {
		t.Fatalf("second Lotus Bakery address %q (%v), want lotus-bakery-2", otherSlug, err)
	}

	// The staff report counts both businesses at every step.
	funnel, err := repository.OnboardingFunnelSince(ctx, pool, 30)
	if err != nil || funnel.Created != 2 || funnel.PhotoTaken != 2 || funnel.WentOnline != 2 || funnel.WithinTarget != 2 {
		t.Fatalf("go online funnel %+v (%v), want 2 at every step, both within 60 s", funnel, err)
	}
}

// uploadPhoto posts a small PNG as the "image" field and returns where the
// app redirects.
func uploadPhoto(t *testing.T, b *browser, path string) string {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 8, 8))
	for x := 0; x < 8; x++ {
		img.Set(x, x, color.RGBA{200, 120, 40, 255})
	}
	var pic, body bytes.Buffer
	if err := png.Encode(&pic, img); err != nil {
		t.Fatal(err)
	}
	mw := multipart.NewWriter(&body)
	part, err := mw.CreateFormFile("image", "cake.png")
	if err != nil {
		t.Fatal(err)
	}
	part.Write(pic.Bytes())
	mw.Close()
	req := httptest.NewRequest(http.MethodPost, "https://app.test"+path, &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("Origin", "https://app.test")
	for name, value := range b.cookies {
		req.AddCookie(&http.Cookie{Name: name, Value: value})
	}
	rec := httptest.NewRecorder()
	b.app.ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("photo upload: %d\n%s", rec.Code, rec.Body)
	}
	return rec.Header().Get("Location")
}
