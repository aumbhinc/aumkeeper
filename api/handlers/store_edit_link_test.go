package handlers

import (
	"strings"
	"testing"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
)

// The footer's "Edit my website" link goes to Store Studio (#1223).
func TestStorefrontFooterEditLink(t *testing.T) {
	v := storefrontView{Store: repository.Storefront{DisplayName: "Mi Tienda", Slug: "mi-tienda"},
		EditHref: "https://aumkeeper.com" + StudioPath}
	v.applyTheme(domain.StoreTheme{})
	page := renderStorefront(t, v)
	want := `<a class="commerce-button commerce-secondary" href="https://aumkeeper.com/online-store/design" rel="nofollow">Edit my website</a>`
	if !strings.Contains(page, want) {
		t.Errorf("footer is missing %s", want)
	}
	footer := page[strings.Index(page, `<footer class="commerce-footer">`):]
	if !strings.Contains(footer[:strings.Index(footer, "</footer>")], "Edit my website") {
		t.Error("the edit link must be in the footer")
	}
}

// Without an address (the sample store, tests) there is no link.
func TestStorefrontFooterEditLinkHidden(t *testing.T) {
	v := storefrontView{Store: repository.Storefront{DisplayName: "Mi Tienda", Slug: "mi-tienda"}, Preview: true, Sample: true}
	v.applyTheme(domain.StoreTheme{})
	if strings.Contains(renderStorefront(t, v), "Edit my website") {
		t.Error("no edit link without an address")
	}
}
