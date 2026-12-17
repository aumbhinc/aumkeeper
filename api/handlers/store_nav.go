package handlers

import (
	"net/url"
	"strconv"
	"strings"

	"aumkeeper/internal/domain"
)

// Storefront navigation (#926). The theme stores page names, never URLs;
// the address of each link is built here from the store being shown, so a
// menu can only lead to that store's own pages.

// navItem is one drawn menu entry. Href is empty when the entry is shown
// but not a link (a page the preview cannot open).
type navItem struct {
	Label, Href string
}

// NavItems returns the store menu for the theme being rendered. The cart
// and order-status pages are listed only while the store takes orders.
func (v storefrontView) NavItems() []navItem {
	var items []navItem
	for _, l := range v.Theme.Nav.List() {
		if l.Page != "home" && !v.Ordering {
			continue
		}
		it := navItem{Label: l.Label}
		switch {
		case v.Preview && l.Page == "home":
			it.Href = "/online-store/preview"
			if v.Draft {
				it.Href += "?draft=1"
			}
		case v.Preview:
			// Nothing can be ordered from a preview.
		default:
			base := "/shop/" + url.PathEscape(v.Store.Slug)
			switch l.Page {
			case "home":
				it.Href = base
			case "cart":
				it.Href = base + "/cart"
			case "order":
				it.Href = base + "/order"
			}
		}
		items = append(items, it)
	}
	return items
}

// studioNavRow is one row of the menu form: Position is 0 when the page is
// not in the menu, else 1-based.
type studioNavRow struct {
	Page, Name, Label string
	Position          int
	Positions         []int
}

var studioNavPageNames = map[string]string{"home": "Shop (catalog)", "cart": "Cart", "order": "Order status"}

func studioNavRows(nav domain.StoreNav) []studioNavRow {
	positions := make([]int, len(domain.StoreNavPages))
	for i := range positions {
		positions[i] = i + 1
	}
	in := nav.List()
	var rows []studioNavRow
	for _, p := range domain.StoreNavPages {
		row := studioNavRow{Page: p, Name: studioNavPageNames[p], Label: domain.DefaultStoreNavLabels[p], Positions: positions}
		for i, l := range in {
			if l.Page == p {
				row.Position, row.Label = i+1, l.Label
			}
		}
		rows = append(rows, row)
	}
	return rows
}

// studioNavFromForm reads the menu fields: nav-<page> is a position (0 or
// empty for left out) and nav-label-<page> its text, defaulting to the
// page's standard label. Anything else is left for domain validation.
func studioNavFromForm(get func(string) string) (domain.StoreNav, bool) {
	type placed struct {
		link     domain.StoreNavLink
		pos, idx int
	}
	var shown []placed
	for i, p := range domain.StoreNavPages {
		v := get("nav-" + p)
		if v == "" || v == "0" {
			continue
		}
		pos, err := strconv.Atoi(v)
		if err != nil || pos < 1 || pos > len(domain.StoreNavPages) {
			return "", false
		}
		label := strings.TrimSpace(get("nav-label-" + p))
		if label == "" {
			label = domain.DefaultStoreNavLabels[p]
		}
		shown = append(shown, placed{domain.StoreNavLink{Page: p, Label: label}, pos, i})
	}
	for a := 1; a < len(shown); a++ { // insertion sort: stable, tiny list
		for b := a; b > 0 && (shown[b].pos < shown[b-1].pos || shown[b].pos == shown[b-1].pos && shown[b].idx < shown[b-1].idx); b-- {
			shown[b], shown[b-1] = shown[b-1], shown[b]
		}
	}
	links := make([]domain.StoreNavLink, len(shown))
	for i, s := range shown {
		links[i] = s.link
	}
	return domain.NewStoreNav(links...), true
}
