package domain

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestDecodeStoreThemeAccepts(t *testing.T) {
	cases := map[string]StoreTheme{
		``:   {},
		`{}`: {},
		`{"accent":" forest ","type":"large","hero":{"headline":"  Fresh tamales daily ","subline":"Pickup in 20 minutes","hide_banner":true},"sections":[" hero","products","pickup"]}`: {
			Accent: "forest", Type: "large",
			Hero:     StoreHero{Headline: "Fresh tamales daily", Subline: "Pickup in 20 minutes", HideBanner: true},
			Sections: SectionOrder("hero", "products", "pickup"),
		},
		`{"hero":{"headline":"Café & Grocería — 100% local"}}`: {Hero: StoreHero{Headline: "Café & Grocería — 100% local"}},
	}
	for raw, want := range cases {
		got, err := DecodeStoreTheme([]byte(raw))
		if err != nil {
			t.Fatalf("%s: %v", raw, err)
		}
		if got != want {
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
		`{"accent":"navy"`,
		`{"sections":"hero,products"}`,
		`{"sections":["products","hero,pickup"]}`, // truncated
		"{\"hero\":{\"headline\":\"\xff\"}}",      // not UTF-8
		`{"hero":{"headline":"` + strings.Repeat("x", MaxStoreThemeBytes) + `"}}`, // too large
	} {
		if _, err := DecodeStoreTheme([]byte(raw)); !errors.Is(err, ErrInvalidStoreTheme) {
			t.Errorf("%.60s: err = %v, want ErrInvalidStoreTheme", raw, err)
		}
	}
}

func TestStoreThemeJSONRoundTrip(t *testing.T) {
	in := StoreTheme{Accent: "teal", Hero: StoreHero{Headline: "Hi"}, Sections: SectionOrder("products", "hero")}
	b, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != `{"accent":"teal","hero":{"headline":"Hi"},"sections":["products","hero"]}` {
		t.Fatalf("json: %s", b)
	}
	out, err := DecodeStoreTheme(b)
	if err != nil || out != in {
		t.Fatalf("round trip: %+v %v", out, err)
	}
	if b, _ := json.Marshal(StoreTheme{}); string(b) != `{"hero":{}}` {
		t.Fatalf("empty theme json: %s", b)
	}
}

func TestStoreThemeResolvedDefaults(t *testing.T) {
	r := StoreTheme{}.Resolved()
	if r.Accent != "navy" || r.Type != "standard" || r.Sections != "hero,pickup,categories,products" {
		t.Fatalf("defaults: %+v", r)
	}
	custom := StoreTheme{Sections: SectionOrder("products", "hero")}
	if custom.Shows("pickup") || !custom.Shows("hero") {
		t.Fatal("Shows must follow the chosen sections")
	}
	if !(StoreTheme{}).Equal(StoreTheme{Accent: "navy", Type: "standard", Sections: SectionOrder(DefaultStoreSections...)}) {
		t.Fatal("an empty theme equals the explicit defaults")
	}
}

func TestStorePromoValidation(t *testing.T) {
	ok := StorePromo{Text: "Tamales & atole 2x1", Link: "https://example.com/menu?a=1&b=2", Starts: "2026-12-20", Ends: "2026-12-26"}
	if err := (StoreTheme{Promo: ok}).Validate(); err != nil {
		t.Fatalf("valid promo refused: %v", err)
	}
	if err := (StoreTheme{Promo: StorePromo{Text: "Sale", Starts: "2026-12-20", Ends: "2026-12-20"}}).Validate(); err != nil {
		t.Fatalf("one-day promo without link refused: %v", err)
	}
	bad := map[string]StorePromo{
		"markup":         {Text: "<b>x</b>", Starts: "2026-12-20", Ends: "2026-12-21"},
		"too long":       {Text: strings.Repeat("x", MaxStorePromoTextRunes+1), Starts: "2026-12-20", Ends: "2026-12-21"},
		"dates only":     {Starts: "2026-12-20", Ends: "2026-12-21"},
		"no dates":       {Text: "Sale"},
		"bad date":       {Text: "Sale", Starts: "2026-13-01", Ends: "2026-13-02"},
		"unpadded date":  {Text: "Sale", Starts: "2026-1-5", Ends: "2026-1-6"},
		"end before":     {Text: "Sale", Starts: "2026-12-21", Ends: "2026-12-20"},
		"too long a run": {Text: "Sale", Starts: "2026-01-01", Ends: "2028-01-01"},
		"javascript":     {Text: "Sale", Link: "javascript:alert(1)", Starts: "2026-12-20", Ends: "2026-12-21"},
		"http":           {Text: "Sale", Link: "http://example.com", Starts: "2026-12-20", Ends: "2026-12-21"},
		"credentials":    {Text: "Sale", Link: "https://a:b@example.com", Starts: "2026-12-20", Ends: "2026-12-21"},
		"quote":          {Text: "Sale", Link: `https://example.com/"onclick=x`, Starts: "2026-12-20", Ends: "2026-12-21"},
		"no host":        {Text: "Sale", Link: "https:///x", Starts: "2026-12-20", Ends: "2026-12-21"},
		"relative":       {Text: "Sale", Link: "/cart", Starts: "2026-12-20", Ends: "2026-12-21"},
	}
	for name, p := range bad {
		if err := (StoreTheme{Promo: p}).Validate(); !errors.Is(err, ErrInvalidStoreTheme) {
			t.Errorf("%s: err = %v, want ErrInvalidStoreTheme", name, err)
		}
	}
	// JSON: an absent banner adds nothing; a banner round-trips; unknown keys are refused.
	if b, _ := json.Marshal(StoreTheme{}); string(b) != `{"hero":{}}` {
		t.Fatalf("empty theme json: %s", b)
	}
	b, _ := json.Marshal(StoreTheme{Promo: ok})
	out, err := DecodeStoreTheme(b)
	if err != nil || out.Promo != ok {
		t.Fatalf("round trip: %+v %v", out, err)
	}
	if _, err := DecodeStoreTheme([]byte(`{"promo":{"text":"x","price":1}}`)); err == nil {
		t.Error("unknown promo field accepted")
	}
}

func TestStorePromoActiveOn(t *testing.T) {
	p := StorePromo{Text: "Sale", Starts: "2026-12-20", Ends: "2026-12-26"}
	for day, want := range map[string]bool{"2026-12-19": false, "2026-12-20": true, "2026-12-26": true, "2026-12-27": false} {
		if p.ActiveOn(day) != want {
			t.Errorf("ActiveOn(%s) = %v", day, !want)
		}
	}
	if (StorePromo{}).ActiveOn("2026-12-20") {
		t.Error("empty promo is active")
	}
}

func TestStoreSEOValidation(t *testing.T) {
	got, err := DecodeStoreTheme([]byte(`{"seo":{"title":"  Fresh tamales in Austin ","description":"Order ahead & pick up."}}`))
	if err != nil {
		t.Fatal(err)
	}
	if got.SEO.Title != "Fresh tamales in Austin" || got.SEO.Description != "Order ahead & pick up." {
		t.Fatalf("got %+v", got.SEO)
	}
	for _, raw := range []string{
		`{"seo":{"title":"` + strings.Repeat("a", MaxStoreSEOTitleRunes+1) + `"}}`,
		`{"seo":{"description":"` + strings.Repeat("a", MaxStoreSEODescriptionRunes+1) + `"}}`,
		`{"seo":{"title":"<script>x</script>"}}`,
		`{"seo":{"description":"a\u0000b"}}`,
		`{"seo":{"keywords":"x"}}`,
	} {
		if _, err := DecodeStoreTheme([]byte(raw)); !errors.Is(err, ErrInvalidStoreTheme) {
			t.Errorf("%.60s: err = %v, want ErrInvalidStoreTheme", raw, err)
		}
	}
	// Exactly at the limits is fine.
	ok := `{"seo":{"title":"` + strings.Repeat("é", MaxStoreSEOTitleRunes) + `","description":"` + strings.Repeat("é", MaxStoreSEODescriptionRunes) + `"}}`
	if _, err := DecodeStoreTheme([]byte(ok)); err != nil {
		t.Fatalf("at the limit: %v", err)
	}
}

func TestStoreSEOFallbacks(t *testing.T) {
	var def StoreTheme
	if got := def.PageTitle("Mi Tienda"); got != "Mi Tienda | Online store" {
		t.Errorf("title fallback = %q", got)
	}
	if got := def.PageDescription("Mi Tienda", ""); got != "Order from Mi Tienda online and pick it up in person." {
		t.Errorf("description fallback = %q", got)
	}
	if got := def.PageDescription("Mi Tienda", "  Fresh   bread\n daily "); got != "Fresh bread daily" {
		t.Errorf("store description = %q", got)
	}
	long := strings.Repeat("word ", 60)
	got := def.PageDescription("Mi Tienda", long)
	if n := len([]rune(got)); n > MaxStoreSEODescriptionRunes || !strings.HasSuffix(got, "…") || strings.Contains(got, "word…") == false {
		t.Errorf("long description not cut cleanly (%d runes): %q", n, got)
	}
	set := StoreTheme{SEO: StoreSEO{Title: "Custom", Description: "Mine"}}
	if set.PageTitle("X") != "Custom" || set.PageDescription("X", "other") != "Mine" {
		t.Error("owner text must win over fallbacks")
	}
}

func TestStoreNav(t *testing.T) {
	got, err := DecodeStoreTheme([]byte(`{"nav":[{"page":" cart ","label":" Basket "},{"page":"home","label":"Shop"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if want := NewStoreNav(StoreNavLink{"cart", "Basket"}, StoreNavLink{"home", "Shop"}); got.Nav != want {
		t.Fatalf("got %q", got.Nav)
	}
	b, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	again, err := DecodeStoreTheme(b)
	if err != nil || again != got || !again.Equal(got) {
		t.Fatalf("round trip: %s %v", b, err)
	}
	if (StoreTheme{Nav: got.Nav}).Equal(StoreTheme{}) {
		t.Error("a menu changes the look")
	}
	if b, _ := json.Marshal(StoreTheme{}); strings.Contains(string(b), "nav") {
		t.Errorf("default theme stores a menu: %s", b)
	}
	// A label cannot smuggle in a second link.
	if n := NewStoreNav(StoreNavLink{"home", "a\nhome\tb"}); len(n.List()) != 1 {
		t.Errorf("label split into %d links", len(n.List()))
	}
}

func TestStoreNavRefuses(t *testing.T) {
	for _, raw := range []string{
		`{"nav":[{"page":"https://evil.example/","label":"Shop"}]}`,                // a URL, not a page
		`{"nav":[{"page":"/shop/other-shop","label":"Shop"}]}`,                     // another store
		`{"nav":[{"page":"checkout","label":"Pay"}]}`,                              // not a menu page
		`{"nav":[{"page":"home","label":"Shop"},{"page":"home","label":"Again"}]}`, // twice
		`{"nav":[{"page":"home","label":""}]}`,                                     // empty label
		`{"nav":[{"page":"home","label":"<script>"}]}`,                             // markup
		`{"nav":[{"page":"home","label":"` + strings.Repeat("a", MaxStoreNavLabelRunes+1) + `"}]}`,
		`{"nav":[{"page":"home","label":"Shop","href":"https://evil.example"}]}`, // unknown field
		`{"nav":[{"page":"home","label":"a"},{"page":"cart","label":"b"},{"page":"order","label":"c"},{"page":"home","label":"d"}]}`,
		`{"nav":"home"}`,
		`{"nav":[{"page":"home","label":"line\u0000break"}]}`,
	} {
		if _, err := DecodeStoreTheme([]byte(raw)); !errors.Is(err, ErrInvalidStoreTheme) {
			t.Errorf("%.70s: err = %v, want ErrInvalidStoreTheme", raw, err)
		}
	}
}
