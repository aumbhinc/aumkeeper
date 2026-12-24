package main

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"
)

// A business with more products than fit on a page counts and orders any of
// them (#1415): the count form shows a page and searches, and an order line
// takes a SKU or barcode.
func TestLargeCatalogCountsAndOrders(t *testing.T) {
	ctx := context.Background()
	s := newLargeCatalog(t, ctx, largeCatalogDB(t), "large_catalog_stock", 2100)
	inputs := regexp.MustCompile(`name="count-(\d+)"`)
	ids := func(body string) (out []string) {
		for _, m := range inputs.FindAllStringSubmatch(body, -1) {
			out = append(out, m[1])
		}
		return out
	}

	t.Run("count pages reach every product once", func(t *testing.T) {
		seen, pages := map[string]bool{}, 0
		for path := "/products/counts"; path != ""; pages++ {
			body := s.owner.page(path)
			for _, id := range ids(body) {
				if seen[id] {
					t.Fatalf("product %s is on two pages", id)
				}
				seen[id] = true
			}
			path = ""
			if m := regexp.MustCompile(`href="([^"]*)">Next products`).FindStringSubmatch(body); m != nil {
				path = strings.ReplaceAll(m[1], "&amp;", "&")
			}
		}
		var active int
		if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM products WHERE workspace_id = $1 AND status = 'active'`, s.ws).Scan(&active); err != nil {
			t.Fatal(err)
		}
		if len(seen) != active || pages != (active+99)/100 {
			t.Fatalf("%d products on %d pages, want %d", len(seen), pages, active)
		}
	})

	zebra := strconv.Itoa(s.zebra)
	t.Run("count search", func(t *testing.T) {
		for _, q := range []string{"zebra ging", "zgb-1", "049000099991"} {
			if got := ids(s.owner.page("/products/counts?q=" + url.QueryEscape(q))); len(got) != 1 || got[0] != zebra {
				t.Errorf("%q finds %v, want %s", q, got, zebra)
			}
		}
		for _, q := range []string{"rival", "049000099996", "Zebra retired"} {
			if body := s.owner.page("/products/counts?q=" + url.QueryEscape(q)); len(ids(body)) != 0 || !strings.Contains(body, "No product matches") {
				t.Errorf("%q finds %v", q, ids(body))
			}
		}
		s.owner.page("/products/counts?q=%00%ff") // text Postgres can't store
		s.owner.page("/products/counts?from=-5")
		s.owner.page("/products/counts?from=999999999999999999999")
	})

	t.Run("a count found by search is saved, a mistake keeps the page", func(t *testing.T) {
		form := url.Values{"q": {"zebra ging"}, "from": {"0"}, "token": {"t-1"}, "count-" + zebra: {"x"}}
		rec := s.owner.do(http.MethodPost, "/products/counts", form)
		if got := ids(rec.Body.String()); rec.Code != http.StatusBadRequest || len(got) != 1 || !strings.Contains(rec.Body.String(), `value="x"`) {
			t.Fatalf("status %d, %v", rec.Code, got)
		}
		form.Set("count-"+zebra, "37")
		rec = s.owner.do(http.MethodPost, "/products/counts", form)
		if rec.Code != http.StatusSeeOther {
			t.Fatalf("status %d", rec.Code)
		}
		s.owner.do(http.MethodPost, rec.Header().Get("Location"), url.Values{"action": {"post"}})
		var stock int
		if err := s.pool.QueryRow(ctx, `SELECT stock_quantity FROM products WHERE id = $1`, s.zebra).Scan(&stock); err != nil || stock != 37 {
			t.Fatalf("%d in stock after the count, %v", stock, err)
		}
	})

	t.Run("a sale while counting is asked about, also after a mistake", func(t *testing.T) {
		since := regexp.MustCompile(`name="since" value="([^"]*)"`)
		marker := func(body string) string {
			t.Helper()
			m := since.FindStringSubmatch(body)
			if m == nil || m[1] == "" {
				t.Fatal("the form doesn't say when it was opened")
			}
			return m[1]
		}
		opened := marker(s.owner.page("/products/counts?q=zinnia"))
		if _, err := s.pool.Exec(ctx, `WITH p AS (UPDATE products SET stock_quantity = stock_quantity - 2 WHERE id = $2 RETURNING stock_quantity)
			INSERT INTO stock_movements (workspace_id, product_id, change, balance, reason) SELECT $1, $2, -2, stock_quantity, 'sale' FROM p`, s.ws, s.zinnia); err != nil {
			t.Fatal(err)
		}
		field := "count-" + strconv.Itoa(s.zinnia)
		form := url.Values{"q": {"zinnia"}, "from": {"0"}, "since": {opened}, "token": {"t-2"}, field: {"-1"}}
		rec := s.owner.do(http.MethodPost, "/products/counts", form)
		if again := marker(rec.Body.String()); rec.Code != http.StatusBadRequest || again != opened {
			t.Fatalf("status %d; opened at %s, then at %s", rec.Code, opened, again)
		}
		form.Set(field, "40")
		rec = s.owner.do(http.MethodPost, "/products/counts", form)
		if rec.Code != http.StatusSeeOther {
			t.Fatalf("status %d", rec.Code)
		}
		if page := s.owner.page(rec.Header().Get("Location")); !strings.Contains(page, "Stock changed by −2 since you counted") {
			t.Error("the sale made while counting is not asked about")
		}
	})

	t.Run("order by code", func(t *testing.T) {
		var supplier int
		if err := s.pool.QueryRow(ctx, `INSERT INTO suppliers (workspace_id, name) VALUES ($1, 'Main') RETURNING id`, s.ws).Scan(&supplier); err != nil {
			t.Fatal(err)
		}
		if body := s.owner.page("/purchasing"); strings.Contains(body, "<option value=\""+zebra) || strings.Count(body, `name="code"`) != 5 {
			t.Fatal("the order form doesn't ask for codes")
		}
		order := func(codes ...string) (int, string, string) {
			form := url.Values{"supplier": {strconv.Itoa(supplier)}, "token": {fmt.Sprintf("order-form-%d-%s", len(codes), strings.Repeat("k", 10))}}
			for _, c := range codes {
				form.Add("code", c)
				form.Add("units", map[bool]string{true: "", false: "6"}[c == ""])
				form.Add("cost", map[bool]string{true: "", false: "3.50"}[c == ""])
			}
			rec := s.owner.do(http.MethodPost, "/purchasing/orders", form)
			return rec.Code, rec.Body.String(), rec.Header().Get("Location")
		}
		for code, want := range map[string]string{
			"049000099996": "No product has the SKU or barcode 049000099996", // the other business's
			"049000099994": "is the code of a pack",
			"049000099993": "not an active product",
		} {
			if status, body, _ := order("zgb-1", code); status != http.StatusBadRequest || !strings.Contains(body, want) || !strings.Contains(body, `value="zgb-1"`) {
				t.Errorf("%s: status %d, no %q", code, status, want)
			}
		}
		status, _, at := order("", " zgb-1 ", "", "049000099992")
		if status != http.StatusSeeOther {
			t.Fatalf("status %d", status)
		}
		if body := s.owner.page(at); !strings.Contains(body, "Zebra ginger beer") || !strings.Contains(body, "Zinnia seeds") || !strings.Contains(body, "$42.00") {
			t.Error("the order lacks its lines")
		}
	})
}

