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
	// SEO is the search title and description of the store page (#928).
	SEO StoreSEO `json:"seo,omitzero"`
	// Sections is the order of the page's sections, from StoreSections.
	// Empty means DefaultStoreSections. A section left out is hidden, but
	// the product list can never be hidden.
	Sections StoreSectionOrder `json:"sections,omitempty"`
	// Nav is the store's menu (#926): links to the store's own pages.
	Nav StoreNav `json:"nav,omitempty"`
	// Categories is the order of the store's category list and the
	// categories left out of it (#927). Empty means every category, as
	// products have them.
	Categories StoreCategories `json:"categories,omitempty"`
	// Promo is the store's one promotion banner (#929); see store_promo.go.
	Promo StorePromo `json:"promo,omitzero"`
	// Layout names one of StoreLayouts; "" is the standard page (#1409).
	Layout string `json:"layout,omitempty"`
	// About is a short text for layouts that show one in place of the
	// store's long description.
	About string `json:"about,omitempty"`
	// OpenAllDay says the store itself is open 24 hours. It never changes
	// when pickup orders are taken: the pickup hours decide that.
	OpenAllDay bool `json:"open_all_day,omitempty"`
	// Featured is the product category shown first, "" for none.
	Featured string `json:"featured,omitempty"`
}

// StoreSectionOrder is a list of StoreSections. It is kept as one string so
// that StoreTheme, and the Storefront that carries it, stay comparable; in
// JSON it is an array of names.
type StoreSectionOrder string

// SectionOrder builds a StoreSectionOrder from section names.
func SectionOrder(sections ...string) StoreSectionOrder {
	return StoreSectionOrder(strings.Join(sections, ","))
}

// List returns the section names in order.
func (o StoreSectionOrder) List() []string {
	if o == "" {
		return nil
	}
	return strings.Split(string(o), ",")
}

// MarshalJSON writes the order as an array of names.
func (o StoreSectionOrder) MarshalJSON() ([]byte, error) {
	l := o.List()
	if l == nil {
		l = []string{}
	}
	return json.Marshal(l)
}

// UnmarshalJSON reads an array of names. Names are checked by Validate.
func (o *StoreSectionOrder) UnmarshalJSON(b []byte) error {
	var l []string
	if err := json.Unmarshal(b, &l); err != nil {
		return err
	}
	for _, s := range l {
		if strings.Contains(s, ",") {
			return themeError("section %q is not one of %s", s, strings.Join(StoreSections, ", "))
		}
	}
	*o = SectionOrder(l...)
	return nil
}

// StoreHero is the store's opening section.
type StoreHero struct {
	Headline string `json:"headline,omitempty"`
	Subline  string `json:"subline,omitempty"`
	// HideBanner hides the uploaded banner image. The default shows it,
	// as stores did before Studio.
	HideBanner bool `json:"hide_banner,omitempty"`
	// ButtonLabel and ButtonTarget (#925) add one button to the hero. The
	// target is a place on the store page from StoreHeroTargets, never a
	// URL, so a button cannot send customers to another site. Both are set
	// or both are empty.
	ButtonLabel  string `json:"button_label,omitempty"`
	ButtonTarget string `json:"button_target,omitempty"`
}

// StoreSEO is how the store appears in search results and link previews.
// Empty fields fall back to the store's name and description.
type StoreSEO struct {
	Title       string `json:"title,omitempty"`
	Description string `json:"description,omitempty"`
}

// Approved choices. Contrast for each accent is checked in #923 before the
// storefront template uses it.
var (
	StoreAccents    = []string{"navy", "pomegranate", "forest", "plum", "teal", "charcoal"}
	StoreTypeScales = []string{"standard", "large", "compact"}
	StoreSections   = []string{"hero", "pickup", "categories", "products"}
	// StoreLayouts are whole-page layouts. "kitchen" is for a gas station
	// or shop with hot food: pictures and food first, details after.
	// "fashion" is for clothing, jewelry and boutiques: large portrait
	// photos, collections and a shopping bag (#1497).
	StoreLayouts = []string{"standard", "kitchen", "fashion"}
	// StoreHeroTargets are where the hero button can jump to.
	StoreHeroTargets = []string{"products", "search"}
	// DefaultStoreSections is the order stores had before Studio.
	DefaultStoreSections = []string{"hero", "pickup", "categories", "products"}
)

