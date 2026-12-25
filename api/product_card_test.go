package api

import (
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// TestPhoneProductCard guards the store's product card on small phones
// (#895). The photo reserves its 56px box before it loads, so the list does
// not jump as pictures arrive, and a long product name wraps between words
// (hyphenated where it can) instead of being cut at any letter.
func TestPhoneProductCard(t *testing.T) {
	page, err := os.ReadFile("handlers/commerce_pages/storefront.html")
	if err != nil {
		t.Fatal(err)
	}
	imgs := regexp.MustCompile(`<img class="commerce-photo"[^>]*>`).FindAllString(string(page), -1)
	if len(imgs) == 0 {
		t.Fatal("storefront.html has no product photo")
	}
	for _, img := range imgs {
		if !strings.Contains(img, `width="56"`) || !strings.Contains(img, `height="56"`) {
			t.Errorf("product photo does not reserve its size: %s", img)
		}
	}
	css, err := os.ReadFile("static/css/commerce.css")
	if err != nil {
		t.Fatal(err)
	}
	rule := regexp.MustCompile(`\.commerce-product h3\s*\{[^}]*\}`).FindString(string(css))
	if !strings.Contains(rule, "overflow-wrap: break-word") || !strings.Contains(rule, "hyphens: auto") {
		t.Errorf("product names must wrap between words on phones; got rule %q", rule)
	}
	info := regexp.MustCompile(`\.commerce-product-info\s*\{[^}]*\}`).FindString(string(css))
	if !strings.Contains(info, "min-width: 0") {
		t.Errorf("product text column must be allowed to shrink (min-width: 0); got %q", info)
	}
}

// TestCartBarAboveCardControls: a card's Add and quote buttons are lifted
// above the link stretched over the card (#1729), and the sticky bar that
// sends the picks to the cart slides over them as the page scrolls. The bar
// must be the higher of the two, or a card's Add button under it takes the
// tap meant for "Add to cart".
func TestCartBarAboveCardControls(t *testing.T) {
	css, err := os.ReadFile("static/css/commerce.css")
	if err != nil {
		t.Fatal(err)
	}
	z := func(selector string) int {
		t.Helper()
		m := regexp.MustCompile(regexp.QuoteMeta(selector) + `\s*\{[^}]*z-index:\s*(\d+)`).FindSubmatch(css)
		if m == nil {
			t.Fatalf("%s has no z-index", selector)
		}
		n, err := strconv.Atoi(string(m[1]))
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	controls, bar := z(".shop-shelf .commerce-product .commerce-button"), z(".shop-shelf .commerce-cartbar")
	if bar <= controls {
		t.Errorf("the cart bar (z-index %d) must be above a card's controls (z-index %d)", bar, controls)
	}
}
