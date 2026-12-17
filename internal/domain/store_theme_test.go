package domain

import (
	"errors"
	"strings"
	"testing"
)

func TestDecodeStoreThemeAccepts(t *testing.T) {
	cases := map[string]StoreTheme{
		``:   {},
		`{}`: {},
		`{"accent":" forest ","type":"large","hero":{"headline":"  Fresh tamales daily ","subline":"Pickup in 20 minutes","banner":true},"sections":["hero","products","pickup"]}`: {
			Accent: "forest", Type: "large",
			Hero:     StoreHero{Headline: "Fresh tamales daily", Subline: "Pickup in 20 minutes", Banner: true},
			Sections: []string{"hero", "products", "pickup"},
		},
		`{"hero":{"headline":"Café & Grocería — 100% local"}}`: {Hero: StoreHero{Headline: "Café & Grocería — 100% local"}},
	}
	for raw, want := range cases {
		got, err := DecodeStoreTheme([]byte(raw))
		if err != nil {
			t.Fatalf("%s: %v", raw, err)
		}
		if !got.Equal(want) || got.Accent != want.Accent || got.Hero != want.Hero {
			t.Fatalf("%s: got %+v, want %+v", raw, got, want)
		}
	}
}

func TestDecodeStoreThemeRefuses(t *testing.T) {
	long := strings.Repeat("a", MaxStoreHeadlineRunes+1)
	for _, raw := range []string{
		`{"accent":"#ff0000"}`,                       // raw colors are never accepted
		`{"accent":"red; background:url(x)"}`,        // CSS injection
		`{"type":"comic-sans"}`,                      // fonts outside the approved set
		`{"hero":{"headline":"<script>x</script>"}}`, // markup
		`{"hero":{"subline":"line\u0000break"}}`,     // control characters
		`{"hero":{"headline":"` + long + `"}}`,       // too long
		`{"sections":["hero","hero","products"]}`,    // duplicate
		`{"sections":["hero","pickup"]}`,             // products hidden
		`{"sections":["checkout","products"]}`,       // unknown section
		`{"price":1}`,                                // unknown field: cannot reach prices
		`{"slug":"other-shop"}`,                      // or another store
		`{"workspace_id":2}`,                         // or another tenant
		`{} {}`,                                      // trailing data
		`[]`,                                         // not an object
		`{"accent":"navy"`,                           // truncated
		"{\"hero\":{\"headline\":\"\xff\"}}",         // not UTF-8
		`{"hero":{"headline":"` + strings.Repeat("x", MaxStoreThemeBytes) + `"}}`, // too large
	} {
		if _, err := DecodeStoreTheme([]byte(raw)); !errors.Is(err, ErrInvalidStoreTheme) {
			t.Errorf("%.60s: err = %v, want ErrInvalidStoreTheme", raw, err)
		}
	}
}

func TestStoreThemeResolvedDefaults(t *testing.T) {
	r := StoreTheme{}.Resolved()
	if r.Accent != "navy" || r.Type != "standard" || strings.Join(r.Sections, ",") != "hero,categories,products,pickup" {
		t.Fatalf("defaults: %+v", r)
	}
	r.Sections[0] = "changed"
	if DefaultStoreSections[0] != "hero" {
		t.Fatal("Resolved must not share the default slice")
	}
	custom := StoreTheme{Sections: []string{"products", "hero"}}
	if custom.Shows("pickup") || !custom.Shows("hero") {
		t.Fatal("Shows must follow the chosen sections")
	}
	if !(StoreTheme{}).Equal(StoreTheme{Accent: "navy", Type: "standard", Sections: DefaultStoreSections}) {
		t.Fatal("an empty theme equals the explicit defaults")
	}
}
