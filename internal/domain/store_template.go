package domain

// StoreTemplate is a starting look for one kind of business (#1102): colour,
// text size, page order and a button. It is a fixed list in code, and
// applying one gives an ordinary StoreTheme that is validated and saved as a
// draft like any other.
type StoreTemplate struct {
	Name, Label, About string
	accent, scale      string
	sections           StoreSectionOrder
	button             string
}

// StoreTemplates are the starting looks an owner can choose from. They hold
// no headline and nothing else that would claim something about a business.
var StoreTemplates = []StoreTemplate{
	{Name: "restaurant", Label: "Restaurant or food counter", About: "Pomegranate, with the menu before pickup details.",
		accent: "pomegranate", sections: SectionOrder("hero", "categories", "products", "pickup"), button: "See the menu"},
	{Name: "grocery", Label: "Grocery or convenience store", About: "Forest green and smaller headings, with search first, so more products fit on a phone.",
		accent: "forest", scale: "compact", sections: SectionOrder("categories", "hero", "products", "pickup"), button: "Shop now"},
	{Name: "retail", Label: "Retail shop", About: "Plum, with your banner, then categories and products.",
		accent: "plum", sections: SectionOrder("hero", "categories", "products", "pickup"), button: "Shop now"},
	{Name: "services", Label: "Services", About: "Teal and larger text, with your details before the list and no search box.",
		accent: "teal", scale: "large", sections: SectionOrder("hero", "pickup", "products"), button: "See our services"},
}

// ApplyTemplate returns the theme with the named template's colour, text
// size and page order. Everything the owner wrote or chose elsewhere stays:
// headline, menu, categories, promotion, search text and banner choice. The
// template's button is added only when the theme has none. An unknown name is
// ErrInvalidStoreTheme.
func (t StoreTheme) ApplyTemplate(name string) (StoreTheme, error) {
	for _, tpl := range StoreTemplates {
		if tpl.Name != name {
			continue
		}
		t.Accent, t.Type, t.Sections = tpl.accent, tpl.scale, tpl.sections
		if t.Hero.ButtonLabel == "" && t.Hero.ButtonTarget == "" {
			t.Hero.ButtonLabel, t.Hero.ButtonTarget = tpl.button, "products"
		}
		return t, t.Validate()
	}
	return StoreTheme{}, themeError("template is not one of the approved ones")
}
