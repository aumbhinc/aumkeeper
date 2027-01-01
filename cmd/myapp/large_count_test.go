package main

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"aumkeeper/internal/services"

	"github.com/chromedp/chromedp"
)

var typedItem = regexp.MustCompile(`<input name="item" list="pu-products" value="([^"]*)"`)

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
	// A refused order comes back with every product as it was typed, found or
	// not, in its own row, and is not saved (review of #1769).
	for _, items := range [][]string{{"ZIN-1", "NOT-A-SKU", "S-1", "S-2", "S-3", "S-4"}, {"S-1", "", ` "><script> `, "", ""}} {
		rec := order("typed-order-refused-2", items...)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%q: %d, want it refused", items, rec.Code)
		}
		var kept, want []string
		for _, m := range typedItem.FindAllStringSubmatch(rec.Body.String(), -1) {
			kept = append(kept, m[1])
		}
		for _, item := range items {
			want = append(want, html.EscapeString(item))
		}
		if !slices.Equal(kept, want) {
			t.Errorf("the refused order came back with %q, want %q", kept, want)
		}
		if strings.Contains(rec.Body.String(), `"><script> `) {
			t.Error("a typed product is not escaped")
		}
	}
	// One line more than an order can have is left off the form, and it says so.
	many := make([]string, 201)
	for i := range many {
		many[i] = fmt.Sprintf("S-%d", i+1+i/49) // every 50th is not for sale
	}
	if rec := order("typed-order-refused-3", many...); rec.Code != http.StatusBadRequest || len(typedItem.FindAllString(rec.Body.String(), -1)) != 200 ||
		!strings.Contains(rec.Body.String(), "An order can have at most 200 lines") || !strings.Contains(rec.Body.String(), "You sent 201 lines, and this form can hold 200.") {
		t.Errorf("201 lines: %d, %d came back, or the message is missing", rec.Code, len(typedItem.FindAllString(rec.Body.String(), -1)))
	}
	// A quantity without a product is refused by its line, never left out.
	gap := order("typed-order-refused-5", "S-1", "", "S-2")
	if !strings.Contains(gap.Body.String(), "Say which product line 2 is, or clear the line.") || gap.Code != http.StatusBadRequest {
		t.Errorf("a typed order with a quantity and no product: %d, or its line isn't named", gap.Code)
	}
	if kept := typedItem.FindAllStringSubmatch(gap.Body.String(), -1); len(kept) != 5 || kept[0][1] != "S-1" || kept[1][1] != "" || kept[2][1] != "S-2" ||
		strings.Count(gap.Body.String(), `name="units" value="3"`) != 3 {
		t.Errorf("the refused order came back as %q", kept)
	}
	// 200 lines fit, and nothing is said about lines left off.
	if rec := order("typed-order-refused-4", append(many[:199:199], "NOT-A-SKU")...); len(typedItem.FindAllString(rec.Body.String(), -1)) != 200 || strings.Contains(rec.Body.String(), "You sent") {
		t.Error("200 lines don't all come back, or are said not to")
	}
	var saved int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM purchase_orders WHERE workspace_id = $1`, s.ws).Scan(&saved); err != nil || saved != 0 {
		t.Errorf("refused orders saved %d orders (%v)", saved, err)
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

// Numbers typed on this device for more products than one request for rows
// may name all come back after a reload, and a count sent before they are
// back only counts, and only clears, the numbers that were on the form. A
// kept number for a product on the page is filled in even when the others
// can't be loaded, and is never cleared as sent while its box is blank
// (#1395 reviews of #1775).
func TestLargeCatalogCountKeepsEveryTypedNumber(t *testing.T) {
	s := newLargeCatalogTill(t, "e2e_large_count_kept", 800, chromedp.EmulateViewport(390, 844, chromedp.EmulateMobile))
	run := func(what string, actions ...chromedp.Action) { t.Helper(); s.run(t, what, actions...) }
	wait := func(what, expr string) { t.Helper(); s.wait(t, what, expr) }
	ctx := context.Background()

	run("open Count stock", chromedp.Navigate(s.base+"/products/counts"), chromedp.WaitVisible("#count-list li", chromedp.ByQuery))
	var onPage []int
	run("read the first page", chromedp.Evaluate(`[...document.querySelectorAll('#count-list input[name^="count-"]')].map(i => Number(i.name.slice(6)))`, &onPage))
	if len(onPage) != services.ProductPage {
		t.Fatalf("the first page has %d products", len(onPage))
	}
	// 600 active products not on the page, more than maxCountIDs, one that
	// is no longer active, and one on the page.
	var kept []int
	var inactive int
	if err := s.pool.QueryRow(ctx, `SELECT array_agg(id ORDER BY id) FROM (SELECT id FROM products
		WHERE workspace_id = $1 AND status = 'active' AND NOT id = ANY($2) ORDER BY id LIMIT 600) p`, s.ws, onPage).Scan(&kept); err != nil {
		t.Fatal(err)
	}
	if err := s.pool.QueryRow(ctx, `SELECT id FROM products WHERE workspace_id = $1 AND status = 'inactive' ORDER BY id LIMIT 1`, s.ws).Scan(&inactive); err != nil {
		t.Fatal(err)
	}
	if len(kept) != 600 {
		t.Fatalf("only %d products to keep numbers for", len(kept))
	}
	draft := map[string]any{}
	for i, id := range append(kept, inactive) {
		draft[strconv.Itoa(id)] = map[string]string{"v": strconv.Itoa(i%9 + 1)}
	}
	second := fmt.Sprintf("count-%d", onPage[1])
	draft[strconv.Itoa(onPage[1])] = map[string]string{"v": "8"}
	set, err := json.Marshal(map[string]any{"n": draft, "sent": map[string]any{}})
	if err != nil {
		t.Fatal(err)
	}
	const key = `"aumkeeper.count." + document.getElementById("stock-count").dataset.business`
	run("keep 602 typed numbers on this device", chromedp.Evaluate(`localStorage.setItem(`+key+`, `+strconv.Quote(string(set))+`)`, nil))

	stored := `Object.keys(JSON.parse(localStorage.getItem(` + key + `)).n)`
	allBack := fmt.Sprintf(`[%s].every((id, i) => document.getElementById("count-" + id)?.value === String(i %% 9 + 1))`, strings.Trim(strings.Join(strings.Fields(fmt.Sprint(kept)), ","), "[]"))
	run("reload", chromedp.Reload())
	wait("all 601 are back, the inactive one dropped", allBack+` && document.getElementById("`+second+`").value === "8"
		&& document.getElementById("scan-restored").textContent === "601 numbers typed earlier on this device are filled in."
		&& `+stored+`.length === 601 && !`+stored+`.includes("`+strconv.Itoa(inactive)+`")`)

	// The rows can't be loaded: the number kept for a product on the page is
	// still filled in, and the others stay on the device.
	s.down.Store(true)
	first := fmt.Sprintf("count-%d", onPage[0])
	run("reload without a connection to the rows", chromedp.Reload())
	wait("the page says so, with the number on the page filled in", `document.getElementById("scan-restored").textContent
			=== "1 number typed earlier on this device is filled in. Others could not be loaded. Check the connection and reload the page."
		&& document.getElementById("`+second+`").value === "8"
		&& !document.querySelector('form[method="post"][action="/products/counts"] button[type=submit]').disabled`)
	// A box that doesn't hold its kept number posts it blank, so the count
	// must not clear that number as sent.
	run("blank the kept number's box, as if never filled", chromedp.Evaluate(`document.getElementById("`+second+`").value = ""`, nil))
	run("count a product on the page", chromedp.SendKeys("#"+first, "5", chromedp.ByQuery))
	run("review", chromedp.Click(`form[method="post"][action="/products/counts"] button[type=submit]`, chromedp.ByQuery), chromedp.WaitVisible(".sc-nums", chromedp.ByQuery))
	wait("only the number on the form is sent", `(() => { const d = JSON.parse(localStorage.getItem(`+key+`)), sent = Object.values(d.sent);
		return sent.length === 1 && Object.keys(sent[0]).join() === "`+strconv.Itoa(onPage[0])+`" && Object.keys(d.n).length === 602 })()`)
	run("discard the count", chromedp.Click(`button[value=discard]`, chromedp.ByQuery), chromedp.WaitNotPresent(`button[value=discard]`, chromedp.ByQuery))

	s.down.Store(false)
	run("count again", chromedp.Navigate(s.base+"/products/counts"), chromedp.WaitVisible("#count-list li", chromedp.ByQuery))
	wait("the 601 not counted are still kept and back", allBack+` && document.getElementById("`+second+`").value === "8"
		&& document.getElementById("scan-restored").textContent === "601 numbers typed earlier on this device are filled in."
		&& document.getElementById("`+first+`").value === "" && `+stored+`.length === 601`)

	// Counting by scanning adds to a kept number, never starts it again from
	// a blank box: while the other rows load, and after they couldn't be.
	// kept[16] and kept[25] have 8 kept, as the product on the page has.
	code := func(id int) string { return strconv.Itoa(100000000000+id) + "\r" }
	keptValue := func(id int) string {
		return `JSON.parse(localStorage.getItem(` + key + `)).n["` + strconv.Itoa(id) + `"]?.v`
	}
	box := func(id int) string { return `document.getElementById("count-` + strconv.Itoa(id) + `")?.value` }
	const reviewDisabled = `document.querySelector('form[method="post"][action="/products/counts"] button[type=submit]').disabled`
	run("count by scanning", chromedp.Evaluate(`document.getElementById("scan-adds").click()`, nil))
	s.delay.Store(int64(3 * time.Second))
	run("reload with slow rows", chromedp.Reload(), chromedp.WaitVisible("#count-list li", chromedp.ByQuery))
	wait("the number on the page is filled in while the others load", reviewDisabled+` && `+box(onPage[1])+` === "8" && !document.getElementById("count-`+strconv.Itoa(kept[16])+`")`)
	run("scan the product on the page", chromedp.SendKeys("#scan-box", code(onPage[1]), chromedp.ByQuery))
	run("scan a product whose row is still loading", chromedp.SendKeys("#scan-box", code(kept[16]), chromedp.ByQuery))
	wait("both counted on from 8", box(onPage[1])+` === "9" && `+keptValue(onPage[1])+` === "9" && `+box(kept[16])+` === "9" && `+keptValue(kept[16])+` === "9"`)
	s.delay.Store(0)
	wait("the rest are back", `!`+reviewDisabled+` && document.getElementById("scan-restored").textContent === "601 numbers typed earlier on this device are filled in."
		&& `+box(onPage[1])+` === "9" && `+box(kept[16])+` === "9" && `+box(kept[25])+` === "8"`)

	s.down.Store(true)
	run("reload without a connection to the rows", chromedp.Reload(), chromedp.WaitVisible("#count-list li", chromedp.ByQuery))
	wait("the others could not be loaded", `document.getElementById("scan-restored").textContent.includes("could not be loaded")
		&& !document.getElementById("count-`+strconv.Itoa(kept[25])+`")`)
	s.down.Store(false)
	run("scan a product whose row couldn't be loaded", chromedp.SendKeys("#scan-box", code(kept[25]), chromedp.ByQuery))
	wait("counted on from 8", box(kept[25])+` === "9" && `+keptValue(kept[25])+` === "9"
		&& document.getElementById("scan-status").textContent.endsWith("Counted so far: 9")`)
	run("find another whose row couldn't be loaded", chromedp.SendKeys("#count-q", strconv.Itoa(100000000000+kept[7]), chromedp.ByQuery))
	wait("its kept number is in its box", box(kept[7])+` === "8" && `+keptValue(kept[7])+` === "8"`)
}

// Where products are chosen from a list, every row of the form carries the
// list, so a hand-made order with many rows must not come back whole: that
// was a 34 MB page (review of #1830).
func TestListedCatalogRefusedOrderStaysSmall(t *testing.T) {
	ctx := context.Background()
	s := newLargeCatalog(t, ctx, largeCatalogDB(t), "listed_refused", 2030)
	var supplier, listed int
	if err := s.pool.QueryRow(ctx, `INSERT INTO suppliers (workspace_id, name) VALUES ($1, 'Acme') RETURNING id`, s.ws).Scan(&supplier); err != nil {
		t.Fatal(err)
	}
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM products WHERE workspace_id = $1 AND status = 'active'`, s.ws).Scan(&listed); err != nil || listed < 1900 || listed >= 2000 {
		t.Fatalf("%d products are listed (%v), want nearly 2,000", listed, err)
	}
	send := func(rows int) string {
		t.Helper()
		form := url.Values{"token": {"listed-order-refused"}, "supplier": {strconv.Itoa(supplier)}}
		for i := range rows {
			units := "1"
			if i == 0 {
				units = "bad"
			}
			form["product"] = append(form["product"], strconv.Itoa(s.zebra))
			form["units"] = append(form["units"], units)
			form["caseUnits"] = append(form["caseUnits"], "")
			form["cost"] = append(form["cost"], "1.00")
		}
		// Empty rows in between don't push out the filled ones.
		for range 30 {
			for _, name := range []string{"product", "units", "caseUnits", "cost"} {
				form[name] = append([]string{""}, form[name]...)
			}
		}
		rec := s.owner.do(http.MethodPost, "/purchasing/orders", form)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("%d rows: %d, want it refused", rows, rec.Code)
		}
		return rec.Body.String()
	}
	body := send(200)
	t.Logf("200 rows refused: %d KB", len(body)/1000)
	if len(body) > 6_000_000 {
		t.Errorf("200 rows come back as %.1f MB, want under 6 MB", float64(len(body))/1e6)
	}
	if n := strings.Count(body, `<select name="product"`); n != 20 {
		t.Errorf("%d rows came back, want 20", n)
	}
	if !strings.Contains(body, "You sent 200 lines, and this form can hold 20.") {
		t.Error("the page doesn't say that lines were left off")
	}
	body = send(7)
	if n := strings.Count(body, fmt.Sprintf(`<option value="%d" selected>`, s.zebra)); n != 7 || strings.Contains(body, "You sent") {
		t.Errorf("%d of 7 filled rows came back among empty ones, or the page says some were left off", n)
	}
	// 26 rows, six of them only a quantity: the first of those is named, as
	// numbered on the form that comes back, and nothing is saved without them.
	var ids []int
	if err := s.pool.QueryRow(ctx, `SELECT array_agg(id ORDER BY id) FROM (SELECT id FROM products WHERE workspace_id = $1 AND status = 'active' ORDER BY id LIMIT 26) p`, s.ws).Scan(&ids); err != nil {
		t.Fatal(err)
	}
	form := url.Values{"token": {"listed-order-26-rows"}, "supplier": {strconv.Itoa(supplier)}}
	for i, id := range ids {
		product, cost := strconv.Itoa(id), "1.00"
		if i >= 4 && i < 10 {
			product, cost = "", ""
		}
		form["product"], form["units"], form["caseUnits"], form["cost"] = append(form["product"], product), append(form["units"], "2"), append(form["caseUnits"], ""), append(form["cost"], cost)
	}
	for _, blank := range []bool{false, true} {
		want := "Say which product line 5 is, or clear the line."
		if blank { // an empty row before it goes, so it is still line 5
			for _, name := range []string{"product", "units", "caseUnits", "cost"} {
				form[name] = append([]string{" "}, form[name]...)
			}
		}
		rec := s.owner.do(http.MethodPost, "/purchasing/orders", form)
		if body := rec.Body.String(); rec.Code != http.StatusBadRequest || !strings.Contains(body, want) || !strings.Contains(body, "You sent 26 lines, and this form can hold 20.") {
			t.Errorf("26 rows, six without a product (an empty row first: %v): %d, or the messages are missing", blank, rec.Code)
		}
	}
	var saved int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM purchase_orders WHERE workspace_id = $1`, s.ws).Scan(&saved); err != nil || saved != 0 {
		t.Errorf("refused orders saved %d orders (%v)", saved, err)
	}
}

// A made-to-order dish has no stock to count or buy: a large catalog's
// Count stock page and its search never offer it, and a purchase order that
// types it is refused, as the lists of a small catalog leave it out (#1158,
// #1395).
func TestLargeCatalogLeavesOutDishes(t *testing.T) {
	ctx := context.Background()
	s := newLargeCatalog(t, ctx, largeCatalogDB(t), "large_dishes", 2100)
	var dish, supplier, stocked int
	if err := s.pool.QueryRow(ctx, `INSERT INTO products (workspace_id, sku, name, category, unit, price, cost, stock_quantity, status, track_stock)
		VALUES ($1, 'DISH-1', 'Aardvark lamb curry', 'Mains', 'each', 14, 4, 0, 'active', false) RETURNING id`, s.ws).Scan(&dish); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `INSERT INTO product_codes (workspace_id, product_id, kind, code) VALUES ($1, $2, 'barcode', '049000099997')`, s.ws, dish); err != nil {
		t.Fatal(err)
	}
	if err := s.pool.QueryRow(ctx, `INSERT INTO suppliers (workspace_id, name) VALUES ($1, 'Acme') RETURNING id`, s.ws).Scan(&supplier); err != nil {
		t.Fatal(err)
	}
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM products WHERE workspace_id = $1 AND status = 'active' AND track_stock`, s.ws).Scan(&stocked); err != nil {
		t.Fatal(err)
	}

	page := s.owner.page("/products/counts")
	if slices.Contains(countIDs(page), dish) || strings.Contains(page, "lamb curry") {
		t.Error("Count stock offers the dish on its first page")
	}
	for _, want := range []string{fmt.Sprintf(`data-found="%d"`, stocked), fmt.Sprintf("You have %d products.", stocked)} {
		if !strings.Contains(page, want) {
			t.Errorf("Count stock has no %s: the dish is counted among the products", want)
		}
	}
	for _, path := range []string{"/products/counts/rows?q=lamb+curry", "/products/counts/rows?q=DISH-1", "/products/counts/rows?q=049000099997",
		fmt.Sprintf("/products/counts/rows?ids=%d", dish), "/products/counts?q=lamb+curry"} {
		if body := s.owner.page(path); slices.Contains(countIDs(body), dish) || strings.Contains(body, "lamb curry") {
			t.Errorf("GET %s offers the dish to count", path)
		}
	}

	purchasing := s.owner.page("/purchasing")
	if !strings.Contains(purchasing, `<input name="item" list="pu-products"`) || strings.Contains(purchasing, "lamb curry") {
		t.Error("the purchase order form is not typed, or suggests the dish")
	}
	if buy := s.owner.page("/purchasing/buy"); strings.Contains(buy, "lamb curry") {
		t.Error("Record a purchase suggests the dish")
	}
	for _, item := range []string{"Aardvark lamb curry", "Aardvark lamb curry (DISH-1)", "dish-1", "049000099997"} {
		form := url.Values{"token": {"typed-dish-order-1"}, "supplier": {strconv.Itoa(supplier)},
			"item": {item}, "units": {"3"}, "caseUnits": {""}, "cost": {"1.50"}}
		if rec := s.owner.do(http.MethodPost, "/purchasing/orders", form); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "is not an active product") {
			t.Errorf("a purchase order for %q: %d, want it refused", item, rec.Code)
		}
	}
	var lines int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM purchase_order_lines WHERE product_id = $1`, dish).Scan(&lines); err != nil || lines != 0 {
		t.Errorf("the dish is on %d purchase order lines (%v)", lines, err)
	}
}
