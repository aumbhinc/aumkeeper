package handlers

import (
	"net/url"
	"slices"
	"strings"
	"unicode"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
)

// The "Gas station and kitchen" store layout (#1409): pictures, food
// categories and products first, the store's details after them. It only
// arranges what the standard page already has; the cart, hours and order
// rules are the same.

// kitchenGroup is one category's products on the page. ID is its anchor;
// Category is "" for the group of products without a listed category.
type kitchenGroup struct {
	ID, Name, Category, Icon string
	Featured                 bool
	Products                 []repository.PublicProduct
}

// kitchenChip is one category link. Href is "" in the owner's preview when
// the category isn't on this page.
type kitchenChip struct{ Name, Icon, Href string }

// Kitchen reports whether the page uses the kitchen layout.
func (v storefrontView) Kitchen() bool { return v.Theme.Layout == "kitchen" }

// KitchenGroups splits the listed products by category: the featured one
// first, then the owner's category order, then any others as they come.
// A category the owner left out of the list keeps its products, under
// "More", because hiding a category never hides a product (#927).
func (v storefrontView) KitchenGroups() []kitchenGroup {
	if v.Filtered {
		return nil
	}
	byName := map[string][]repository.PublicProduct{}
	for _, p := range v.Products {
		name := p.Category
		if !slices.Contains(v.Categories, name) {
			name = ""
		}
		byName[name] = append(byName[name], p)
	}
	order := make([]string, 0, len(v.Categories)+2)
	if v.Theme.Featured != "" {
		order = append(order, v.Theme.Featured)
	}
	for _, c := range v.Categories {
		if c != v.Theme.Featured {
			order = append(order, c)
		}
	}
	order = append(order, "")
	var out []kitchenGroup
	for _, name := range order {
		ps := byName[name]
		if len(ps) == 0 {
			continue
		}
		g := kitchenGroup{ID: "food-" + string(rune('a'+len(out)%26)) + strings.Repeat("x", len(out)/26), Name: name, Category: name, Icon: foodIcon(name),
			Featured: name != "" && name == v.Theme.Featured, Products: ps}
		if name == "" {
			g.Name = "More"
			if len(out) == 0 {
				g.Name = "Menu"
			}
		}
		out = append(out, g)
	}
	return out
}

// KitchenChips are the category links under the banner: a jump on this page
// when all of the category is on it, otherwise the category filter.
func (v storefrontView) KitchenChips() []kitchenChip {
	if len(v.Categories) < 2 {
		return nil
	}
	at := map[string]string{}
	if !v.Partial || v.Preview {
		for _, g := range v.KitchenGroups() {
			at[g.Category] = "#" + g.ID
		}
	}
	out := make([]kitchenChip, 0, len(v.Categories))
	for _, c := range v.Categories {
		chip := kitchenChip{Name: c, Icon: foodIcon(c), Href: at[c]}
		if chip.Href == "" && !v.Preview {
			chip.Href = "/shop/" + v.Store.Slug + "?" + categoryQuery(c)
		}
		out = append(out, chip)
	}
	return out
}

// kitchenFeaturedMax is how many featured products are brought forward to a
// store's first page; the category link has them all.
const kitchenFeaturedMax = 20

// withFeatured brings the featured category's first products onto a full
// first page they come after. They take the place of the page's last
// products, because the cart takes at most 100 items from one form. It
// returns the products and the ID the next page starts after, so whatever
// made room is listed there.
func withFeatured(page, featured []repository.PublicProduct) ([]repository.PublicProduct, int) {
	last := page[len(page)-1].ID
	featured = featured[:min(len(featured), kitchenFeaturedMax)]
	if len(featured) == 0 || featured[len(featured)-1].ID <= last {
		return page, last
	}
	out := slices.Clone(page[:len(page)-len(featured)])
	last = out[len(out)-1].ID
	for _, p := range featured {
		if p.ID > last {
			out = append(out, p)
		}
	}
	return out, last
}

// AskOnly reports whether customers can ask about the listed items but
// order none of them.
func (v storefrontView) AskOnly() bool {
	return v.Asking && !(v.Ordering && v.CartItems()) &&
		slices.ContainsFunc(v.Products, func(p repository.PublicProduct) bool { return p.Inquiry })
}

// KitchenAbout is the short text at the foot of the page: the owner's, or
// the first two sentences of the store description when they are short.
func (v storefrontView) KitchenAbout() string {
	if v.Theme.About != "" {
		return v.Theme.About
	}
	return domain.FirstSentences(v.Store.Description, 2, domain.MaxStoreAboutRunes)
}

// foodIcon picks a drawing for a category or product without a photo, by
// the whole words in its name, one or many ("wing", "wings"). "bag" is the
// plain default.
func foodIcon(name string) string {
	n := " " + strings.Join(strings.FieldsFunc(strings.ToLower(name), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	}), " ") + " "
	for _, k := range foodIcons {
		for _, w := range k.words {
			if strings.Contains(n, " "+w+" ") || strings.Contains(n, " "+w+"s ") || strings.Contains(n, " "+w+"es ") {
				return k.icon
			}
		}
	}
	return "bag"
}

// Checked in order, so "chicken sandwich" is a sandwich. The picture is
// decoration for an item without a photo, never a claim about it. "sauce" is
// a bowl.
var foodIcons = []struct {
	icon  string
	words []string
}{
	{"sandwich", []string{"sandwich", "burger", "hamburger", "cheeseburger", "wrap", "biscuit", "breakfast"}},
	{"family", []string{"family", "combo", "bundle"}},
	{"nugget", []string{"nugget", "shrimp", "tender"}},
	{"sauce", []string{"sauce", "add on", "dip", "mash", "mashed", "gravy", "mac", "rice", "jambalaya", "beans", "slaw", "soup"}},
	{"fries", []string{"fries", "side", "wedge", "potato"}},
	{"chicken", []string{"chicken", "wing", "a la carte", "kitchen", "hot food"}},
	{"drink", []string{"drink", "soda", "water", "tea", "juice", "coffee", "beverage", "energy"}},
	{"snack", []string{"snack", "chip", "candy", "candies", "cookie", "ice cream"}},
}

func categoryQuery(c string) string { return url.Values{"category": {c}}.Encode() }

// KitchenStatus says whether the kitchen takes orders now. "Closed" is only
// for outside its hours: a pause, a closure day or the last order time says
// nothing about the kitchen itself, and the notice below it explains.
func (v storefrontView) KitchenStatus() string {
	switch {
	case v.Pickup.Open:
		return "Kitchen open now"
	case v.Pickup.Reason == domain.PickupReasonClosed:
		return "Kitchen closed now"
	case v.Pickup.Reason == domain.PickupReasonClosure:
		return "No pickup orders today"
	case v.Pickup.Reason == domain.PickupReasonPaused:
		return "Pickup orders are paused"
	default:
		return "Pickup orders have ended for now"
	}
}

// KitchenHours is one line for hours that are the same every day
// ("5:00 AM – 8:00 PM daily"), or "" when they differ or none are set;
// the full list is on the page either way.
func (v storefrontView) KitchenHours() string {
	if len(v.Pickup.Hours) != 7 {
		return ""
	}
	same := ""
	for i, l := range v.Pickup.Hours {
		_, h, _ := strings.Cut(l, ": ")
		if i > 0 && h != same {
			return ""
		}
		same = h
	}
	if same == "all day" {
		return "all day, every day"
	}
	return same + " daily"
}

// kitchenCard is what the kitchen_card template renders.
type kitchenCard struct {
	Page    storefrontView
	Product repository.PublicProduct
}
