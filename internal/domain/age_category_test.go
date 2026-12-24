package domain

import "testing"

// A category is held back when at least three of its products, and at
// least a quarter, are age-restricted or look it (#1639).
func TestCategoryAgeTally(t *testing.T) {
	var tally CategoryAgeTally
	if tally.Held("Snacks") || tally.Restricted("Snacks") != 0 {
		t.Fatal("an empty tally holds nothing")
	}
	add := func(category string, restricted, others int) {
		for i := 0; i < restricted; i++ {
			tally.Add(category, true)
		}
		for i := 0; i < others; i++ {
			tally.Add(category, false)
		}
	}
	add("TOB", 21, 21)     // half the names are known brands
	add("PKG BEV", 3, 9)   // exactly a quarter
	add("Drinks", 3, 10)   // under a quarter
	add("Counter", 2, 0)   // all of it, but only two products
	add("Snacks", 1, 400)  // one odd name in a big aisle
	add("", 50, 0)         // no category: never counted
	add("Household", 0, 5) // nothing restricted
	for category, want := range map[string]bool{"TOB": true, "PKG BEV": true, "Drinks": false, "Counter": false, "Snacks": false, "": false, "Household": false, "Nowhere": false} {
		if got := tally.Held(category); got != want {
			t.Errorf("Held(%q) = %v, want %v", category, got, want)
		}
	}
	if got := tally.Restricted("TOB"); got != 21 {
		t.Errorf("Restricted(TOB) = %d, want 21", got)
	}
	if got := tally.Restricted(""); got != 0 {
		t.Errorf("products without a category were counted: %d", got)
	}

	// The names the check misses at a gas station are held by the ones it
	// knows, when they share a category it doesn't recognise.
	var shop CategoryAgeTally
	names := []string{"Marlboro Gold Box", "Newport Menthol Box", "Camel Blue", "Pyramid Red 100", "Doral Gold 100", "Wildhorse Red"}
	missed := 0
	for _, n := range names {
		looks := LooksAgeRestricted(n, "TOB", "") != ""
		if !looks {
			missed++
		}
		shop.Add("TOB", looks)
	}
	if missed == 0 || !shop.Held("TOB") {
		t.Errorf("missed %d of %d names, held = %v; want some missed and the category held", missed, len(names), shop.Held("TOB"))
	}
}
