package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"aumkeeper/internal/services"

	"github.com/chromedp/chromedp"
)

var countInputID = regexp.MustCompile(`name="count-(\d+)"`)

func countIDs(html string) []int {
	var out []int
	for _, m := range countInputID.FindAllStringSubmatch(html, -1) {
		id, _ := strconv.Atoi(m[1])
		out = append(out, id)
	}
	return out
}

// With 10,000 products Count stock sends a page of them, not 3.6 MB, and
// every active product of this business can still be found, scanned and
// counted (#1395).
func TestLargeCatalogCount(t *testing.T) {
	ctx := context.Background()
	s := newLargeCatalog(t, ctx, largeCatalogDB(t), "large_count", 10000)

	t.Run("a page, not the whole catalog", func(t *testing.T) {
		body := s.owner.page("/products/counts")
		t.Logf("/products/counts: %d KB", len(body)/1000)
		if len(body) >= 1_000_000 {
			t.Errorf("Count stock sends %.1f MB; want under 1 MB", float64(len(body))/1e6)
		}
		ids := countIDs(body)
		if len(ids) != services.ProductPage || slices.Contains(ids, s.zebra) || slices.Contains(ids, s.zinnia) {
			t.Errorf("the first page has %d products (zebra or zinnia among them: %v)", len(ids), slices.Contains(ids, s.zebra))
		}
		for _, want := range []string{`id="count-find"`, `data-found="9802"`, `data-next="100"`, "You have 9802 products. The first 100 by name are below"} {
			if !strings.Contains(body, want) {
				t.Errorf("the page has no %s", want)
			}
		}
		next := countIDs(s.owner.page("/products/counts/rows?offset=100"))
		if len(next) != services.ProductPage || slices.ContainsFunc(next, func(id int) bool { return slices.Contains(ids, id) }) {
			t.Errorf("the next page: %d products, some repeated", len(next))
		}
	})

	t.Run("finds any active product", func(t *testing.T) {
		for _, q := range []string{"zebra ginger", "ZGB-1", "049000099991"} {
			if got := countIDs(s.owner.page("/products/counts/rows?q=" + url.QueryEscape(q))); !slices.Equal(got, []int{s.zebra}) {
				t.Errorf("%q found %v, want %d", q, got, s.zebra)
			}
			if got := countIDs(s.owner.page("/products/counts?q=" + url.QueryEscape(q))); !slices.Equal(got, []int{s.zebra}) {
				t.Errorf("the page without its script: %q found %v", q, got)
			}
		}
		if got := countIDs(s.owner.page(fmt.Sprintf("/products/counts/rows?ids=%d,%d,x", s.zinnia, s.zebra))); !slices.Equal(got, []int{s.zebra, s.zinnia}) {
			t.Errorf("by ID: %v", got)
		}
		// Not active, or another business's: never.
		for _, path := range []string{"/products/counts/rows?q=zebra", "/products/counts/rows?q=049000099996", "/products/counts/rows?q=049000099993",
			fmt.Sprintf("/products/counts/rows?ids=%d", s.rival), "/products/counts?q=zebra"} {
			body := s.owner.page(path)
			if strings.Contains(body, "rival brew") || strings.Contains(body, "Zebra retired") || slices.Contains(countIDs(body), s.rival) {
				t.Errorf("GET %s offers a product that can't be counted here", path)
			}
		}
		if body := s.owner.page("/products/counts/rows?q=nothing+like+this"); !strings.Contains(body, `data-found="0"`) || len(countIDs(body)) != 0 {
			t.Errorf("a search with no match: %.200s", body)
		}
		s.owner.page("/products/counts/rows?q=%00%ff")
		if rec := s.member.do(http.MethodGet, "/products/counts/rows?q=zebra", nil); rec.Code != http.StatusForbidden {
			t.Errorf("a member gets the rows: %d", rec.Code)
		}
	})

	t.Run("a product not on the first page is counted", func(t *testing.T) {
		// A refused form brings back what was typed, with its product.
		rec := s.owner.do(http.MethodPost, "/products/counts", url.Values{"token": {"big-1"}, "count-" + strconv.Itoa(s.zinnia): {"7"}, "count-" + strconv.Itoa(s.zebra): {"-1"}})
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), fmt.Sprintf(`name="count-%d" value="7"`, s.zinnia)) {
			t.Fatalf("refused count: %d, zinnia's 7 kept: %v", rec.Code, strings.Contains(rec.Body.String(), fmt.Sprintf(`name="count-%d" value="7"`, s.zinnia)))
		}
		rec = s.owner.do(http.MethodPost, "/products/counts", url.Values{"token": {"big-2"}, "count-" + strconv.Itoa(s.zinnia): {"7"}})
		if rec.Code != http.StatusSeeOther {
			t.Fatalf("count: %d %.300s", rec.Code, rec.Body.String())
		}
		if review := s.owner.page(rec.Header().Get("Location")); !strings.Contains(review, "Zinnia seeds") {
			t.Error("the count's review doesn't have the product")
		}
	})
}

