package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"aumkeeper/db"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"

	"github.com/jackc/pgx/v5/pgxpool"
)

// shopClient is one signed-in owner, talking to the real router.
type shopClient struct {
	t     *testing.T
	app   http.Handler
	token string
}

func (c shopClient) do(method, path string, form url.Values) *httptest.ResponseRecorder {
	c.t.Helper()
	req := httptest.NewRequest(method, "https://app.test"+path, strings.NewReader(form.Encode()))
	req.AddCookie(&http.Cookie{Name: "aumkeeper_session", Value: c.token})
	if method == http.MethodPost {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", "https://app.test")
		req.Header.Set("Sec-Fetch-Site", "same-origin")
	}
	rec := httptest.NewRecorder()
	c.app.ServeHTTP(rec, req)
	return rec
}

func (c shopClient) page(path string) string {
	c.t.Helper()
	rec := c.do(http.MethodGet, path, nil)
	if rec.Code != http.StatusOK {
		c.t.Fatalf("GET %s: status %d", path, rec.Code)
	}
	return rec.Body.String()
}

// catalogSources is two businesses whose products came in three ways.
// The first business has:
//
//	manual:   "Manual tea" (priced) and "Manual gift card" (no price)
//	imported: "Imported mug" (priced), "Imported poster" (no price) and
//	          "Imported sticker" (priced, none in stock)
//	live:     "Live jam" (online already, pickup and delivery) and
//	          "Live card" (online already, delivery only: no pickup)
//
// The second business has one product of each kind.
type catalogSources struct {
	owner, other           shopClient
	ownerToken, otherToken string
	ownerWS, otherWS       int
	ids, theirs            map[string]int
}

