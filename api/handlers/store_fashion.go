package handlers

import (
	"net/url"

	"aumkeeper/internal/repository"
)

// The "Fashion and boutique" store layout (#1497): tall photos, collections
// and a shopping bag, for clothing, jewelry and boutiques. It only arranges
// what the standard page already has; the cart, stock, hours and order rules
// are the same, and nothing here names a store.

// Fashion reports whether the page uses the fashion layout.
func (v storefrontView) Fashion() bool { return v.Theme.Layout == "fashion" }

// fashionItem is one card: a product, or all listed sizes and options of one
// product family. Product is the option the card shows and links to.
type fashionItem struct {
	Product repository.PublicProduct
	Options int
	// FromCents is the lowest price when the options differ, else 0.
	FromCents int64
	// Available is whether any of the options can be ordered now.
	Available bool
}

// SoldOut reports whether the item is sold online but none of it can be
// ordered or asked about now.
func (i fashionItem) SoldOut() bool {
	return !i.Available && !i.Product.InStock && orderable(i.Product) && !i.Product.Inquiry
}

// fashionCard is what the fashion_card template renders.
type fashionCard struct {
	Page storefrontView
	Item fashionItem
}

// orderable reports whether a product is sold online at all, in stock or not.
func orderable(p repository.PublicProduct) bool { return p.Pickup || p.Delivery || p.Shipping }

// FashionItems groups the listed products by family, in the order they come.
// The card shows the first option that can be ordered, so a sold-out size
// never hides the ones that are left.
func (v storefrontView) FashionItems() []fashionItem {
	var out []fashionItem
	at := map[int64]int{}
	low, high := map[int64]int64{}, map[int64]int64{}
	for _, p := range v.Products {
		can := orderable(p) && p.InStock
		i, seen := at[p.Family]
		if p.Family == 0 || !seen {
			if p.Family != 0 {
				at[p.Family] = len(out)
				low[p.Family], high[p.Family] = p.PriceCents, p.PriceCents
			}
			out = append(out, fashionItem{Product: p, Options: 1, Available: can})
			continue
		}
		it := &out[i]
		it.Options++
		if can && !it.Available {
			it.Product, it.Available = p, true
		}
		low[p.Family], high[p.Family] = min(low[p.Family], p.PriceCents), max(high[p.Family], p.PriceCents)
		if low[p.Family] != high[p.Family] {
			it.FromCents = low[p.Family]
		}
	}
	return out
}

// fashionLink is one collection in the menu under the store's name.
type fashionLink struct {
	Name, Href string
	Current    bool
}

// Collections are the store's categories in the owner's order, after
// "All". There is no menu for fewer than two.
func (v storefrontView) Collections() []fashionLink {
	if len(v.Categories) < 2 {
		return nil
	}
	base := "/shop/" + url.PathEscape(v.Store.Slug)
	out := []fashionLink{{Name: "All", Href: base, Current: !v.Filtered}}
	for _, c := range v.Categories {
		out = append(out, fashionLink{Name: c, Href: base + "?" + categoryQuery(c), Current: v.Category == c && v.Query == ""})
	}
	if v.Preview {
		// Nothing in the preview leads into the live store.
		for i := range out {
			out[i].Href = ""
		}
	}
	return out
}
