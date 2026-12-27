package main

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"maps"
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
	pool := isolatedPool(t, ctx, dbURL, "e2e_go_online_four_steps")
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
	key := photoFormKey(t, owner)
	review := uploadKeyedPhoto(t, owner, key, 1)
	u, err := url.Parse(review)
	if err != nil || u.Path != handlers.GoOnlineReviewPath || u.Query().Get("id") == "" {
		t.Fatalf("photo upload redirect %q, want the review step", review)
	}
	productID := u.Query().Get("id")
	// The same photo sent again (a double tap, a resend) is the same draft.
	if again := uploadKeyedPhoto(t, owner, key, 1); again != review {
		t.Fatalf("photo sent twice: %q, want %q", again, review)
	}
	var drafts int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM products`).Scan(&drafts); err != nil || drafts != 1 {
		t.Fatalf("products after sending one photo twice: %d (%v), want 1", drafts, err)
	}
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
	// An item that looks like alcohol is asked about first (#1594).
	if rec := owner.do(http.MethodPost, handlers.GoOnlineReviewPath, url.Values{"id": {productID}, "name": {"Pumpkin ale"}}); rec.Code != http.StatusUnprocessableEntity ||
		!strings.Contains(rec.Body.String(), "This looks like alcohol") || !strings.Contains(rec.Body.String(), `name="anyAge"`) {
		t.Fatalf("Go Online with a look-alike: %d, want 422 and the question", rec.Code)
	}
	reviewed := url.Values{"id": {productID}, "version": {formVersion(t, owner.page(review))},
		"name": {"Honey cake"}, "description": {"Baked this morning."}, "category": {"Bakery"}}
	owner.expect(http.MethodPost, handlers.GoOnlineReviewPath, reviewed, handlers.GoOnlineLivePath, "", "")
	// A double tap lands on the live page too, not on an error.
	owner.expect(http.MethodPost, handlers.GoOnlineReviewPath, reviewed, handlers.GoOnlineLivePath, "", "")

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
		t.Fatalf("after Go online: slug=%q live=%t status=%q published=%t inquiry=%t price=%v tz=%t", slug, live, status, published, inquiry, price, timeZoneSet)
	}

	done := owner.page(handlers.GoOnlineLivePath)
	// The first sale leads (#1328). The owner left the price blank, so that
	// comes first (#1608); then stock, as New sale refuses a product without it.
	for _, want := range []string{"/shop/lotus-bakery", "Add prices", "Take orders for pickup", "Add your logo",
		">Record your first sale</h2>", `href="/products/` + productID + `#price" data-first-sale-action>Set a price for Honey cake</a>`} {
		if !strings.Contains(done, want) {
			t.Fatalf("live page missing %q", want)
		}
	}
	if body := owner.page("/products/" + productID); !strings.Contains(body, `id="price"`) {
		t.Fatal("the product page has no price field to land on")
	}
	if _, err := pool.Exec(ctx, `UPDATE products SET price = 6 WHERE id = $1`, productID); err != nil {
		t.Fatal(err)
	}
	if done := owner.page(handlers.GoOnlineLivePath); !strings.Contains(done, `href="/products/`+productID+`#stock" data-first-sale-action>Add stock for Honey cake</a>`) {
		t.Fatal("with a price and no stock, the live page doesn't ask for stock")
	}
	if _, err := pool.Exec(ctx, `UPDATE products SET stock_quantity = 3 WHERE id = $1`, productID); err != nil {
		t.Fatal(err)
	}
	if done := owner.page(handlers.GoOnlineLivePath); !strings.Contains(done, `href="/addorder" data-first-sale-action>Record your first sale</a>`) {
		t.Fatal("with a price and stock, the live page doesn't lead to New sale")
	}
	if _, err := pool.Exec(ctx, `UPDATE products SET price = 0, stock_quantity = 0 WHERE id = $1`, productID); err != nil {
		t.Fatal(err)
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

	// Two submits at once make one draft with its photo; a second photo from
	// the same form, and the same photo from a new form, are new products.
	count := func() (n int) {
		t.Helper()
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM products`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	key = photoFormKey(t, owner)
	start := count()
	taps := make(chan string, 2)
	for range 2 {
		tap := &browser{t: t, app: app, cookies: maps.Clone(owner.cookies)}
		go func() {
			var to string
			defer func() { taps <- to }() // also when the upload fails
			to = uploadKeyedPhoto(t, tap, key, 1)
		}()
	}
	first, resent := <-taps, <-taps
	if first != resent || count() != start+1 {
		t.Fatalf("two submits at once: %q and %q, %d new products, want one", first, resent, count()-start)
	}
	u, _ = url.Parse(first)
	var pictures int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM product_images WHERE product_id = $1`, u.Query().Get("id")).Scan(&pictures); err != nil || pictures != 1 {
		t.Fatalf("photo of the draft sent twice: %d (%v), want 1", pictures, err)
	}
	if second := uploadKeyedPhoto(t, owner, key, 2); second == first || count() != start+2 {
		t.Fatalf("a second photo from the same form: %q, %d new products, want 2", second, count()-start)
	}
	if fresh := uploadKeyedPhoto(t, owner, photoFormKey(t, owner), 1); fresh == first || count() != start+3 {
		t.Fatalf("the same photo from a new form: %q, %d new products, want 3", fresh, count()-start)
	}

	// Another business cannot open this product's review step.
	other := signIn("other@example.test")
	other.expect(http.MethodPost, "/onboarding", url.Values{"quick": {"1"}, "businessName": {"Lotus Bakery"}}, handlers.GoOnlinePhotoPath, "", "")
	other.expect(http.MethodGet, handlers.GoOnlineReviewPath+"?id="+productID, nil, handlers.GoOnlinePhotoPath, "", "")
	if rec := other.do(http.MethodPost, handlers.GoOnlineReviewPath, url.Values{"id": {productID}, "name": {"Stolen"}}); rec.Code != http.StatusSeeOther {
		t.Fatalf("Go Online on another business's product: %d, want redirect", rec.Code)
	}
	// A form key counts only inside its business.
	had := count()
	theirs := uploadKeyedPhoto(t, other, key, 1)
	if theirs == first || count() != had+1 {
		t.Fatalf("another business with the same key: %q, %d new products, want its own", theirs, count()-had)
	}

	// The same business name gets its own address.
	review = uploadPhoto(t, other, handlers.GoOnlinePhotoPath)
	u, _ = url.Parse(review)
	other.expect(http.MethodPost, handlers.GoOnlineReviewPath, url.Values{"id": {u.Query().Get("id")}, "version": {formVersion(t, other.page(review))},
		"name": {"Bread"}, "price": {"4.50"}}, handlers.GoOnlineLivePath, "", "")
	var otherSlug string
	if err := pool.QueryRow(ctx, `SELECT s.slug FROM storefronts s JOIN products p USING (workspace_id) WHERE p.id = $1`, u.Query().Get("id")).Scan(&otherSlug); err != nil || otherSlug != "lotus-bakery-2" {
		t.Fatalf("second Lotus Bakery address %q (%v), want lotus-bakery-2", otherSlug, err)
	}

	// The staff report counts both businesses at every step.
	funnel, err := repository.OnboardingFunnelSince(ctx, pool, 30)
	if err != nil || funnel.Created != 2 || funnel.PhotoTaken != 2 || funnel.WentOnline != 2 || funnel.WithinTarget != 2 {
		t.Fatalf("go online funnel %+v (%v), want 2 at every step, both within 60 s", funnel, err)
	}

	// An old form changes nothing newer: the owner sets a price and pickup,
	// then the first review form is sent again.
	state := func(id string) string {
		t.Helper()
		var v string
		if err := pool.QueryRow(ctx, `
			SELECT concat_ws('|', p.name, p.status, p.online_published, p.online_price, p.online_pickup, p.online_inquiry, s.enabled)
			FROM products p LEFT JOIN storefronts s ON s.workspace_id = p.workspace_id
			WHERE p.id = $1`, id).Scan(&v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	exec(`UPDATE products SET online_price = 12.50, online_pickup = TRUE, updated_at = now() WHERE id = $1`, productID)
	newer := state(productID)
	owner.expect(http.MethodPost, handlers.GoOnlineReviewPath, reviewed, handlers.GoOnlineLivePath, "", "")
	if got := state(productID); got != newer {
		t.Fatalf("old form changed newer settings: %q, want %q", got, newer)
	}
	// Nor does it reopen a store the owner has closed.
	exec(`UPDATE storefronts s SET enabled = FALSE, updated_at = now() FROM products p WHERE p.id = $1 AND s.workspace_id = p.workspace_id`, productID)
	closed := state(productID)
	owner.expect(http.MethodPost, handlers.GoOnlineReviewPath, reviewed, "/online-store", "", "")
	owner.expect(http.MethodGet, handlers.GoOnlineReviewPath+"?id="+productID, nil, "/online-store", "", "")
	if got := state(productID); got != closed {
		t.Fatalf("old form reopened the store: %q, want %q", got, closed)
	}

	// A new draft's review page says that going online reopens the store.
	const reopens = "Going online opens the store again to customers"
	review = uploadPhoto(t, owner, handlers.GoOnlinePhotoPath)
	if !strings.Contains(owner.page(review), reopens) {
		t.Fatal("review page of a closed store does not say Go online reopens it")
	}
	u, _ = url.Parse(review)
	if rec := owner.do(http.MethodPost, handlers.GoOnlineReviewPath, url.Values{"id": {u.Query().Get("id")}, "version": {formVersion(t, owner.page(review))}, "name": {""}}); !strings.Contains(rec.Body.String(), reopens) {
		t.Fatal("the warning is lost when the form is shown again")
	}
	exec(`UPDATE storefronts s SET enabled = TRUE, updated_at = now() FROM products p WHERE p.id = $1 AND s.workspace_id = p.workspace_id`, productID)
	if strings.Contains(owner.page(review), reopens) {
		t.Fatal("an open store's review page says it will reopen")
	}
	exec(`UPDATE storefronts s SET enabled = FALSE, updated_at = now() FROM products p WHERE p.id = $1 AND s.workspace_id = p.workspace_id`, productID)

	// A draft's review page that is older than a change to the store or the
	// item saves nothing and shows the current details to tap again.
	review = uploadPhoto(t, owner, handlers.GoOnlinePhotoPath)
	u, _ = url.Parse(review)
	second := u.Query().Get("id")
	form := url.Values{"id": {second}, "version": {formVersion(t, owner.page(review))}, "name": {"Plum tart"}}
	refused := func(why string) {
		t.Helper()
		before := state(second)
		rec := owner.do(http.MethodPost, handlers.GoOnlineReviewPath, form)
		if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "nothing was saved") {
			t.Fatalf("%s: %d, want 409 and the current details", why, rec.Code)
		}
		if got := state(second); got != before {
			t.Fatalf("%s: saved %q, want %q", why, got, before)
		}
		form.Set("version", formVersion(t, rec.Body.String()))
	}
	exec(`UPDATE storefronts s SET updated_at = now() FROM products p WHERE p.id = $1 AND s.workspace_id = p.workspace_id`, second)
	refused("store changed after review")
	exec(`UPDATE products SET description = 'Edited elsewhere', track_stock = FALSE, updated_at = now() WHERE id = $1`, second)
	refused("item changed after review")

	// A draft with an age limit is sold in the store only. Go online says
	// so and leaves it a draft; it doesn't ask the owner to tap again, which
	// could never work (#1329).
	exec(`UPDATE products SET min_age = 21 WHERE id = $1`, second)
	limited := state(second)
	rec := owner.do(http.MethodPost, handlers.GoOnlineReviewPath, form)
	if body := rec.Body.String(); rec.Code != http.StatusUnprocessableEntity || !strings.Contains(body, "has an age limit") || strings.Contains(body, "tap Go online again") {
		t.Fatalf("go online with a 21+ draft: %d, want 422 and the reason, not a request to tap again", rec.Code)
	}
	if got := state(second); got != limited {
		t.Fatalf("a refused 21+ draft left %q, want %q", got, limited)
	}
	exec(`UPDATE products SET min_age = NULL WHERE id = $1`, second)

	// All or nothing: when the store can't be switched on, the item stays a
	// draft, and the same form works once the fault is gone.
	exec(`CREATE FUNCTION fail_go_live() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'injected fault'; END $$`)
	exec(`CREATE TRIGGER fail_go_live BEFORE UPDATE ON storefronts FOR EACH ROW WHEN (NEW.enabled) EXECUTE FUNCTION fail_go_live()`)
	before := state(second)
	if rec := owner.do(http.MethodPost, handlers.GoOnlineReviewPath, form); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("go online with a failing store: %d, want 503", rec.Code)
	}
	if got := state(second); got != before {
		t.Fatalf("a failed go online left %q, want %q", got, before)
	}
	exec(`DROP TRIGGER fail_go_live ON storefronts`)

	// Two taps at once: one publishes, both land on the live page.
	results := make(chan string, 2)
	for range 2 {
		tap := &browser{t: t, app: app, cookies: maps.Clone(owner.cookies)}
		go func() {
			rec := tap.do(http.MethodPost, handlers.GoOnlineReviewPath, form)
			results <- fmt.Sprintf("%d %s", rec.Code, rec.Header().Get("Location"))
		}()
	}
	for range 2 {
		if got, want := <-results, "303 "+handlers.GoOnlineLivePath; got != want {
			t.Fatalf("double tap: %q, want %q", got, want)
		}
	}
	// Going online keeps an item made to order (#1158).
	var tracked bool
	if err := pool.QueryRow(ctx, `SELECT track_stock FROM products WHERE id = $1`, second).Scan(&tracked); err != nil || tracked {
		t.Fatalf("made-to-order item after Go online: track_stock %t (%v), want false", tracked, err)
	}
	var activations int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM product_events WHERE product_id = $1 AND summary LIKE 'Status %'`, second).Scan(&activations); err != nil || activations != 1 {
		t.Fatalf("activations after a double tap: %d (%v), want 1", activations, err)
	}

	// Without a used sign-in link the time is unknown: stored as NULL, and
	// not counted as within 60 seconds or in the median.
	unknown := newAccount(t, ctx, pool, "no-link@example.test")
	if err := repository.RecordOnboardingStep(ctx, pool, unknown.Workspace.ID, unknown.User.ID, repository.OnboardingWentOnline); err != nil {
		t.Fatal(err)
	}
	var timed bool
	if err := pool.QueryRow(ctx, `SELECT seconds_from_signin IS NOT NULL FROM growth_conversion_events
		WHERE workspace_id = $1 AND event_type = 'went_online'`, unknown.Workspace.ID).Scan(&timed); err != nil || timed {
		t.Fatalf("time without a sign-in link: recorded=%t (%v), want NULL", timed, err)
	}
	funnel, err = repository.OnboardingFunnelSince(ctx, pool, 30)
	if err != nil || funnel.WentOnline != 3 || funnel.Timed != 2 || funnel.WithinTarget != 2 {
		t.Fatalf("go online funnel %+v (%v), want 3 online, 2 timed, 2 within 60 s", funnel, err)
	}
}