// seedCatalogSources creates both businesses through the real router: the
// add-product form and the product import commit are the same requests the
// pages send. Already-published products are written the way the product
// page writes them.
func seedCatalogSources(t *testing.T, ctx context.Context, pool *pgxpool.Pool, app http.Handler) catalogSources {
	t.Helper()
	accounts := repository.NewAccountRepository(repository.New(pool))
	products := repository.NewProductRepository(repository.New(pool))
	s := catalogSources{ownerToken: strings.Repeat("o", 43), otherToken: strings.Repeat("p", 43), ids: map[string]int{}, theirs: map[string]int{}}
	signIn := func(email, token string) domain.Account {
		t.Helper()
		a := newAccount(t, ctx, pool, email)
		if err := accounts.CreateSession(ctx, a.User.ID, scheduleTokenHash(token), time.Now().Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
		return a
	}
	owner := signIn("sources-owner@example.test", s.ownerToken)
	other := signIn("sources-other@example.test", s.otherToken)
	s.ownerWS, s.otherWS = owner.Workspace.ID, other.Workspace.ID
	s.owner = shopClient{t: t, app: app, token: s.ownerToken}
	s.other = shopClient{t: t, app: app, token: s.otherToken}

	// Both stores are complete, so every issue on the page is about a
	// product, never about the store.
	for _, a := range []domain.Account{owner, other} {
		if err := repository.SaveStorefront(ctx, pool, a.Workspace.ID, repository.Storefront{WorkspaceID: a.Workspace.ID,
			Slug: "shop-" + strconv.Itoa(a.Workspace.ID), DisplayName: "Shop", Enabled: true,
			PickupAddress: "1 Main St", PublicPhone: "555 0100"}); err != nil {
			t.Fatal(err)
		}
	}

	addManual := func(c shopClient, name, sku, price, stock string) {
		t.Helper()
		rec := c.do(http.MethodPost, "/addproduct", url.Values{"name": {name}, "sku": {sku}, "price": {price},
			"stockQuantity": {stock}, "unit": {"each"}, "status": {"active"}})
		if rec.Code != http.StatusSeeOther || !strings.HasPrefix(rec.Header().Get("Location"), "/products?msg=added") {
			t.Fatalf("add product %q: status %d, location %q, want 303 to /products?msg=added", name, rec.Code, rec.Header().Get("Location"))
		}
	}
	importCSV := func(c shopClient, ws int, rows string, want int) {
		t.Helper()
		var before, after int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM products WHERE workspace_id = $1`, ws).Scan(&before); err != nil {
			t.Fatal(err)
		}
		rec := c.do(http.MethodPost, "/products/import/commit", url.Values{"csv": {"name,sku,price,opening stock,unit\r\n" + rows}})
		if rec.Code != http.StatusOK {
			t.Fatalf("import commit: status %d", rec.Code)
		}
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM products WHERE workspace_id = $1`, ws).Scan(&after); err != nil {
			t.Fatal(err)
		}
		if after-before != want {
			t.Fatalf("import added %d products, want %d", after-before, want)
		}
	}
	live := func(a domain.Account, name, sku string, price float64, p repository.OnlinePublishing) {
		t.Helper()
		made, err := products.Create(ctx, domain.Product{WorkspaceID: a.Workspace.ID, Name: name, SKU: sku, Unit: "each",
			Price: price, StockQuantity: 5, Status: domain.ProductStatusActive}, a.User)
		if err != nil {
			t.Fatal(err)
		}
		if err := repository.SaveOnlinePublishing(ctx, pool, a.Workspace.ID, made.ID, p); err != nil {
			t.Fatal(err)
		}
	}

	addManual(s.owner, "Manual tea", "MAN-1", "8.00", "5")
	addManual(s.owner, "Manual gift card", "MAN-2", "0.00", "3")
	// The last row repeats a manual product's SKU, so the import skips it.
	importCSV(s.owner, s.ownerWS, "Imported mug,IMP-1,6.50,4,each\r\nImported poster,IMP-2,,2,each\r\nImported sticker,IMP-3,1.25,0,each\r\nTea again,MAN-1,3.00,1,each\r\n", 3)
	live(owner, "Live jam", "LIVE-1", 5, repository.OnlinePublishing{Published: true, PriceCents: 999, Pickup: true, Delivery: true})
	live(owner, "Live card", "LIVE-2", 4, repository.OnlinePublishing{Published: true, PriceCents: 400, Delivery: true})

	addManual(s.other, "Theirs manual", "T-MAN", "3.00", "2")
	importCSV(s.other, s.otherWS, "Theirs imported,T-IMP,2.00,2,each\r\n", 1)
	live(other, "Theirs live", "T-LIVE", 6, repository.OnlinePublishing{Published: true, PriceCents: 600, Pickup: true})

	for _, name := range []string{"Manual tea", "Manual gift card", "Imported mug", "Imported poster", "Imported sticker", "Live jam", "Live card"} {
		var id int
		if err := pool.QueryRow(ctx, `SELECT id FROM products WHERE workspace_id = $1 AND name = $2`, s.ownerWS, name).Scan(&id); err != nil {
			t.Fatalf("product %q was not created: %v", name, err)
		}
		s.ids[name] = id
	}
	for _, name := range []string{"Theirs manual", "Theirs imported", "Theirs live"} {
		var id int
		if err := pool.QueryRow(ctx, `SELECT id FROM products WHERE workspace_id = $1 AND name = $2`, s.otherWS, name).Scan(&id); err != nil {
			t.Fatalf("product %q was not created: %v", name, err)
		}
		s.theirs[name] = id
	}
	return s
}

// reviewCard returns the part of the page that belongs to one product, or
// "" when the product is not listed.
func reviewCard(t *testing.T, body string, id int) string {
	t.Helper()
	start := strings.Index(body, `<h2 id="product-`+strconv.Itoa(id)+`">`)
	if start < 0 {
		return ""
	}
	end := strings.Index(body[start:], "</form>")
	if end < 0 {
		t.Fatalf("product %d: card is not closed", id)
	}
	return body[start : start+end]
}

