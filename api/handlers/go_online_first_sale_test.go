package handlers

import (
	"bytes"
	"regexp"
	"strings"
	"testing"
)

// The live page after going online leads with the first sale (#1328).
func TestNewFirstSaleAction(t *testing.T) {
	if a := newFirstSaleAction(true, 7, "Honey cake"); a != nil {
		t.Fatalf("a business with a sale still gets a first-sale action: %+v", a)
	}
	sell := newFirstSaleAction(false, 0, "")
	if sell == nil || sell.Href != "/addorder" || sell.Label != "Record your first sale" {
		t.Fatalf("with stock: %+v, want Record your first sale -> /addorder", sell)
	}
	stock := newFirstSaleAction(false, 7, "Honey cake")
	if stock == nil || stock.Href != "/products/7#stock" || stock.Label != "Add stock for Honey cake" || !strings.Contains(stock.Hint, "out of stock") {
		t.Fatalf("no stock: %+v, want the product's stock form first", stock)
	}
}

func renderLive(t *testing.T, v goOnlineView) string {
	t.Helper()
	var b bytes.Buffer
	if err := commercePages.ExecuteTemplate(&b, "go_online_live.html", v); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

func TestGoOnlineLiveFirstSalePrimary(t *testing.T) {
	v := goOnlineView{BusinessName: "Lotus Bakery", ShopURL: "https://example.test/shop/lotus-bakery",
		FirstSale: newFirstSaleAction(false, 0, ""),
		Later:     []laterTask{{"Count your stock", "So the store only sells what you have.", "/products", "Open products"}}}
	page := renderLive(t, v)

	// The only primary button on the page is the first sale, and it opens New sale.
	primary := regexp.MustCompile(`class="commerce-button"[^>]*>`).FindAllString(page, -1)
	if len(primary) != 1 || !strings.Contains(primary[0], `href="/addorder"`) || !strings.Contains(primary[0], "data-first-sale-action") {
		t.Fatalf("primary buttons %q, want only Record your first sale -> /addorder", primary)
	}
	if !strings.Contains(page, `data-first-sale-action>Record your first sale</a>`) {
		t.Fatal("live page has no Record your first sale action")
	}
	// It comes before the store link and the Later list.
	if i, j := strings.Index(page, "data-first-sale"), strings.Index(page, "data-shop-url"); i < 0 || j < 0 || i > j {
		t.Fatalf("first sale at %d, store link at %d: the first sale must lead", i, j)
	}

	// With no stock, the action opens the product's stock form instead.
	v.FirstSale = newFirstSaleAction(false, 42, "Honey cake")
	page = renderLive(t, v)
	if !strings.Contains(page, `href="/products/42#stock" data-first-sale-action>Add stock for Honey cake</a>`) {
		t.Fatal("live page with an unstocked product does not lead to its stock form")
	}

	// Once the business has a sale, the store link is the main action again.
	v.FirstSale = nil
	page = renderLive(t, v)
	if strings.Contains(page, "data-first-sale") {
		t.Fatal("first-sale action shown after a sale")
	}
	if !strings.Contains(page, `class="commerce-button" data-share`) {
		t.Fatal("Share is not the primary button without a first-sale action")
	}
}

func TestDashboardFirstSaleLabel(t *testing.T) {
	if firstSaleLabel != "Record your first sale" {
		t.Fatalf("firstSaleLabel = %q", firstSaleLabel)
	}
}
