package handlers

import (
	"bytes"
	"net/http"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
)

// Sample storefront (/demo/store): what an AumKeeper online store looks
// like on a phone, for prospects. Every product and detail is made up and
// built in code; no business's data is read, the page says plainly that it
// is a sample, it is not indexed, and nothing can be ordered from it.

var sampleStore = repository.Storefront{
	Slug:                "sample",
	DisplayName:         "Corner Market (sample)",
	Description:         "A made-up neighborhood market, to show what your own AumKeeper store could look like.",
	PickupAddress:       "100 Example Street\nAnytown",
	ArrivalInstructions: "Come to the front counter and give the order number.",
	Enabled:             true,
}

var sampleProducts = []repository.PublicProduct{
	{ID: 1, Name: "Cold brew coffee", Category: "Drinks", Description: "16 oz, brewed in the store every morning.", PriceCents: 450, Pickup: true, Priced: true, InStock: true},
	{ID: 2, Name: "Sparkling water", Category: "Drinks", Variant: "Lime, 12 oz can", PriceCents: 150, Pickup: true, Priced: true, InStock: true},
	{ID: 3, Name: "Orange juice", Category: "Drinks", Description: "Fresh squeezed, 12 oz.", PriceCents: 399, Pickup: true, Priced: true, InStock: true},
	{ID: 4, Name: "Everything bagel", Category: "Bakery", Description: "Baked daily.", PriceCents: 225, Pickup: true, Priced: true, InStock: true},
	{ID: 5, Name: "Blueberry muffin", Category: "Bakery", PriceCents: 275, Pickup: true, Priced: true, InStock: false},
	{ID: 6, Name: "Trail mix", Category: "Snacks", Variant: "8 oz bag", PriceCents: 599, Pickup: true, Priced: true, InStock: true},
	{ID: 7, Name: "Sea salt chips", Category: "Snacks", PriceCents: 249, Pickup: true, Priced: true, InStock: true},
	{ID: 8, Name: "Paper towels", Category: "Household", Variant: "2 rolls", PriceCents: 549, Pickup: true, Priced: true, InStock: true},
}

// NewSampleStorefrontHandler serves the sample store page.
func NewSampleStorefrontHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Robots-Tag", "noindex")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Security-Policy", "frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
		view := storefrontView{Store: sampleStore, Products: sampleProducts, Preview: true, Sample: true,
			Categories: []string{"Bakery", "Drinks", "Household", "Snacks"}}
		view.applyTheme(domain.StoreTheme{})
		var buf bytes.Buffer
		if err := commercePages.ExecuteTemplate(&buf, "storefront.html", view); err != nil {
			http.Error(w, "Sample store unavailable", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write(buf.Bytes())
	})
}
