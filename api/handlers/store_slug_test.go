package handlers

import (
	"errors"
	"testing"

	"aumkeeper/internal/repository"
)

// #1188, #1191: the owner of Kramer Glass typed his whole link into the web
// address box and could not save. His own link keeps only the store name; a
// link to another site is refused.
func TestNormalizeStoreSlug(t *testing.T) {
	hosts := storeLinkHosts("shop.aumkeeper.com")
	for in, want := range map[string]string{
		"kramerglass":                                                 "kramerglass",
		"  KramerGlass ":                                              "kramerglass",
		"www.aumkeeper.com/kramersglass":                              "kramersglass",
		"https://aumkeeper.com/shop/KramerGlass":                      "kramerglass",
		"https://www.aumkeeper.com/kramerglass/":                      "kramerglass",
		"http://aumkeeper.com/shop/kramerglass?x=1":                   "kramerglass",
		"kramerglass.shop.aumkeeper.com":                              "kramerglass",
		"https://kramerglass.shop.aumkeeper.com/shop/kramerglass#top": "kramerglass",
		"kramer glass":                                                "kramer-glass",
		"kramer_glass":                                                "kramer-glass",
		"-corner":                                                     "-corner",
		"www.aumkeeper.com":                                           "",
		"":                                                            "",
	} {
		got, err := normalizeStoreSlug(in, hosts)
		if err != nil || got != want {
			t.Errorf("normalizeStoreSlug(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, in := range []string{
		"https://evil.example/kramerglass", "evil.example/shop/kramerglass",
		"aumkeeper.com.evil.example/kramerglass", "notaumkeeper.com/kramerglass",
		"kramers.glass", "https://evil.example/?u=aumkeeper.com/kramerglass",
	} {
		if got, err := normalizeStoreSlug(in, hosts); !errors.Is(err, errForeignStoreLink) {
			t.Errorf("normalizeStoreSlug(%q) = %q, %v; want foreign link refused", in, got, err)
		}
	}
}

// What normalization cannot fix still gets a message naming the field.
func TestNormalizedSlugStillValidated(t *testing.T) {
	hosts := storeLinkHosts("")
	for _, in := range []string{"www.aumkeeper.com", "kråmers", "admin", "-corner", "aumkeeper.com/shop/a.b"} {
		slug, _ := normalizeStoreSlug(in, hosts)
		if storeDetailsProblem(repository.Storefront{DisplayName: "Kramer Glass", Slug: slug}) == "" {
			t.Errorf("slug from %q = %q was accepted", in, slug)
		}
	}
	slug, err := normalizeStoreSlug("https://aumkeeper.com/shop/KramerGlass", hosts)
	if msg := storeDetailsProblem(repository.Storefront{DisplayName: "Kramer Glass", Slug: slug}); err != nil || msg != "" {
		t.Errorf("own pasted link refused: %v %s", err, msg)
	}
}
