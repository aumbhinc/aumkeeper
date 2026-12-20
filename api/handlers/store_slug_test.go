package handlers

import (
	"testing"

	"aumkeeper/internal/repository"
)

// #1188: the owner of Kramers Glass typed the whole link into the web
// address box and could not save. A pasted link keeps only the store name.
func TestNormalizeStoreSlug(t *testing.T) {
	for in, want := range map[string]string{
		"kramersglass":                                          "kramersglass",
		"  KramersGlass ":                                       "kramersglass",
		"www.aumkeeper.com/kramersglass":                        "kramersglass",
		"https://www.aumkeeper.com/kramersglass/":               "kramersglass",
		"http://aumkeeper.com/shop/kramersglass?x=1":            "kramersglass",
		"kramersglass.shop.aumkeeper.com/shop/kramersglass#top": "kramersglass",
		"kramers glass":                                         "kramers-glass",
		"kramers_glass":                                         "kramers-glass",
		"-kramers-":                                             "kramers",
		"":                                                      "",
		"/":                                                     "",
	} {
		if got := normalizeStoreSlug(in); got != want {
			t.Errorf("normalizeStoreSlug(%q) = %q, want %q", in, got, want)
		}
	}
}

// What normalization cannot fix still gets a message naming the field.
func TestNormalizedSlugStillValidated(t *testing.T) {
	for _, in := range []string{"www.aumkeeper.com", "kramers.glass", "kråmers", "admin", "-corner"} {
		s := repository.Storefront{DisplayName: "Kramers Glass", Slug: normalizeStoreSlug(in)}
		if storeDetailsProblem(s) == "" {
			t.Errorf("slug from %q = %q was accepted", in, s.Slug)
		}
	}
	ok := repository.Storefront{DisplayName: "Kramers Glass", Slug: normalizeStoreSlug("www.aumkeeper.com/kramersglass")}
	if msg := storeDetailsProblem(ok); msg != "" {
		t.Errorf("pasted link refused: %s", msg)
	}
}
