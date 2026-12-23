package handlers

import (
	"bytes"
	"strings"
	"testing"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/smoke"
)

// The deploy smoke check (#1198) knows a live store page by its marker. An
// owner can hide every section but the product list in Store Studio, and the
// banner too; the marker must still render, or hiding a section would fail
// the smoke check and roll back a good deploy.
func TestStorefrontMarkerSurvivesHiddenSections(t *testing.T) {
	for name, theme := range map[string]domain.StoreTheme{
		"default":              {},
		"every section hidden": {Sections: domain.SectionOrder("products"), Hero: domain.StoreHero{HideBanner: true}},
	} {
		v := storefrontView{Store: repository.Storefront{Slug: "demo", DisplayName: "Demo", HasBanner: true}}
		v.applyTheme(theme)
		var buf bytes.Buffer
		if err := commercePages.ExecuteTemplate(&buf, "storefront.html", v); err != nil {
			t.Fatal(err)
		}
		page := buf.String()
		if !strings.Contains(page, smoke.StoreMarker("demo")) {
			t.Errorf("%s: the store page lacks %s", name, smoke.StoreMarker("demo"))
		}
		if name != "default" && strings.Contains(page, `class="shop-search"`) {
			t.Errorf("%s: the search form still renders, so this test proves nothing", name)
		}
	}
}