// In a browser: a product that isn't on the page is scanned or found, and
// what was typed stays through searches, more rows and a reload (#1395).
func TestLargeCatalogCountInBrowser(t *testing.T) {
	s := newLargeCatalogTill(t, "e2e_large_count", 400, chromedp.EmulateViewport(390, 844, chromedp.EmulateMobile))
	run := func(what string, actions ...chromedp.Action) { t.Helper(); s.run(t, what, actions...) }
	wait := func(what, expr string) { t.Helper(); s.wait(t, what, expr) }
	const shown = `document.querySelectorAll("#count-list li:not([hidden])").length`
	zebra, zinnia := fmt.Sprintf("count-%d", s.zebra), fmt.Sprintf("count-%d", s.zinnia)
	value := func(id string) string { return `document.getElementById("` + id + `")?.value` }

	run("open Count stock", chromedp.Navigate(s.base+"/products/counts"), chromedp.WaitVisible("#count-list li", chromedp.ByQuery))
	wait("the first page", shown+` === 100 && !document.getElementById("`+zebra+`") && !document.getElementById("count-filter")`)

	run("scan a product that isn't on the page", chromedp.SendKeys("#scan-box", "049000099991\r", chromedp.ByQuery))
	wait("its row is added and ready", `document.activeElement.id === "`+zebra+`"`)
	run("count it", chromedp.SendKeys("#"+zebra, "6", chromedp.ByQuery))

	run("find another", chromedp.SendKeys("#count-q", "zinnia", chromedp.ByQuery))
	wait("only it", shown+` === 1 && document.getElementById("`+zinnia+`") && !document.getElementById("`+zinnia+`").closest("li").hidden
		&& document.getElementById("count-shown").textContent === "1 product matches."`)
	run("count it", chromedp.SendKeys("#"+zinnia, "4", chromedp.ByQuery))

	run("clear the search", chromedp.Evaluate(`const q = document.getElementById("count-q"); q.value = ""; q.dispatchEvent(new Event("input"))`, nil))
	wait("the first page again, the counts kept", shown+` === 100 && `+value(zebra)+` === "6" && `+value(zinnia)+` === "4"`)
	run("show more", chromedp.Evaluate(`document.getElementById("count-more").click()`, nil))
	wait("two pages", shown+` === 200`)

	run("reload", chromedp.Reload())
	wait("the typed numbers are back with their products", value(zebra)+` === "6" && `+value(zinnia)+` === "4"
		&& document.getElementById("scan-restored").textContent.includes("2 numbers")`)
	run("review", chromedp.Click(`form[method="post"][action="/products/counts"] button[type=submit]`, chromedp.ByQuery), chromedp.WaitVisible(".sc-nums", chromedp.ByQuery))
	wait("both are on the count", `/^\/products\/counts\/\d+$/.test(location.pathname) && document.body.innerText.includes("Zebra ginger beer") && document.body.innerText.includes("Zinnia seeds")`)
}

// With more products than the new order form can list, products are typed
// and any active one of this business is found; Record a purchase says its
// suggestions stop at 2,000 (#1395).
func TestLargeCatalogPurchasing(t *testing.T) {
	ctx := context.Background()
	s := newLargeCatalog(t, ctx, largeCatalogDB(t), "large_purchasing", 10000)
	var supplier int
	if err := s.pool.QueryRow(ctx, `INSERT INTO suppliers (workspace_id, name) VALUES ($1, 'Acme') RETURNING id`, s.ws).Scan(&supplier); err != nil {
		t.Fatal(err)
	}
	page := s.owner.page("/purchasing")
	for _, want := range []string{`<input name="item" list="pu-products"`, "You have 9,802 products, too many for one list", `<option value="Convenience product number 00001 (S-1)">`} {
		if !strings.Contains(page, want) {
			t.Errorf("the purchasing page has no %s", want)
		}
	}
	if strings.Contains(page, `<select name="product"`) || strings.Contains(page, "Zinnia seeds") {
		t.Error("the purchasing page still lists the products to choose from, or lists them all")
	}
	t.Logf("/purchasing: %d KB", len(page)/1000)
	if buy := s.owner.page("/purchasing/buy"); !strings.Contains(buy, "You have 9,802 products. The first 2,000 by name are suggested") {
		t.Error("Record a purchase doesn't say its suggestions stop")
	}

	order := func(token string, items ...string) *httptest.ResponseRecorder {
		t.Helper()
		form := url.Values{"token": {token}, "supplier": {strconv.Itoa(supplier)}}
		for _, item := range items {
			form["item"] = append(form["item"], item)
			form["units"] = append(form["units"], "3")
			form["caseUnits"] = append(form["caseUnits"], "")
			form["cost"] = append(form["cost"], "1.50")
		}
		return s.owner.do(http.MethodPost, "/purchasing/orders", form)
	}
	for item, want := range map[string]string{
		"Zebra retired":          "“Zebra retired” is not an active product in your catalog",
		"Zebra rival brew":       "“Zebra rival brew” is not an active product",
		"nothing like this":      "is not an active product",
		"Zinnia seeds (ZIN-1) x": "is not an active product",
		"049000099994":           "is not an active product", // a case's barcode
	} {
		if rec := order("typed-order-refused-1", item); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), want) {
			t.Errorf("%q: %d, want %q", item, rec.Code, want)
		}
	}
	rec := order("typed-order-key-0001", "Zinnia seeds (ZIN-1)", "zgb-1")
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("order: %d %.300s", rec.Code, rec.Body.String())
	}
	var products []int
	if err := s.pool.QueryRow(ctx, `SELECT array_agg(l.product_id ORDER BY l.product_id) FROM purchase_order_lines l
		JOIN purchase_orders o ON o.id = l.po_id WHERE o.workspace_id = $1`, s.ws).Scan(&products); err != nil {
		t.Fatal(err)
	}
	if want := []int{s.zebra, s.zinnia}; !slices.Equal(products, want) {
		t.Errorf("the order has %v, want %v", products, want)
	}
}
