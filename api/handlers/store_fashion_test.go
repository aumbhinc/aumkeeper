package handlers

import (
	"bytes"
	"strings"
	"testing"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
)

func fashionView() storefrontView {
	v := storefrontView{
		Store: repository.Storefront{Slug: "test-boutique", DisplayName: "Test Boutique", PickupAddress: "1 Main St", HasBanner: true},
		Products: []repository.PublicProduct{
			{ID: 1, Name: "Linen dress", Description: "A long description of the dress.", Category: "Dresses", PriceCents: 2800, Pickup: true, InStock: true, PhotoVersion: 3},
			{ID: 2, Name: "Wrap shirt", Variant: "S", Category: "Tops", PriceCents: 2200, Pickup: true, Family: 9},
			{ID: 3, Name: "Wrap shirt", Variant: "M", Category: "Tops", PriceCents: 2000, Pickup: true, InStock: true, Family: 9},
			{ID: 4, Name: "Silk scarf", Category: "Tops", PriceCents: 900, Pickup: true},
			{ID: 5, Name: "Made to measure", Category: "Dresses", Inquiry: true, InStock: true},
		},
		Categories: []string{"Dresses", "Tops"}, Ordering: true, Asking: true, PhotoBase: "/p/", BrandBase: "/b/", CartCount: 2, CartCents: 5000,
	}
	v.applyTheme(domain.StoreTheme{Layout: "fashion", Accent: "charcoal"})
	return v
}

func TestFashionLayout(t *testing.T) {
	page := renderStore(t, fashionView())
	for _, want := range []string{`class="commerce-page shop-fashion"`, "Bag (2)", `aria-label="Collections"`, `href="/shop/test-boutique?category=Dresses"`,
		`/b/banner`, `/p/1?v=3`, "$28.00", `name="qty_1" value="1">Add to bag`, "From $20.00", "2 options", `href="/shop/test-boutique/p/3">Choose options`,
		"Sold out", `/ask?product=5`, "Price on request", `data-launcher="page"`, "Pickup details"} {
		if !strings.Contains(page, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	// Descriptions are on the product page; one card for each family; a
	// sold-out piece can't be added.
	for _, no := range []string{"A long description", `name="qty_2"`, `name="qty_3"`, `name="qty_4"`, `id="add-to-cart"`} {
		if strings.Contains(page, no) {
			t.Errorf("page contains %q", no)
		}
	}
	if n := strings.Count(page, `class="fashion-card"`); n != 4 {
		t.Errorf("%d cards, want 4", n)
	}
}

// A store that takes no orders yet never shows a button that can't work.
func TestFashionLayoutWithoutOrdering(t *testing.T) {
	v := fashionView()
	v.Ordering, v.CartCount = false, 0
	page := renderStore(t, v)
	if strings.Contains(page, "Add to bag") || !strings.Contains(page, "Online ordering isn’t open yet") {
		t.Error("a store without ordering must say so and offer no bag")
	}
	v.Preview, v.Draft = true, true
	page = renderStore(t, v)
	if strings.Contains(page, `method="post"`) || strings.Contains(page, `href="/shop/`) {
		t.Error("the owner's preview links into the live store or can post an order")
	}
	v = fashionView()
	v.Products, v.Categories, v.CartCount = nil, nil, 0
	if page = renderStore(t, v); !strings.Contains(page, "New pieces are coming soon.") {
		t.Error("an empty store needs a plain message")
	}
}

// Stores that did not choose the layout keep their page.
func TestOtherLayoutsUnchangedByFashion(t *testing.T) {
	for _, layout := range []string{"", "kitchen"} {
		v := fashionView()
		v.applyTheme(domain.StoreTheme{Layout: layout})
		page := renderStore(t, v)
		if strings.Contains(page, "fashion") || strings.Contains(page, "Bag (") {
			t.Errorf("layout %q shows the fashion page", layout)
		}
	}
}

func TestFashionProductPage(t *testing.T) {
	v := productPageView{Store: repository.Storefront{Slug: "test-boutique", DisplayName: "Test Boutique"}, Ordering: true, CanOrder: true, Bag: true,
		Product: repository.PublicProduct{ID: 3, Name: "Wrap shirt", Variant: "M", Description: "Soft cotton.", PriceCents: 2000, Pickup: true, InStock: true, Family: 9, PhotoVersion: 5}}
	v.Options = []repository.PublicProduct{{ID: 2, Variant: "S", Pickup: true}, {ID: 3, Variant: "M", Pickup: true, InStock: true}}
	render := func() string {
		var b bytes.Buffer
		if err := commercePages.ExecuteTemplate(&b, "product.html", v); err != nil {
			t.Fatal(err)
		}
		return b.String()
	}
	page := render()
	for _, want := range []string{`href="/shop/test-boutique/p/2">S · sold out</a>`, `/p/3" aria-current="true">M</a>`, "Add to bag", `formaction="/shop/test-boutique/cart?buy=1">Buy now`, "Soft cotton."} {
		if !strings.Contains(page, want) {
			t.Errorf("product page lacks %q", want)
		}
	}
	v.Bag, v.Options = false, nil
	if page = render(); strings.Contains(page, "Buy now") || strings.Contains(page, "shop-fashion") || !strings.Contains(page, "Add to cart") {
		t.Error("other layouts keep their product page")
	}
}

// Buy now sets the quantity instead of adding to it, so going back and
// tapping again never doubles an order.
func TestBuyNowNeverDoubles(t *testing.T) {
	saved := []cartQuantity{{ID: 1, Quantity: 2}, {ID: 3, Quantity: 1}}
	added := []cartQuantity{{ID: 3, Quantity: 1}}
	for range 2 {
		merged, err := mergeCartQuantities(withoutItems(saved, added), added)
		if err != nil || len(merged) != 2 || merged[0] != (cartQuantity{1, 2}) || merged[1] != (cartQuantity{3, 1}) {
			t.Fatalf("bag = %+v (%v)", merged, err)
		}
		saved = merged
	}
}
