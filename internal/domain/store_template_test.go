package domain

import (
	"encoding/json"
	"errors"
	"testing"
)

// Every starting look (#1102) is a valid theme that survives being stored,
// and uses only approved accents, whose contrast TestStoreAccentContrast
// checks in light and dark mode.
func TestStoreTemplatesAreValidThemes(t *testing.T) {
	seen := map[string]bool{}
	for _, tpl := range StoreTemplates {
		if tpl.Name == "" || tpl.Label == "" || tpl.About == "" || seen[tpl.Name] {
			t.Fatalf("template %q needs a unique name, a label and a description", tpl.Name)
		}
		seen[tpl.Name] = true
		got, err := StoreTheme{}.ApplyTemplate(tpl.Name)
		if err != nil {
			t.Fatalf("%s: %v", tpl.Name, err)
		}
		if !oneOf(got.Accent, StoreAccents) || !got.Shows("products") || got.Equal(StoreTheme{}) {
			t.Fatalf("%s: %+v", tpl.Name, got)
		}
		// A look that hid a section could hide the place an owner's own
		// button goes to.
		if len(got.Resolved().Sections.List()) != len(StoreSections) {
			t.Fatalf("%s hides a section: %s", tpl.Name, got.Sections)
		}
		if got.Hero.Headline != "" || got.Hero.Subline != "" {
			t.Fatalf("%s writes a headline for the owner", tpl.Name)
		}
		raw, err := json.Marshal(got)
		if err != nil {
			t.Fatal(err)
		}
		if back, err := DecodeStoreTheme(raw); err != nil || back != got {
			t.Fatalf("%s does not survive storage: %+v, %v", tpl.Name, back, err)
		}
	}
}

func TestApplyTemplateKeepsWhatTheOwnerWrote(t *testing.T) {
	mine, err := DecodeStoreTheme([]byte(`{"accent":"navy","type":"large","sections":["products"],
		"hero":{"headline":"Family recipes","subline":"Since 1998","hide_banner":true,"button_label":"Order lunch","button_target":"search"},
		"seo":{"title":"Our shop","description":"Lunch downtown"},"promo":{"text":"Tamales 2 for 1","starts":"2026-12-24","ends":"2026-12-26"}}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, tpl := range StoreTemplates {
		got, err := mine.ApplyTemplate(tpl.Name)
		if err != nil {
			t.Fatal(err)
		}
		want := mine
		want.Accent, want.Type, want.Sections = got.Accent, got.Type, got.Sections
		if got != want {
			t.Fatalf("%s changed the owner's own text or choices:\n got %+v\nwant %+v", tpl.Name, got, want)
		}
	}
	for _, name := range []string{"", "Restaurant", "casino", "<b>"} {
		if _, err := mine.ApplyTemplate(name); !errors.Is(err, ErrInvalidStoreTheme) {
			t.Fatalf("template %q: %v", name, err)
		}
	}
}
