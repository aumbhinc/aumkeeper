package handlers

import (
	"sort"
	"strconv"
	"strings"
	"unicode"

	"aumkeeper/internal/domain"
)

// Category order and visibility in the Store Studio draft (#927).

// studioCategory is one row of the category form: Position is 0 when
// hidden, else 1-based.
type studioCategory struct {
	Name      string
	Position  int
	Positions []int
}

// studioCategoryRows lists the store's categories as the draft shows them:
// the listed ones in order, then the hidden ones.
func studioCategoryRows(available []string, c domain.StoreCategories) []studioCategory {
	shown := c.Apply(available)
	positions := make([]int, len(available))
	for i := range positions {
		positions[i] = i + 1
	}
	rows := make([]studioCategory, 0, len(available))
	listed := map[string]bool{}
	for i, n := range shown {
		listed[n] = true
		rows = append(rows, studioCategory{Name: n, Position: i + 1, Positions: positions})
	}
	for _, n := range available {
		if !listed[n] {
			rows = append(rows, studioCategory{Name: n, Position: 0, Positions: positions})
		}
	}
	return rows
}

// studioCategoriesFromForm reads the category rows (cat_name and cat_pos,
// side by side). Only categories that products of this store have are kept:
// a name from the form that is not in available is dropped, so a form cannot
// plant text in the theme. A malformed form is refused.
func studioCategoriesFromForm(form map[string][]string, available []string) (domain.StoreCategories, bool) {
	names, pos := form["cat_name"], form["cat_pos"]
	if len(names) != len(pos) || len(names) > domain.MaxStoreCategories {
		return "", false
	}
	have := map[string]bool{}
	for _, n := range available {
		have[n] = true
	}
	type placed struct {
		name     string
		pos, idx int
	}
	var shown []placed
	var hidden []string
	seen := map[string]bool{}
	for i, raw := range names {
		n := strings.TrimSpace(raw)
		p, err := strconv.Atoi(strings.TrimSpace(pos[i]))
		if err != nil || p < 0 || p > len(available) {
			return "", false
		}
		if strings.IndexFunc(n, unicode.IsControl) >= 0 || seen[n] {
			return "", false
		}
		seen[n] = true
		if !have[n] {
			continue
		}
		if p == 0 {
			hidden = append(hidden, n)
			continue
		}
		shown = append(shown, placed{n, p, i})
	}
	sort.SliceStable(shown, func(a, b int) bool {
		if shown[a].pos != shown[b].pos {
			return shown[a].pos < shown[b].pos
		}
		return shown[a].idx < shown[b].idx
	})
	order := make([]string, len(shown))
	for i, p := range shown {
		order[i] = p.name
	}
	// Leave the default (everything, in the store's own order) unset.
	if len(hidden) == 0 && strings.Join(order, "\x1f") == strings.Join(available, "\x1f") {
		return "", true
	}
	c := domain.CategoryChoice(order, hidden)
	return c, c.Validate() == nil
}
