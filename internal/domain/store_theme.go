package domain

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"unicode"
	"unicode/utf8"
)

// StoreTheme is how a storefront looks (Store Studio, #921). It holds only
// choices from approved sets and short plain-text copy: never CSS, HTML,
// URLs, prices, stock, slugs, contact details or checkout settings, so a
// theme from a form or from Aum cannot change what a shop sells or charges,
// or inject markup. The same type is the live theme (storefronts.theme) and
// the owner's draft (storefront_studio_drafts.theme).
//
// The zero value is valid and means "the default look".
type StoreTheme struct {
	// Accent names one of StoreAccents; "" is the default.
	Accent string `json:"accent,omitempty"`
	// Type names one of StoreTypeScales; "" is the default. Stores use the
	// device's system font (docs/type-and-layout.md); only size and
	// weight vary.
	Type string `json:"type,omitempty"`
	// Hero is the top of the store page.
	Hero StoreHero `json:"hero"`
	// Sections is the order of the page's sections, from StoreSections.
	// Empty means DefaultStoreSections. A section left out is hidden, but
	// the product list can never be hidden.
	Sections []string `json:"sections,omitempty"`
}

// StoreHero is the store's opening section.
type StoreHero struct {
	Headline string `json:"headline,omitempty"`
	Subline  string `json:"subline,omitempty"`
	// Banner shows the uploaded banner image, if there is one.
	Banner bool `json:"banner,omitempty"`
}

// Approved choices. Contrast for each accent is checked in #923 before the
// storefront template uses it.
var (
	StoreAccents         = []string{"navy", "pomegranate", "forest", "plum", "teal", "charcoal"}
	StoreTypeScales      = []string{"standard", "large", "compact"}
	StoreSections        = []string{"hero", "categories", "products", "pickup"}
	DefaultStoreSections = []string{"hero", "categories", "products", "pickup"}
)

// Limits on theme copy and size.
const (
	MaxStoreHeadlineRunes = 80
	MaxStoreSublineRunes  = 200
	MaxStoreThemeBytes    = 16384
)

// ErrInvalidStoreTheme is returned for any theme that fails validation.
// The wrapped detail is for logs and owners, never model output echoed.
var ErrInvalidStoreTheme = errors.New("invalid store theme")

func themeError(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalidStoreTheme, fmt.Sprintf(format, args...))
}

// DecodeStoreTheme reads a theme from untrusted JSON (a form, Aum, or the
// database) and validates it. Unknown fields, trailing data and anything
// outside the approved sets are refused. Empty input is the default theme.
func DecodeStoreTheme(raw []byte) (StoreTheme, error) {
	var t StoreTheme
	if len(bytes.TrimSpace(raw)) == 0 {
		return t, nil
	}
	if len(raw) > MaxStoreThemeBytes || !utf8.Valid(raw) {
		return StoreTheme{}, themeError("too large or not UTF-8")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&t); err != nil {
		return StoreTheme{}, themeError("not a theme")
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		return StoreTheme{}, themeError("trailing data")
	}
	t = t.trimmed()
	if err := t.Validate(); err != nil {
		return StoreTheme{}, err
	}
	return t, nil
}

func (t StoreTheme) trimmed() StoreTheme {
	t.Accent = strings.TrimSpace(t.Accent)
	t.Type = strings.TrimSpace(t.Type)
	t.Hero.Headline = strings.TrimSpace(t.Hero.Headline)
	t.Hero.Subline = strings.TrimSpace(t.Hero.Subline)
	if len(t.Sections) > 0 {
		s := make([]string, len(t.Sections))
		for i, v := range t.Sections {
			s[i] = strings.TrimSpace(v)
		}
		t.Sections = s
	}
	return t
}

// Validate checks every field against the approved sets and limits.
func (t StoreTheme) Validate() error {
	if t.Accent != "" && !oneOf(t.Accent, StoreAccents) {
		return themeError("accent %q is not one of %s", t.Accent, strings.Join(StoreAccents, ", "))
	}
	if t.Type != "" && !oneOf(t.Type, StoreTypeScales) {
		return themeError("type %q is not one of %s", t.Type, strings.Join(StoreTypeScales, ", "))
	}
	if !plainStoreCopy(t.Hero.Headline, MaxStoreHeadlineRunes) {
		return themeError("headline must be plain text of at most %d characters", MaxStoreHeadlineRunes)
	}
	if !plainStoreCopy(t.Hero.Subline, MaxStoreSublineRunes) {
		return themeError("subline must be plain text of at most %d characters", MaxStoreSublineRunes)
	}
	if len(t.Sections) > 0 {
		seen := map[string]bool{}
		for _, s := range t.Sections {
			if !oneOf(s, StoreSections) {
				return themeError("section %q is not one of %s", s, strings.Join(StoreSections, ", "))
			}
			if seen[s] {
				return themeError("section %q is listed twice", s)
			}
			seen[s] = true
		}
		if !seen["products"] {
			return themeError("the product list cannot be hidden")
		}
	}
	return nil
}

// Resolved returns the theme with defaults filled in, for rendering.
func (t StoreTheme) Resolved() StoreTheme {
	if t.Accent == "" {
		t.Accent = StoreAccents[0]
	}
	if t.Type == "" {
		t.Type = StoreTypeScales[0]
	}
	if len(t.Sections) == 0 {
		t.Sections = append([]string(nil), DefaultStoreSections...)
	} else {
		t.Sections = append([]string(nil), t.Sections...)
	}
	return t
}

// Shows reports whether the resolved theme includes section.
func (t StoreTheme) Shows(section string) bool {
	return oneOf(section, t.Resolved().Sections)
}

// Equal reports whether two themes look the same once defaults are filled.
func (t StoreTheme) Equal(o StoreTheme) bool {
	a, b := t.Resolved(), o.Resolved()
	if a.Accent != b.Accent || a.Type != b.Type || a.Hero != b.Hero || len(a.Sections) != len(b.Sections) {
		return false
	}
	for i := range a.Sections {
		if a.Sections[i] != b.Sections[i] {
			return false
		}
	}
	return true
}

// plainStoreCopy allows empty text or plain text up to limit runes, with no
// angle brackets and no control characters.
func plainStoreCopy(s string, limit int) bool {
	if utf8.RuneCountInString(s) > limit || strings.ContainsAny(s, "<>") {
		return false
	}
	for _, r := range s {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}

func oneOf(s string, set []string) bool {
	for _, v := range set {
		if s == v {
			return true
		}
	}
	return false
}
