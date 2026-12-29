package handlers

import (
	"net/url"
	"strconv"
	"strings"
	"unicode"

	"aumkeeper/internal/repository"
)

// The standard store's shelf (#1729): category tiles, a drawing by category
// for a product without a photo, what can be ordered first, and pages of
// repository.CatalogPageSize. The kitchen layout keeps its own arrangement.

// shopTile is one category on the store page. Href is "" in the owner's
// preview, where the tiles only show what customers get. Count is 0 when
// the page did not count.
type shopTile struct {
	Name, Icon, Href string
	Count            int
	Current          bool
}

// shopPager is the links under a page of products.
type shopPager struct {
	Page, Pages    int
	Prev, Next     string
	First, Through int // the products on this page, counted from 1
	Total          int
}

// shopChoice is the "Everything / Ready to order" choice above the products.
type shopChoice struct {
	AllHref, ReadyHref string
	All, Ready         int
	ReadyOnly          bool
}

// shopIcons picks a drawing for a category or product of a shop that is
// not a kitchen: checked in order, by whole words, one or many. The picture
// is decoration for an item without a photo, never a claim about it.
var shopIcons = []struct {
	icon  string
	words []string
}{
	{"icecream", []string{"ice cream", "novelty", "novelties", "popsicle", "gelato"}},
	{"ice", []string{"ice", "frozen", "freezer"}},
	{"cup", []string{"fountain", "coffee", "hot drink", "tea", "cappuccino", "icee", "slush", "slushie", "cocoa"}},
	{"bottle", []string{"soda", "pop", "cola", "juice", "water", "energy", "beverage", "drink", "sports drink", "soft drink"}},
	{"dairy", []string{"dairy", "milk", "cheese", "egg", "yogurt", "butter", "creamer"}},
	{"candy", []string{"candy", "candies", "gum", "chocolate", "mint", "sweet", "lollipop"}},
	{"snack", []string{"snack", "chip", "cookie", "jerky", "nut", "cracker", "popcorn", "pastry", "pastries", "bakery", "donut"}},
	{"basket", []string{"grocery", "groceries", "pantry", "canned", "bread", "produce", "household", "cleaning", "paper", "pet"}},
	{"tag", []string{"merchandise", "merch", "apparel", "clothing", "accessory", "accessories", "gift", "general", "toy", "electronic", "phone", "automotive", "auto", "health", "beauty"}},
}

// iconWords spells a name as lower-case words between single spaces, with
// one at each end, so a whole word can be looked for.
func iconWords(name string) string {
	return " " + strings.Join(strings.FieldsFunc(strings.ToLower(name), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	}), " ") + " "
}

// shopIconFor is the drawing for one name, or "" when no word is known.
func shopIconFor(name string) string {
	n := iconWords(name)
	for _, k := range shopIcons {
		for _, w := range k.words {
			if strings.Contains(n, " "+w+" ") || strings.Contains(n, " "+w+"s ") || strings.Contains(n, " "+w+"es ") {
				return k.icon
			}
		}
	}
	return ""
}

// shopIcon picks the drawing for a product without a photo: by its
// category, then by its own name, then by the kitchen's food words, and a
// plain bag when nothing fits. A category gets the same drawing on its tile.
func shopIcon(category, name string) string {
	for _, s := range []string{category, name} {
		if s == "" {
			continue
		}
		if icon := shopIconFor(s); icon != "" {
			return icon
		}
	}
	for _, s := range []string{category, name} {
		if icon := foodIcon(s); icon != "bag" {
			return icon
		}
	}
	return "bag"
}

// shelfQuery is the address of a page of the store's products: the search,
// category and "ready to order" choice kept, page 1 left out.
func shelfQuery(slug, search, category string, readyOnly bool, page int) string {
	q := url.Values{}
	if search != "" {
		q.Set("q", search)
	}
	if category != "" {
		q.Set("category", category)
	}
	if readyOnly {
		q.Set("show", "ready")
	}
	if page > 1 {
		q.Set("page", strconv.Itoa(page))
	}
	if len(q) == 0 {
		return "/shop/" + slug
	}
	return "/shop/" + slug + "?" + q.Encode()
}

// applyShelf fills the standard page's tiles, choice and pager. counts may
// be nil (the count failed): the page then shows no numbers and no choice,
// and still works.
func (v *storefrontView) applyShelf(f repository.CatalogFilter, total int, counts map[string]repository.CategoryCount, all repository.CategoryCount) {
	slug := v.Store.Slug
	page := max(f.Page, 1)
	v.offered, v.offeredKnown = all.Offered, counts != nil
	if len(v.Categories) > 1 {
		// A tile counts what tapping it lists, and lands on the products.
		count := func(c repository.CategoryCount) int {
			if f.ReadyOnly {
				return c.Ready
			}
			return c.All
		}
		const at = "#products-heading"
		tiles := make([]shopTile, 0, len(v.Categories)+1)
		tiles = append(tiles, shopTile{Name: "All", Icon: "bag", Href: shelfQuery(slug, "", "", f.ReadyOnly, 1) + at, Count: count(all), Current: f.Category == ""})
		for _, c := range v.Categories {
			tiles = append(tiles, shopTile{Name: c, Icon: shopIcon(c, ""), Href: shelfQuery(slug, "", c, f.ReadyOnly, 1) + at, Count: count(counts[c]), Current: c == f.Category})
		}
		v.Tiles = tiles
	}
	// The choice counts the category being looked at, or the whole store.
	// A search has no count of its own, so it only keeps a choice already made.
	scope := all
	if f.Category != "" {
		scope = counts[f.Category]
	}
	if f.Search != "" {
		scope = repository.CategoryCount{}
	}
	// A store that takes no orders now has nothing "ready to order".
	if f.ReadyOnly || (v.Ordering && scope.Ready > 0 && scope.Ready < scope.All) {
		v.Choice = &shopChoice{AllHref: shelfQuery(slug, f.Search, f.Category, false, 1), ReadyHref: shelfQuery(slug, f.Search, f.Category, true, 1),
			All: scope.All, Ready: scope.Ready, ReadyOnly: f.ReadyOnly}
	}
	pages := (total + repository.CatalogPageSize - 1) / repository.CatalogPageSize
	if pages > 1 || page > 1 {
		p := &shopPager{Page: page, Pages: pages, Total: total}
		if len(v.Products) > 0 {
			p.First = (page-1)*repository.CatalogPageSize + 1
			p.Through = p.First + len(v.Products) - 1
		}
		if page > 1 {
			p.Prev = shelfQuery(slug, f.Search, f.Category, f.ReadyOnly, min(page-1, max(pages, 1)))
		}
		if page < pages {
			p.Next = shelfQuery(slug, f.Search, f.Category, f.ReadyOnly, page+1)
		}
		v.Pager = p
	}
}

// previewTiles shows the owner's preview the tiles customers get, without
// links or counts.
func (v *storefrontView) previewTiles() {
	if len(v.Categories) < 2 {
		return
	}
	for _, c := range v.Categories {
		v.Tiles = append(v.Tiles, shopTile{Name: c, Icon: shopIcon(c, "")})
	}
}
