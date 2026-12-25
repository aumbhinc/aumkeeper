package services

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
)

// Suggested categories for products that have none (#1699), from the owner's
// own products only: no AI and no outside service. A product is matched by
// its brand, or by a word of its name, when that brand or word is on two or
// more products of one category and on none of another. Nothing is applied without the owner's tick.

// CategorySuggestion is the products one reason files in one category.
type CategorySuggestion struct {
	Key      string // names the group in a form
	Category string // one the business already has
	Reason   string // "brand Coca-Cola", "name contains cola"
	IDs      []int
	Examples []string
}

// suggestExamples is how many names a group shows.
const suggestExamples = 4

// commonWords say nothing about what kind of thing a product is.
var commonWords = map[string]bool{}

func init() {
	for _, w := range strings.Fields(`the and for with from new of
		pack packs box case bag bags can cans bottle bottles jar tin tub roll sleeve carton
		count each pair set kit piece pieces bulk single value family size sized
		small medium large extra mini big jumbo giant regular original classic assorted
		ounce ounces fluid pound pounds gram grams liter litre liters litres gallon quart pint
		flavor flavored flavour premium deluxe plus free lite light`) {
		commonWords[w] = true
	}
}

// distinctiveWords are the words of a name that may place a product: whole
// words of 3 or more letters, without numbers, sizes or units.
func distinctiveWords(name string) []string {
	var out []string
	for _, w := range domain.NameWords(name) {
		if utf8.RuneCountInString(w) < 3 || commonWords[w] || strings.IndexFunc(w, unicode.IsDigit) >= 0 || slices.Contains(out, w) {
			continue
		}
		out = append(out, w)
	}
	return out
}

func brandKey(s string) string { return strings.ToLower(strings.Join(strings.Fields(s), " ")) }

// suggestCategories matches unfiled products against filed ones, both in name
// order.
func suggestCategories(filed, unfiled []repository.BulkProduct) []CategorySuggestion {
	type seen struct {
		category string // lower case
		n        int    // products with it
		mixed    bool   // in more than one category
	}
	add := func(m map[string]*seen, key, category string) {
		switch s := m[key]; {
		case s == nil:
			m[key] = &seen{category: category, n: 1}
		case s.category != category:
			s.mixed = true
		default:
			s.n++
		}
	}
	brands, words := map[string]*seen{}, map[string]*seen{}
	spelling := map[string]string{}
	for _, p := range filed {
		name := strings.TrimSpace(p.Category)
		c := strings.ToLower(name)
		if spelling[c] == "" {
			spelling[c] = name // the first by product name, as the list shows it
		}
		if b := brandKey(p.Brand); b != "" {
			add(brands, b, c)
		}
		for _, w := range distinctiveWords(p.Name) {
			add(words, w, c)
		}
	}
	groups := map[[2]string]*CategorySuggestion{}
	for _, p := range unfiled {
		var category, reason string
		if s := brands[brandKey(p.Brand)]; s != nil && !s.mixed && s.n >= 2 {
			category, reason = s.category, "brand "+strings.TrimSpace(p.Brand)
		}
		// Every telling word of the name has to agree, with the brand too.
		best, conflict := 0, false
		for _, w := range distinctiveWords(p.Name) {
			s := words[w]
			if s == nil || s.mixed || s.n < 2 {
				continue
			}
			switch {
			case category != "" && s.category != category:
				conflict = true
			case category == "" || strings.HasPrefix(reason, "name ") && s.n > best:
				category, reason, best = s.category, "name contains "+w, s.n
			}
		}
		if category == "" || conflict {
			continue
		}
		key := [2]string{category, strings.ToLower(reason)}
		g := groups[key]
		if g == nil {
			sum := sha256.Sum256([]byte(key[0] + "\x00" + key[1]))
			g = &CategorySuggestion{Key: hex.EncodeToString(sum[:8]), Category: spelling[category], Reason: reason}
			groups[key] = g
		}
		g.IDs = append(g.IDs, p.ID)
		if len(g.Examples) < suggestExamples {
			g.Examples = append(g.Examples, p.Name)
		}
	}
	out := make([]CategorySuggestion, 0, len(groups))
	for _, g := range groups {
		out = append(out, *g)
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if len(a.IDs) != len(b.IDs) {
			return len(a.IDs) > len(b.IDs)
		}
		return a.Category+"\x00"+a.Reason < b.Category+"\x00"+b.Reason
	})
	return out
}

// CategoryState says why there may be nothing to suggest.
type CategoryState struct{ Filed, Unfiled int }

// SuggestCategories groups the business's products without a category by the
// category they look like. It changes nothing.
func (s *ProductService) SuggestCategories(ctx context.Context, workspaceID int) ([]CategorySuggestion, CategoryState, error) {
	if workspaceID <= 0 {
		return nil, CategoryState{}, ErrNoWorkspace
	}
	filed, unfiled, err := s.repo.CategoryNames(ctx, workspaceID)
	if err != nil {
		return nil, CategoryState{}, err
	}
	return suggestCategories(filed, unfiled), CategoryState{Filed: len(filed), Unfiled: len(unfiled)}, nil
}
