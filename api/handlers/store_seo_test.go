package handlers

import (
	"bytes"
	"strings"
	"testing"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
)

func renderStorefront(t *testing.T, v storefrontView) string {
	t.Helper()
	var buf bytes.Buffer
	if err := commercePages.ExecuteTemplate(&buf, "storefront.html", v); err != nil {
		t.Fatal(err)
	}
	return buf.String()
}

func TestStorefrontSEOFallbacks(t *testing.T) {
	v := storefrontView{Store: repository.Storefront{DisplayName: "Mi Tienda", Slug: "mi-tienda", Description: "Fresh bread daily"}}
	v.applyTheme(domain.StoreTheme{})
	page := renderStorefront(t, v)
	for _, want := range []string{
		"<title>Mi Tienda | Online store</title>",
		`<meta name="description" content="Fresh bread daily">`,
		`<meta property="og:title" content="Mi Tienda | Online store">`,
		`<meta property="og:description" content="Fresh bread daily">`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("missing %s", want)
		}
	}
	if strings.Contains(page, `name="robots"`) {
		t.Error("a live, unfiltered store page must be indexable")
	}
}

func TestStorefrontSEOOwnTextIsEscaped(t *testing.T) {
	v := storefrontView{Store: repository.Storefront{DisplayName: "Mi Tienda", Description: "Fallback blurb zq"}}
	v.applyTheme(domain.StoreTheme{SEO: domain.StoreSEO{
		Title:       `Tamales & "atole"`,
		Description: `Order ahead & pick up. It's fresh.`,
	}})
	page := renderStorefront(t, v)
	// The store description still shows in the page body; only the search
	// title and description in the head are replaced.
	if strings.Contains(page, "Mi Tienda | Online store") ||
		strings.Contains(page, `name="description" content="Fallback blurb zq"`) ||
		strings.Contains(page, `og:description" content="Fallback blurb zq"`) {
		t.Error("the owner's text must replace the fallbacks")
	}
	if !strings.Contains(page, "<title>Tamales &amp; &#34;atole&#34;</title>") {
		t.Errorf("title not escaped: %s", page[:min(len(page), 600)])
	}
	if strings.Contains(page, `content="Order ahead & pick up`) || !strings.Contains(page, "Order ahead &amp; pick up.") {
		t.Error("description not escaped in the attribute")
	}
	// Text that would break out of an attribute never validates, and if it
	// reached the template anyway it would still be escaped.
	v.applyTheme(domain.StoreTheme{SEO: domain.StoreSEO{Description: `"><script>alert(1)</script>`}})
	if page = renderStorefront(t, v); strings.Contains(page, "<script>alert(1)") {
		t.Error("markup in search text was not escaped")
	}
	if (domain.StoreTheme{SEO: domain.StoreSEO{Description: `"><script>`}}).Validate() == nil {
		t.Error("markup in search text must not validate")
	}
}

func TestStorefrontPreviewTitleAndNoindex(t *testing.T) {
	v := storefrontView{Store: repository.Storefront{DisplayName: "Mi Tienda"}, Preview: true, Draft: true}
	v.applyTheme(domain.StoreTheme{SEO: domain.StoreSEO{Title: "Draft title"}})
	page := renderStorefront(t, v)
	if !strings.Contains(page, "<title>Preview: Draft title</title>") || !strings.Contains(page, `<meta name="robots" content="noindex">`) {
		t.Error("the preview shows the draft title and is never indexable")
	}
}

func TestStudioFormSEO(t *testing.T) {
	form := map[string][]string{
		"section-products": {"1"},
		"seo_title":        {"  Fresh tamales  "},
		"seo_description":  {"Line one.\r\nLine   two."},
	}
	theme, ok := studioThemeFromForm(form)
	if !ok {
		t.Fatal("form refused")
	}
	if theme.SEO.Title != "Fresh tamales" || theme.SEO.Description != "Line one. Line two." {
		t.Errorf("got %+v", theme.SEO)
	}
	for name, bad := range map[string]string{
		"seo_title":       strings.Repeat("a", domain.MaxStoreSEOTitleRunes+1),
		"seo_description": strings.Repeat("a", domain.MaxStoreSEODescriptionRunes+1),
	} {
		f := map[string][]string{"section-products": {"1"}, name: {bad}}
		if _, ok := studioThemeFromForm(f); ok {
			t.Errorf("%s over the limit was accepted", name)
		}
	}
	if _, ok := studioThemeFromForm(map[string][]string{"section-products": {"1"}, "seo_title": {"<b>x</b>"}}); ok {
		t.Error("markup in the search title was accepted")
	}
}
