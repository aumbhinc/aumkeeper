package handlers

import (
	"errors"
	"net/url"
	"reflect"
	"testing"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
)

func navView(slug string, nav domain.StoreNav, ordering, preview, draft bool) storefrontView {
	return storefrontView{Store: repository.Storefront{Slug: slug}, Theme: domain.StoreTheme{Nav: nav}.Resolved(),
		Ordering: ordering, Preview: preview, Draft: draft}
}

func TestNavItemsLinkOnlyToOwnStore(t *testing.T) {
	nav := domain.NewStoreNav(domain.StoreNavLink{Page: "order", Label: "Track"}, domain.StoreNavLink{Page: "home", Label: "Shop"}, domain.StoreNavLink{Page: "cart", Label: "Cart"})
	got := navView("my-shop", nav, true, false, false).NavItems()
	want := []navItem{{"Track", "/shop/my-shop/order"}, {"Shop", "/shop/my-shop"}, {"Cart", "/shop/my-shop/cart"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("live: %+v", got)
	}
	// Without ordering only the catalog is listed.
	got = navView("my-shop", nav, false, false, false).NavItems()
	if !reflect.DeepEqual(got, []navItem{{"Shop", "/shop/my-shop"}}) {
		t.Fatalf("no ordering: %+v", got)
	}
	// The preview never links to the live cart or order pages.
	got = navView("my-shop", nav, true, true, true).NavItems()
	want = []navItem{{"Track", ""}, {"Shop", "/online-store/preview?draft=1"}, {"Cart", ""}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("preview: %+v", got)
	}
	if got := navView("my-shop", "", true, false, false).NavItems(); len(got) != 0 {
		t.Fatalf("default theme has a menu: %+v", got)
	}
}

func TestStudioNavFromForm(t *testing.T) {
	form := func(kv ...string) func(string) string {
		v := url.Values{}
		for i := 0; i < len(kv); i += 2 {
			v.Set(kv[i], kv[i+1])
		}
		return v.Get
	}
	nav, ok := studioNavFromForm(form("nav-cart", "1", "nav-home", "2", "nav-label-home", "  Our shop ", "nav-order", "0"))
	if !ok || !reflect.DeepEqual(nav.List(), []domain.StoreNavLink{{Page: "cart", Label: "Cart"}, {Page: "home", Label: "Our shop"}}) {
		t.Fatalf("got %v %v", nav.List(), ok)
	}
	if nav, ok := studioNavFromForm(form()); !ok || nav != "" {
		t.Fatalf("empty form: %q %v", nav, ok)
	}
	for _, bad := range []string{"x", "-1", "9", "1.5"} {
		if _, ok := studioNavFromForm(form("nav-home", bad)); ok {
			t.Errorf("position %q accepted", bad)
		}
	}
	// Markup and over-long labels pass the form but never validation.
	for _, label := range []string{"<b>Shop</b>", "A very long link label that is too long"} {
		_, ok := studioThemeFromForm(map[string][]string{"section-products": {"1"}, "nav-home": {"1"}, "nav-label-home": {label}})
		if ok {
			t.Errorf("label %q accepted", label)
		}
	}
	if _, ok := studioThemeFromForm(map[string][]string{"section-products": {"1"}, "nav-home": {"1"}, "nav-label-home": {"Shop"}}); !ok {
		t.Error("valid menu refused")
	}
	var err error
	if _, err = domain.DecodeStoreTheme([]byte(`{"nav":[{"page":"https://evil.example","label":"x"}]}`)); !errors.Is(err, domain.ErrInvalidStoreTheme) {
		t.Errorf("url as page: %v", err)
	}
}
