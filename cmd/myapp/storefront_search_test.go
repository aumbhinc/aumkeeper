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

	"aumkeeper/db"
	"aumkeeper/internal/render"
)

// TestStorefrontSearchAndCartSummary checks issue 522 through the real
// router: customers can search the whole published catalog and filter by
// category; hidden products never show; the saved cart's count and
// subtotal appear on the store page; and the cart is saved for the whole
// store, retiring the copy older pages saved under /cart.
func TestStorefrontSearchAndCartSummary(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	t.Setenv("BASE_URL", "https://app.test")
	t.Setenv("STOREFRONT_BASE_DOMAIN", "")
	t.Setenv("STOREFRONT_ORDERS_ENABLED", "true")
	t.Setenv("CHECKOUT_SIGNING_KEY", strings.Repeat("k", 32))
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "storefront_search")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	seedScreenshotData(t, ctx, pool) // Corner Shop: coffee, bagel and honey published; oat milk not
	app := secureHandler(buildRoutes(render.NewRenderer(loadTemplates(t), false), pool), false)
	shopper := &browser{t: t, app: app, cookies: map[string]string{}}
	store := "/shop/corner-shop"
	page := func(query string) string {
		t.Helper()
		rec := shopper.do(http.MethodGet, store+query, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s%s: status %d", store, query, rec.Code)
		}
		return rec.Body.String()
	}
	shows := func(body string) string {
		var got []string
		for _, n := range []string{"Cold brew coffee", "Everything bagel", "Local honey 12 oz", "Oat milk 1 L"} {
			// The name links to the product's own page (#1192 WP03).
			if strings.Contains(body, ">"+n+"</a></h3>") || strings.Contains(body, ">"+n+"</h3>") {
				got = append(got, n)
			}
		}
		return strings.Join(got, ", ")
	}

	all := page("")
	if got := shows(all); got != "Cold brew coffee, Everything bagel, Local honey 12 oz" {
		t.Fatalf("whole catalog shows %q", got)
	}
	if !strings.Contains(all, `role="search"`) || !strings.Contains(all, `<option value="Bakery">Bakery</option>`) ||
		strings.Contains(all, "Clear search") || strings.Contains(all, `content="noindex"`) {
		t.Fatal("the store page should offer search and categories, with nothing to clear")
	}
	for _, c := range []struct{ query, want string }{
		{"?q=honey", "Local honey 12 oz"},
		{"?q=" + url.QueryEscape("LOCAL   Honey"), "Local honey 12 oz"}, // any case, every word, extra spaces
		{"?q=" + url.QueryEscape("drinks"), "Cold brew coffee"},         // matches the category too
		{"?category=Bakery", "Everything bagel"},
		{"?q=bagel&category=Drinks", ""},
		{"?q=oat", ""},                         // not published: never found
		{"?q=" + url.QueryEscape("%"), ""},     // typed as text, not a wildcard
		{"?q=" + url.QueryEscape("b_gel"), ""}, // likewise
	} {
		body := page(c.query)
		if got := shows(body); got != c.want {
			t.Errorf("%s shows %q, want %q", c.query, got, c.want)
		}
		if !strings.Contains(body, "Clear search") || !strings.Contains(body, `content="noindex"`) {
			t.Errorf("%s: a filtered page needs Clear search and noindex", c.query)
		}
		if c.want == "" && !strings.Contains(body, "Nothing in this store matches") {
			t.Errorf("%s: no helpful empty state", c.query)
		}
	}
	if body := page("?category=Bakery"); !strings.Contains(body, `<option value="Bakery" selected>`) {
		t.Error("the chosen category is not kept in the filter")
	}

	// The cart: saved for the whole store, and summed on the store page.
	var coffee int
	if err := pool.QueryRow(ctx, `SELECT id FROM products WHERE name = 'Cold brew coffee'`).Scan(&coffee); err != nil {
		t.Fatal(err)
	}
	// A browser with no cart gets exactly one host-only cookie, saved for
	// the whole store.
	rec := shopper.do(http.MethodPost, store+"/cart", url.Values{"qty_" + strconv.Itoa(coffee): {"2"}})
	if rec.Code != http.StatusOK {
		t.Fatalf("add to cart: status %d", rec.Code)
	}
	if c := rec.Result().Cookies(); len(c) != 1 || c[0].Name != "aum_cart" || c[0].Path != store ||
		c[0].Value == "" || c[0].MaxAge <= 0 || c[0].Domain != "" || !c[0].HttpOnly || !c[0].Secure {
		t.Fatalf("first add to cart: want one host-only aum_cart cookie for %s, got %+v", store, c)
	}
	// A browser still holding a cart saved by older pages under /cart has
	// that copy retired (before the current cart is saved) when it next
	// changes its cart.
	legacy := httptest.NewRequest(http.MethodPost, "https://app.test"+store+"/cart?replace=1",
		strings.NewReader(url.Values{"qty_" + strconv.Itoa(coffee): {"2"}}.Encode()))
	legacy.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	legacy.Header.Set("Origin", "https://app.test")
	legacy.AddCookie(&http.Cookie{Name: "aum_cart", Value: shopper.cookies["aum_cart"]})
	rec = httptest.NewRecorder()
	app.ServeHTTP(rec, legacy)
	if rec.Code != http.StatusOK {
		t.Fatalf("add to cart with an older cart: status %d", rec.Code)
	}
	var retired, saved int
	for i, c := range rec.Result().Cookies() {
		if c.Name != "aum_cart" {
			continue
		}
		switch {
		case c.Path == store+"/cart" && c.MaxAge < 0 && i == 0:
			retired++
		case c.Path == store && c.Value != "" && c.MaxAge > 0:
			saved++
		}
	}
	if retired != 1 || saved != 1 {
		t.Fatalf("cart cookie with an older copy: retired first %d, saved for the store %d (want 1 and 1)", retired, saved)
	}
	if body := page(""); !strings.Contains(body, "· 2 items · $9.00") {
		t.Error("the store page does not show the saved cart: 2 items, $9.00")
	}
}
