package domain

import (
	"encoding/json"
	"strings"
)

// Category order and visibility for a storefront (Store Studio, #927).
// Categories are the ones products already have (products.category); a
// theme only says in which order the store lists them and which ones it
// leaves out of the category list. It never creates, renames or removes a
// product category and never hides a product.

// Limits on category lists. The store lists at most 50 categories
// (repository.PublicCategories), and a category filter value is at most 100
// characters.
const (
	MaxStoreCategories    = 50
	MaxStoreCategoryRunes = 100

	categoryNameSep = "\x1f" // between names; control characters are refused in names
	categoryListSep = "\x1e" // between the order and the hidden list
)

// StoreCategories is the owner's choice of category order and visibility.
// It is kept as one string so StoreTheme stays comparable; in JSON it is
// {"order":[...],"hidden":[...]} and the zero value is omitted.
type StoreCategories string

// CategoryChoice builds StoreCategories from an ordered list of names to
// show first and a list of names to hide.
func CategoryChoice(order, hidden []string) StoreCategories {
	if len(order) == 0 && len(hidden) == 0 {
		return ""
	}
	return StoreCategories(strings.Join(order, categoryNameSep) + categoryListSep + strings.Join(hidden, categoryNameSep))
}

func splitNames(s string) []string {
	if s == "" {
		return nil
	}
	return strings.Split(s, categoryNameSep)
}

func (c StoreCategories) parts() (order, hidden []string) {
	o, h, _ := strings.Cut(string(c), categoryListSep)
	return splitNames(o), splitNames(h)
}

// Order returns the category names the owner placed, in order.
func (c StoreCategories) Order() []string { o, _ := c.parts(); return o }

// Hidden returns the category names left out of the store's category list.
func (c StoreCategories) Hidden() []string { _, h := c.parts(); return h }

type storeCategoriesJSON struct {
	Order  []string `json:"order,omitempty"`
	Hidden []string `json:"hidden,omitempty"`
}

// MarshalJSON writes {"order":[...],"hidden":[...]}.
func (c StoreCategories) MarshalJSON() ([]byte, error) {
	o, h := c.parts()
	return json.Marshal(storeCategoriesJSON{Order: o, Hidden: h})
}

// UnmarshalJSON reads the object form. Names are checked by Validate.
func (c *StoreCategories) UnmarshalJSON(b []byte) error {
	var j storeCategoriesJSON
	if err := strictUnmarshal(b, &j); err != nil {
		return themeError("categories are not valid")
	}
	for _, n := range append(append([]string{}, j.Order...), j.Hidden...) {
		if strings.ContainsAny(n, categoryNameSep+categoryListSep) {
			return themeError("a category name has control characters")
		}
		// A lone blank name would encode to an empty list and slip past
		// Validate, so refuse it here.
		if strings.TrimSpace(n) == "" {
			return themeError("a category must be plain text of 1 to %d characters", MaxStoreCategoryRunes)
		}
	}
	*c = CategoryChoice(j.Order, j.Hidden)
	return nil
}

func strictUnmarshal(b []byte, v any) error {
	dec := json.NewDecoder(strings.NewReader(string(b)))
	dec.DisallowUnknownFields()
	return dec.Decode(v)
}

func (c StoreCategories) trimmed() StoreCategories {
	o, h := c.parts()
	for i := range o {
		o[i] = strings.TrimSpace(o[i])
	}
	for i := range h {
		h[i] = strings.TrimSpace(h[i])
	}
	return CategoryChoice(o, h)
}

// Validate checks counts, lengths, plain text, repeats, and that no
// category is both placed and hidden.
func (c StoreCategories) Validate() error {
	o, h := c.parts()
	seen := map[string]string{}
	for kind, list := range map[string][]string{"order": o, "hidden": h} {
		if len(list) > MaxStoreCategories {
			return themeError("at most %d categories can be listed", MaxStoreCategories)
		}
		for _, n := range list {
			if n == "" || !plainStoreCopy(n, MaxStoreCategoryRunes) {
				return themeError("a category must be plain text of 1 to %d characters", MaxStoreCategoryRunes)
			}
			if _, dup := seen[n]; dup {
				return themeError("category %q is listed twice", n)
			}
			seen[n] = kind
		}
	}
	return nil
}

// Apply returns the categories a store lists: the owner's placed
// categories that exist, in the owner's order, then every other available
// category in its given order, without the hidden ones. available is the
// store's categories as products have them.
func (c StoreCategories) Apply(available []string) []string {
	o, h := c.parts()
	have := make(map[string]bool, len(available))
	for _, n := range available {
		have[n] = true
	}
	skip := make(map[string]bool, len(o)+len(h))
	for _, n := range h {
		skip[n] = true
	}
	out := make([]string, 0, len(available))
	for _, n := range o {
		if have[n] && !skip[n] {
			out = append(out, n)
		}
		skip[n] = true
	}
	for _, n := range available {
		if !skip[n] {
			out = append(out, n)
		}
	}
	return out
}