// formVersion reads the reviewed version the review form sends back.
func formVersion(t *testing.T, page string) string {
	t.Helper()
	m := regexp.MustCompile(`name="version" value="([^"]+)"`).FindStringSubmatch(page)
	if m == nil {
		t.Fatal("review form has no version")
	}
	return m[1]
}

// uploadPhoto posts a small PNG as the "image" field and returns where the
// app redirects.
func uploadPhoto(t *testing.T, b *browser, path string) string {
	t.Helper()
	return postPhoto(t, b, path, "", 1)
}

// photoFormKey reads the one-time key of a freshly opened photo form.
func photoFormKey(t *testing.T, b *browser) string {
	t.Helper()
	m := regexp.MustCompile(`name="key" value="([^"]+)"`).FindStringSubmatch(b.page(handlers.GoOnlinePhotoPath))
	if m == nil {
		t.Fatal("photo form has no key")
	}
	return m[1]
}

// uploadKeyedPhoto sends the photo form with its key; shade tells one
// picture from another.
func uploadKeyedPhoto(t *testing.T, b *browser, key string, shade uint8) string {
	t.Helper()
	return postPhoto(t, b, handlers.GoOnlinePhotoPath, key, shade)
}

func postPhoto(t *testing.T, b *browser, path, key string, shade uint8) string {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 8, 8))
	for x := 0; x < 8; x++ {
		img.Set(x, x, color.RGBA{200, 120, 40 * shade, 255})
	}
	var pic, body bytes.Buffer
	if err := png.Encode(&pic, img); err != nil {
		t.Fatal(err)
	}
	mw := multipart.NewWriter(&body)
	if key != "" {
		if err := mw.WriteField("key", key); err != nil {
			t.Error(err)
		}
	}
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