// Products that came in by hand, by import and by bulk publishing show the
// same review, each with the right blocking issues, warnings and fix links;
// bulk publishing leaves what is already online exactly as it was and
// never publishes a blocked product; and a second business sees and
// changes none of it.
func TestCatalogReviewByProductSource(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_catalog_sources")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	app := secureHandler(buildRoutes(render.NewRenderer(loadTemplates(t), false), pool), false)
	s := seedCatalogSources(t, ctx, pool, app)
	id := s.ids
	idStr := func(name string) string { return strconv.Itoa(id[name]) }

	has := func(what, body, want string, present bool) {
		t.Helper()
		if strings.Contains(body, want) != present {
			t.Errorf("%s: contains %q = %v, want %v", what, want, !present, present)
		}
	}
	// snap is the whole stored row, so any change at all shows up.
	snap := func(ids ...int) map[int]string {
		t.Helper()
		want := make([]int64, len(ids))
		for i, n := range ids {
			want[i] = int64(n)
		}
		rows, err := pool.Query(ctx, `SELECT id, to_jsonb(p)::text FROM products p WHERE id = ANY($1::bigint[])`, want)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		out := map[int]string{}
		for rows.Next() {
			var n int
			var row string
			if err := rows.Scan(&n, &row); err != nil {
				t.Fatal(err)
			}
			out[n] = row
		}
		if len(out) != len(ids) {
			t.Fatalf("snapshot found %d of %d products", len(out), len(ids))
		}
		return out
	}
	same := func(what string, before map[int]string) {
		t.Helper()
		for n, row := range snap(keys(before)...) {
			if row != before[n] {
				t.Errorf("%s: product %d changed:\n before %s\n after  %s", what, n, before[n], row)
			}
		}
	}
	online := func(name string) (published, pickup bool, cents int64) {
		t.Helper()
		if err := pool.QueryRow(ctx, `SELECT online_published, online_pickup, COALESCE((online_price*100)::bigint,0) FROM products WHERE id = $1`, id[name]).Scan(&published, &pickup, &cents); err != nil {
			t.Fatal(err)
		}
		return
	}

	// Review before anything is published. Blocking issues are marked Fix,
	// warnings Check, and each links to what fixes it.
	body := s.owner.page("/online-store/products")
	type want struct {
		fix, check []string // text that must appear under Fix and under Check
		links      []string // links that must be on the card
	}
	expect := map[string]want{
		"Manual tea":       {check: []string{"No photo"}, links: []string{`href="/products/` + idStr("Manual tea") + `"`}},
		"Manual gift card": {fix: []string{"No online price"}, check: []string{"No photo"}, links: []string{`href="#price-` + idStr("Manual gift card") + `"`, `href="/products/` + idStr("Manual gift card") + `"`}},
		"Imported mug":     {check: []string{"No photo"}, links: []string{`href="/products/` + idStr("Imported mug") + `"`}},
		"Imported poster":  {fix: []string{"No online price"}, check: []string{"No photo"}, links: []string{`href="#price-` + idStr("Imported poster") + `"`}},
		"Imported sticker": {check: []string{"AumKeeper has no stock for it", "No photo"}, links: []string{`href="/products/` + idStr("Imported sticker") + `"`}},
		"Live jam":         {check: []string{"No photo"}, links: []string{`href="/products/` + idStr("Live jam") + `"`}},
		"Live card":        {fix: []string{"Not offered for pickup"}, check: []string{"No photo"}, links: []string{`href="#product-` + idStr("Live card") + `"`}},
	}
	for name, w := range expect {
		card := reviewCard(t, body, id[name])
		if card == "" {
			t.Errorf("%s is missing from the review", name)
			continue
		}
		for _, f := range w.fix {
			has(name, card, f, true)
		}
		for _, c := range w.check {
			has(name, card, c, true)
		}
		for _, l := range w.links {
			has(name, card, l, true)
		}
		// Blocking and warning lists are separate: Fix lines come first,
		// and a product with none has no Fix line at all.
		fix, check := strings.Index(card, "<strong>Fix:</strong>"), strings.Index(card, "Check:")
		if (len(w.fix) > 0) != (fix >= 0) {
			t.Errorf("%s: Fix marker present = %v, want %v", name, fix >= 0, len(w.fix) > 0)
		}
		if check < 0 {
			t.Errorf("%s: no Check marker", name)
		}
		if fix >= 0 && check >= 0 && fix > check {
			t.Errorf("%s: a warning is listed before a blocking issue", name)
		}
		if strings.Count(card, "<strong>Fix:</strong>") != len(w.fix) {
			t.Errorf("%s: %d blocking issues listed, want %d", name, strings.Count(card, "<strong>Fix:</strong>"), len(w.fix))
		}
		if strings.Count(card, "Check:") != len(w.check) {
			t.Errorf("%s: %d warnings listed, want %d", name, strings.Count(card, "Check:"), len(w.check))
		}
		// Every link on the card goes somewhere that exists: a field on
		// this page, or a page the owner can open.
		for _, m := range regexp.MustCompile(`<li>.*?href="([^"]+)"`).FindAllStringSubmatch(card, -1) {
			href := m[1]
			if strings.HasPrefix(href, "#") {
				if !strings.Contains(body, `id="`+href[1:]+`"`) {
					t.Errorf("%s: link %s has no target on the page", name, href)
				}
			} else if rec := s.owner.do(http.MethodGet, href, nil); rec.Code != http.StatusOK {
				t.Errorf("%s: link %s returned %d", name, href, rec.Code)
			}
		}
	}
	// The whole catalog: Manual gift card, Imported poster and Live card
	// are blocked; the four others are only worth a second look.
	has("summary", body, "3 in your catalog can't be sold yet.", true)
	has("summary", body, "4 more to double-check.", true)
	has("summary", body, "Review only the 3 not yet online", true)
	// The manual products really are the manual form's: the repeated SKU
	// in the import was skipped, not created twice.
	var tea int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM products WHERE workspace_id = $1 AND lower(sku) = 'man-1'`, s.ownerWS).Scan(&tea); err != nil || tea != 1 {
		t.Errorf("SKU MAN-1 is on %d products (%v), want 1", tea, err)
	}

	// The subset that "Sell all online" would add: the priced products that
	// are not online. Blocked ones are not offered.
	waiting := s.owner.page("/online-store/products?show=waiting")
	for name, listed := range map[string]bool{"Manual tea": true, "Imported mug": true, "Imported sticker": true,
		"Manual gift card": false, "Imported poster": false, "Live jam": false, "Live card": false} {
		if (reviewCard(t, waiting, id[name]) != "") != listed {
			t.Errorf("%s listed in the not-yet-online review = %v, want %v", name, !listed, listed)
		}
	}
	if n := strings.Count(waiting, `name="pick"`); n != 3 {
		t.Errorf("the review offers %d tick boxes, want 3", n)
	}
	has("waiting review", waiting, "3 to double-check", true)
	has("waiting review", waiting, "can't be sold yet", false)

	// Another business sees none of it, and its own counts are its own.
	theirs := s.other.page("/online-store/products")
	for name := range id {
		has("other business page", theirs, name, false)
	}
	for name := range s.theirs {
		has("other business page", theirs, name, true)
	}
	has("other business page", theirs, "3 to double-check", true)
	has("other business page", theirs, "can't be sold yet", false)
	has("first business page", body, "Theirs", false)

	ours := make([]int, 0, len(id))
	for _, n := range id {
		ours = append(ours, n)
	}
	allOurs := snap(ours...)
	// It cannot publish or change our products by id, singly or in bulk.
	rec := s.other.do(http.MethodPost, "/online-store/products", url.Values{"action": {"picked"}, "pick": {
		idStr("Manual tea"), idStr("Imported mug"), idStr("Imported sticker"), idStr("Manual gift card"), idStr("Imported poster")}})
	if loc := rec.Header().Get("Location"); rec.Code != http.StatusSeeOther || loc != "/online-store/products?added=0" {
		t.Errorf("another business picking our products: %d %q, want 303 to ?added=0", rec.Code, loc)
	}
	rec = s.other.do(http.MethodPost, "/online-store/products", url.Values{"id": {idStr("Manual tea")}, "price": {"1.00"}, "published": {"on"}, "pickup": {"on"}})
	if rec.Code != http.StatusBadRequest {
		t.Errorf("another business saving our product: status %d, want 400", rec.Code)
	}
	rec = s.other.do(http.MethodPost, "/online-store/products", url.Values{"action": {"all"}, "confirm": {"yes"},
		"seen": {seenOn(t, s.other.page("/online-store/products?confirm=all"))}, "checked": {"yes"}})
	if loc := rec.Header().Get("Location"); rec.Code != http.StatusSeeOther || loc != "/online-store/products?added=2" {
		t.Errorf("another business selling all: %d %q, want 303 to ?added=2 (its own two)", rec.Code, loc)
	}
	same("another business changed our products", allOurs)
	for name, n := range s.theirs {
		var published bool
		if err := pool.QueryRow(ctx, `SELECT online_published FROM products WHERE id = $1`, n).Scan(&published); err != nil || !published {
			t.Errorf("%s: published = %v (%v), want true", name, published, err)
		}
	}

	// Sell the picked ones: the owner ticks a priced product, a product
	// with no price, and two that are already online.
	keep := snap(id["Live jam"], id["Live card"], id["Manual gift card"], id["Imported poster"], id["Imported mug"], id["Imported sticker"])
	rec = s.owner.do(http.MethodPost, "/online-store/products", url.Values{"action": {"picked"}, "pick": {
		idStr("Manual tea"), idStr("Manual gift card"), idStr("Live jam"), idStr("Live card")}})
	if loc := rec.Header().Get("Location"); rec.Code != http.StatusSeeOther || loc != "/online-store/products?added=1" {
		t.Fatalf("sell the picked ones: %d %q, want 303 to ?added=1", rec.Code, loc)
	}
	if p, pickup, cents := online("Manual tea"); !p || !pickup || cents != 800 {
		t.Errorf("Manual tea after picking: published %v pickup %v price %d, want true true 800", p, pickup, cents)
	}
	same("sell the picked ones", keep)

	// Sell all online: the rest of the priced products come in; the two
	// unpriced ones and the two already online stay exactly as they were.
	teaNow := snap(id["Manual tea"])
	keep = snap(id["Live jam"], id["Live card"], id["Manual gift card"], id["Imported poster"])
	rec = s.owner.do(http.MethodPost, "/online-store/products", url.Values{"action": {"all"}, "confirm": {"yes"},
		"seen": {seenOn(t, s.owner.page("/online-store/products?confirm=all"))}, "checked": {"yes"}})
	if loc := rec.Header().Get("Location"); rec.Code != http.StatusSeeOther || loc != "/online-store/products?added=2" {
		t.Fatalf("sell all online: %d %q, want 303 to ?added=2", rec.Code, loc)
	}
	if p, pickup, cents := online("Imported mug"); !p || !pickup || cents != 650 {
		t.Errorf("Imported mug after selling all: published %v pickup %v price %d, want true true 650", p, pickup, cents)
	}
	if p, pickup, cents := online("Imported sticker"); !p || !pickup || cents != 125 {
		t.Errorf("Imported sticker after selling all: published %v pickup %v price %d, want true true 125", p, pickup, cents)
	}
	same("sell all online", keep)
	same("sell all online (published a moment before)", teaNow)
	for _, name := range []string{"Manual gift card", "Imported poster"} {
		if p, _, _ := online(name); p {
			t.Errorf("%s has no price and must never be published", name)
		}
	}
	// Already online, as they were: the jam keeps its own online price and
	// its delivery option; the card still has no pickup.
	if p, pickup, cents := online("Live jam"); !p || !pickup || cents != 999 {
		t.Errorf("Live jam: published %v pickup %v price %d, want true true 999", p, pickup, cents)
	}
	if p, pickup, cents := online("Live card"); !p || pickup || cents != 400 {
		t.Errorf("Live card: published %v pickup %v price %d, want true false 400", p, pickup, cents)
	}

	// The review afterwards: nothing is left to add, the blocked three are
	// still blocked, and the newly online products are clean of blockers.
	after := s.owner.page("/online-store/products")
	has("after selling", after, `name="action" value="all"`, false)
	has("after selling", after, "Review only the", false)
	has("after selling", after, "3 in your catalog can't be sold yet.", true)
	has("after selling", after, "4 more to double-check.", true)
	for name, published := range map[string]bool{"Manual tea": true, "Imported mug": true, "Imported sticker": true, "Live jam": true, "Live card": true,
		"Manual gift card": false, "Imported poster": false} {
		card := reviewCard(t, after, id[name])
		has(name+" after selling", card, `name="published" checked`, published)
	}
	for _, name := range []string{"Manual tea", "Imported mug", "Imported sticker", "Live jam"} {
		has(name+" after selling", reviewCard(t, after, id[name]), "<strong>Fix:</strong>", false)
	}
	for _, name := range []string{"Manual gift card", "Imported poster", "Live card"} {
		has(name+" after selling", reviewCard(t, after, id[name]), "<strong>Fix:</strong>", true)
	}
	has("after selling", after, "Theirs", false)
}

func keys(m map[int]string) []int {
	out := make([]int, 0, len(m))
	for n := range m {
		out = append(out, n)
	}
	return out
}