// The review of what goes online counts products that share a name, once
// spaces and case are left out.
func TestPublishingWarnsOfSharedNames(t *testing.T) {
	ctx := context.Background()
	s := newLargeCatalog(t, ctx, largeCatalogDB(t), "shared_names", 5)
	before := strings.Count(s.owner.page("/online-store/products"), "share this name")
	if _, err := s.pool.Exec(ctx, `INSERT INTO products (workspace_id, sku, name, price, status) VALUES ($1, 'Z2', ' zinnia SEEDS ', 1, 'active')`, s.ws); err != nil {
		t.Fatal(err)
	}
	after := strings.Count(s.owner.page("/online-store/products"), "share this name")
	if after != before+2 {
		t.Fatalf("%d warnings of a shared name, then %d; want two more", before, after)
	}
}

// Counts typed on one page are not lost without a question.
func TestLargeCatalogCountAsksBeforeLeavingInBrowser(t *testing.T) {
	s := newLargeCatalogTill(t, "e2e_large_count", 2100, chromedp.EmulateViewport(390, 844, chromedp.EmulateMobile))
	var asked atomic.Int32
	var accept atomic.Bool
	chromedp.ListenTarget(s.ctx, func(ev any) {
		if _, ok := ev.(*page.EventJavascriptDialogOpening); ok {
			asked.Add(1)
			go chromedp.Run(s.ctx, page.HandleJavaScriptDialog(accept.Load()))
		}
	})
	here := func() (at string) {
		t.Helper()
		s.run(t, "read the address", chromedp.Location(&at))
		return strings.TrimPrefix(at, s.base)
	}
	next := func() {
		t.Helper()
		s.run(t, "go on", chromedp.Evaluate(`Array.from(document.querySelectorAll("a")).find(a => a.textContent === "Next products").click()`, nil), chromedp.Sleep(700*time.Millisecond))
	}
	s.run(t, "open", chromedp.Navigate(s.base+"/products/counts"), chromedp.WaitVisible("#count-list"))
	next()
	if at := here(); asked.Load() != 0 || !strings.Contains(at, "from=100") {
		t.Fatalf("with nothing typed: asked %d times, now at %s", asked.Load(), at)
	}
	s.run(t, "type a count", chromedp.SendKeys("#count-list input", "7", chromedp.ByQuery))
	next()
	if at := here(); asked.Load() != 1 || !strings.Contains(at, "from=100") {
		t.Fatalf("after no: asked %d times, now at %s", asked.Load(), at)
	}
	s.run(t, "search", chromedp.Evaluate(`document.querySelector('form[role="search"]').requestSubmit()`, nil), chromedp.Sleep(700*time.Millisecond))
	if at := here(); asked.Load() != 2 || !strings.Contains(at, "from=100") {
		t.Fatalf("after no to a search: asked %d times, now at %s", asked.Load(), at)
	}
	accept.Store(true)
	next()
	if at := here(); asked.Load() != 3 || !strings.Contains(at, "from=200") {
		t.Fatalf("after yes: asked %d times, now at %s", asked.Load(), at)
	}
	s.run(t, "review a count", chromedp.SendKeys("#count-list input", "7", chromedp.ByQuery),
		chromedp.Evaluate(`document.getElementById("count-list").closest("form").requestSubmit()`, nil), chromedp.Sleep(700*time.Millisecond))
	if at := here(); asked.Load() != 3 || !regexp.MustCompile(`^/products/counts/\d+$`).MatchString(at) {
		t.Fatalf("reviewing: asked %d times, now at %s", asked.Load(), at)
	}
}