// Limits on theme copy and size.
const (
	MaxStoreHeadlineRunes = 80
	MaxStoreSublineRunes  = 200
	MaxStoreButtonRunes   = 24
	// Search engines cut titles near 60 and descriptions near 160 characters.
	MaxStoreSEOTitleRunes       = 60
	MaxStoreSEODescriptionRunes = 160
	MaxStoreThemeBytes          = 16384
	MaxStoreAboutRunes          = 200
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
	t.Promo = t.Promo.trimmed()
	t.SEO.Title = strings.TrimSpace(t.SEO.Title)
	t.SEO.Description = strings.TrimSpace(t.SEO.Description)
	t.Hero.ButtonLabel = strings.TrimSpace(t.Hero.ButtonLabel)
	t.Hero.ButtonTarget = strings.TrimSpace(t.Hero.ButtonTarget)
	t.Categories = t.Categories.trimmed()
	if l := t.Sections.List(); l != nil {
		for i, v := range l {
			l[i] = strings.TrimSpace(v)
		}
		t.Sections = SectionOrder(l...)
	}
	t.Nav = t.Nav.trimmed()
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
	if t.Layout != "" && !oneOf(t.Layout, StoreLayouts) {
		return themeError("layout %q is not one of %s", t.Layout, strings.Join(StoreLayouts, ", "))
	}
	if !plainStoreCopy(t.About, MaxStoreAboutRunes) {
		return themeError("about text must be plain text of at most %d characters", MaxStoreAboutRunes)
	}
	if !plainStoreCopy(t.Featured, MaxStoreCategoryRunes) {
		return themeError("featured category must be plain text of at most %d characters", MaxStoreCategoryRunes)
	}
	if !plainStoreCopy(t.Hero.Headline, MaxStoreHeadlineRunes) {
		return themeError("headline must be plain text of at most %d characters", MaxStoreHeadlineRunes)
	}
	if !plainStoreCopy(t.Hero.Subline, MaxStoreSublineRunes) {
		return themeError("subline must be plain text of at most %d characters", MaxStoreSublineRunes)
	}
	if err := t.Promo.validate(); err != nil {
		return err
	}
	if !plainStoreCopy(t.SEO.Title, MaxStoreSEOTitleRunes) {
		return themeError("search title must be plain text of at most %d characters", MaxStoreSEOTitleRunes)
	}
	if !plainStoreCopy(t.SEO.Description, MaxStoreSEODescriptionRunes) {
		return themeError("search description must be plain text of at most %d characters", MaxStoreSEODescriptionRunes)
	}
	if !plainStoreCopy(t.Hero.ButtonLabel, MaxStoreButtonRunes) {
		return themeError("button text must be plain text of at most %d characters", MaxStoreButtonRunes)
	}
	if t.Hero.ButtonTarget != "" && !oneOf(t.Hero.ButtonTarget, StoreHeroTargets) {
		return themeError("button target %q is not one of %s", t.Hero.ButtonTarget, strings.Join(StoreHeroTargets, ", "))
	}
	if (t.Hero.ButtonLabel == "") != (t.Hero.ButtonTarget == "") {
		return themeError("a hero button needs both text and a place to go")
	}
	if err := t.Categories.Validate(); err != nil {
		return err
	}
	if t.Layout == "kitchen" && t.Featured != "" && oneOf(t.Featured, t.Categories.Hidden()) {
		return themeError("the featured category %q is hidden", t.Featured)
	}
	if l := t.Sections.List(); l != nil {
		seen := map[string]bool{}
		for _, s := range l {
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
	return t.Nav.Validate()
}

// Resolved returns the theme with defaults filled in, for rendering.
func (t StoreTheme) Resolved() StoreTheme {
	if t.Accent == "" {
		t.Accent = StoreAccents[0]
	}
	if t.Type == "" {
		t.Type = StoreTypeScales[0]
	}
	if t.Layout == "" {
		t.Layout = StoreLayouts[0]
	}
	if t.Sections == "" {
		t.Sections = SectionOrder(DefaultStoreSections...)
	}
	return t
}

// Shows reports whether the resolved theme includes section.
func (t StoreTheme) Shows(section string) bool {
	return oneOf(section, t.Resolved().Sections.List())
}

// Equal reports whether two themes look the same once defaults are filled.
func (t StoreTheme) Equal(o StoreTheme) bool {
	return t.Resolved() == o.Resolved()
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

// PageTitle is the store page's <title>. An owner-written search title wins;
// otherwise it is the store's name.
func (t StoreTheme) PageTitle(storeName string) string {
	if t.SEO.Title != "" {
		return t.SEO.Title
	}
	return strings.TrimSpace(storeName) + " | Online store"
}

// PageDescription is the store page's meta description. An owner-written
// one wins; otherwise the store's own description, cut to the limit at a
// word boundary; otherwise a plain sentence naming the store.
func (t StoreTheme) PageDescription(storeName, storeDescription string) string {
	if t.SEO.Description != "" {
		return t.SEO.Description
	}
	d := strings.Join(strings.Fields(storeDescription), " ")
	if d == "" {
		return "Order from " + strings.TrimSpace(storeName) + " online and pick it up in person."
	}
	r := []rune(d)
	if len(r) <= MaxStoreSEODescriptionRunes {
		return d
	}
	cut := string(r[:MaxStoreSEODescriptionRunes-1])
	if i := strings.LastIndex(cut, " "); i > MaxStoreSEODescriptionRunes/2 {
		cut = cut[:i]
	}
	return strings.TrimRight(cut, " ,.;:-") + "…"
}

// FirstSentences returns the first n sentences of s on one line, or fewer
// when the next one would pass limit characters. It cuts only after a
// sentence, so what it returns always reads whole; a text without one that
// fits gives "". A full stop after an abbreviation doesn't end a sentence:
// when in doubt it returns more, never half a sentence.
func FirstSentences(s string, n, limit int) string {
	words := strings.Fields(s)
	out, count := "", 0
	cur := ""
	for i, w := range words {
		if cur != "" {
			cur += " "
		}
		cur += w
		if !endsSentence(w) && i != len(words)-1 {
			continue
		}
		next := strings.TrimSpace(out + " " + cur)
		if utf8.RuneCountInString(next) > limit {
			break
		}
		out, cur = next, ""
		if count++; count == n {
			break
		}
	}
	return out
}

// storeAbbreviations are words store descriptions write with a full stop.
var storeAbbreviations = strings.Fields(`st ste ave av rd blvd dr ln hwy pkwy pl sq ct rte apt no nos mt ft
	mr mrs ms jr sr prof rev inc co corp ltd llc bros dept est vs etc approx min hr hrs oz lb lbs pc pcs tel ph ext
	mon tue tues wed thu thur thurs fri sat sun jan feb mar apr jun jul aug sep sept oct nov dec`)

// endsSentence reports whether a sentence ends after word w. Initials and
// words with a full stop inside ("U.S.", "p.m.") count as abbreviations.
func endsSentence(w string) bool {
	if strings.HasSuffix(w, "!") || strings.HasSuffix(w, "?") {
		return true
	}
	stem, ok := strings.CutSuffix(w, ".")
	stem = strings.ToLower(strings.TrimLeft(stem, `("'“‘`))
	return ok && utf8.RuneCountInString(stem) > 1 && !strings.Contains(stem, ".") && !oneOf(stem, storeAbbreviations)
}
