package domain

import (
	"errors"
	"strings"
	"testing"
)

// The hero button (#925): plain text plus a place on the page, never a URL.
func TestStoreHeroButton(t *testing.T) {
	got, err := DecodeStoreTheme([]byte(`{"hero":{"headline":"Hi","button_label":"  Shop now ","button_target":"products"}}`))
	if err != nil {
		t.Fatal(err)
	}
	if got.Hero.ButtonLabel != "Shop now" || got.Hero.ButtonTarget != "products" {
		t.Fatalf("hero = %+v", got.Hero)
	}
	if got.Equal(StoreTheme{Hero: StoreHero{Headline: "Hi"}}) {
		t.Fatal("a button changes the look")
	}
	long := strings.Repeat("a", MaxStoreButtonRunes+1)
	for _, raw := range []string{
		`{"hero":{"button_label":"Shop"}}`,                                      // no place to go
		`{"hero":{"button_target":"products"}}`,                                 // no text
		`{"hero":{"button_label":"Go","button_target":"https://evil.example"}}`, // a URL
		`{"hero":{"button_label":"Go","button_target":"javascript:alert(1)"}}`,  // script
		`{"hero":{"button_label":"Go","button_target":"/checkout"}}`,            // a path
		`{"hero":{"button_label":"<b>Go</b>","button_target":"products"}}`,      // markup
		`{"hero":{"button_label":"` + long + `","button_target":"products"}}`,   // too long
		"{\"hero\":{\"button_label\":\"a\\u0000b\",\"button_target\":\"search\"}}",
	} {
		if _, err := DecodeStoreTheme([]byte(raw)); !errors.Is(err, ErrInvalidStoreTheme) {
			t.Errorf("%.70s: err = %v, want ErrInvalidStoreTheme", raw, err)
		}
	}
}
