package domain

import (
	"bytes"
	"encoding/json"
	"io"
	"strings"
)

// Storefront navigation (Store Studio, #926). The owner chooses which of
// their own store's pages appear in the store's menu, in what order, and
// what each link says. A link names a page from StoreNavPages, never a URL:
// the address is built when the page is drawn, from the store being shown,
// so a link can only ever lead to a page of that same store.

// StoreNavPages are the store pages a menu can link to.
var StoreNavPages = []string{"home", "cart", "order"}

// DefaultStoreNavLabels is what a link says when the owner leaves its label
// empty.
var DefaultStoreNavLabels = map[string]string{"home": "Shop", "cart": "Cart", "order": "Check my order"}

// Limits on menu links.
const (
	MaxStoreNavLinks      = 3
	MaxStoreNavLabelRunes = 24
)

// StoreNavLink is one menu entry.
type StoreNavLink struct {
	Page  string `json:"page"`
	Label string `json:"label"`
}

// StoreNav is the ordered menu. It is kept as one string, like
// StoreSectionOrder, so that StoreTheme stays comparable; in JSON it is an
// array of {page, label}. Empty means no menu, which is how stores looked
// before Studio.
type StoreNav string

// NewStoreNav builds a StoreNav from links. Tabs and line breaks, which
// separate links in the stored form, become spaces, so one link can never
// pass for two.
func NewStoreNav(links ...StoreNavLink) StoreNav {
	flat := strings.NewReplacer("\t", " ", "\n", " ", "\r", " ")
	parts := make([]string, len(links))
	for i, l := range links {
		parts[i] = flat.Replace(l.Page) + "\t" + flat.Replace(l.Label)
	}
	return StoreNav(strings.Join(parts, "\n"))
}

// List returns the links in order.
func (n StoreNav) List() []StoreNavLink {
	if n == "" {
		return nil
	}
	var out []StoreNavLink
	for _, line := range strings.Split(string(n), "\n") {
		page, label, _ := strings.Cut(line, "\t")
		out = append(out, StoreNavLink{Page: page, Label: label})
	}
	return out
}

// MarshalJSON writes the menu as an array.
func (n StoreNav) MarshalJSON() ([]byte, error) {
	l := n.List()
	if l == nil {
		l = []StoreNavLink{}
	}
	return json.Marshal(l)
}

// UnmarshalJSON reads an array of links, refusing unknown fields. Values
// are checked by Validate.
func (n *StoreNav) UnmarshalJSON(b []byte) error {
	var l []StoreNavLink
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&l); err != nil {
		return themeError("navigation is not a list of links")
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		return themeError("trailing data")
	}
	*n = NewStoreNav(l...)
	return nil
}

func (n StoreNav) trimmed() StoreNav {
	l := n.List()
	if l == nil {
		return n
	}
	for i := range l {
		l[i].Page = strings.TrimSpace(l[i].Page)
		l[i].Label = strings.TrimSpace(l[i].Label)
	}
	return NewStoreNav(l...)
}

// Validate checks the menu: at most MaxStoreNavLinks links, each to a known
// page listed once, each with plain-text copy that is not empty.
func (n StoreNav) Validate() error {
	l := n.List()
	if len(l) > MaxStoreNavLinks {
		return themeError("the menu can have at most %d links", MaxStoreNavLinks)
	}
	seen := map[string]bool{}
	for _, link := range l {
		if !oneOf(link.Page, StoreNavPages) {
			return themeError("menu page %q is not one of %s", link.Page, strings.Join(StoreNavPages, ", "))
		}
		if seen[link.Page] {
			return themeError("menu page %q is listed twice", link.Page)
		}
		seen[link.Page] = true
		if link.Label == "" || !plainStoreCopy(link.Label, MaxStoreNavLabelRunes) {
			return themeError("menu labels are plain text of 1 to %d characters", MaxStoreNavLabelRunes)
		}
	}
	return nil
}
