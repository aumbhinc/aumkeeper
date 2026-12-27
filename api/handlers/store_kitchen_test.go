package handlers

import (
	"bytes"
	"strings"
	"testing"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
)

func kitchenView() storefrontView {
	v := storefrontView{
		Store: repository.Storefront{Slug: "fuel-stop", DisplayName: "Fuel Stop", PickupAddress: "1 Main St\nAnytown", HasLogo: true, HasBanner: true,
			Description: "First sentence. Second one! We also offer delivery to your door."},
		Products: []repository.PublicProduct{
			{ID: 1, Name: "Cola", Category: "Drinks", PriceCents: 199, Pickup: true, InStock: true},
			{ID: 2, Name: "Family Box", Category: "Family Meals", PriceCents: 2999, Pickup: true, InStock: true, PhotoVersion: 7},
			{ID: 3, Name: "Mystery", Category: "Hidden one", PriceCents: 100, Pickup: true},
		},
		Categories: []string{"Drinks", "Family Meals"}, Ordering: true, PhotoBase: "/p/", BrandBase: "/b/",
		Pickup: pickupState{Open: true, Hours: []string{"Monday: 5:00 AM – 8:00 PM", "Tuesday: 5:00 AM – 8:00 PM", "Wednesday: 5:00 AM – 8:00 PM",
			"Thursday: 5:00 AM – 8:00 PM", "Friday: 5:00 AM – 8:00 PM", "Saturday: 5:00 AM – 8:00 PM", "Sunday: 5:00 AM – 8:00 PM"}},
		CartCount: 2, CartCents: 398,
	}
	v.applyTheme(domain.StoreTheme{Layout: "kitchen", OpenAllDay: true, Featured: "Family Meals"})
	return v
}

func renderStore(t *testing.T, v storefrontView) string {
	t.Helper()
	var b bytes.Buffer
	if err := commercePages.ExecuteTemplate(&b, "storefront.html", v); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

// Food comes before the store's details, in the owner's order, and each
// product can be ordered once (#1409).
func TestKitchenLayoutPutsFoodFirst(t *testing.T) {
	page := renderStore(t, kitchenView())
	head, page, _ := strings.Cut(page, "<main")
	if !strings.Contains(head, `name="description" content="First sentence. Second one!"`) {
		t.Error("search description is not the short text")
	}
	last := -1
	for _, want := range []string{`/b/logo`, "Store open 24 hours", "5:00 AM – 8:00 PM daily", "data-aum-open", `/b/banner`, `aria-label="Categories"`,
		">Family Meals <span", `/p/2?v=7`, `name="qty_2"`, `name="qty_1"`, ">More</h3>", "Sold out", "View cart · 2 items · $3.98", "How pickup works", "Pickup details", "First sentence. Second one!"} {
		i := strings.Index(page, want)
		if i < 0 {
			t.Fatalf("page lacks %q", want)
		}
		if i < last {
			t.Errorf("%q is out of order", want)
		}
		last = i
	}
	for _, once := range []string{`name="qty_1"`, `name="qty_2"`, `id="add-to-cart"`, "data-aum-open", `data-launcher="page"`} {
		if n := strings.Count(page, once); n != 1 {
			t.Errorf("%q appears %d times, want 1", once, n)
		}
	}
	if strings.Contains(head+page, "delivery") {
		t.Error("the long description's delivery promise is on the page")
	}
	if strings.Contains(page, `name="qty_3"`) {
		t.Error("a sold-out product can be ordered")
	}
}

// A store that has not chosen the layout keeps its page, floating Aum
// button included. It shares the drawings for products without a photo
// (#1729), and nothing else of the kitchen's.
func TestStandardLayoutUnchangedByKitchen(t *testing.T) {
	v := kitchenView()
	v.applyTheme(domain.StoreTheme{})
	page := renderStore(t, v)
	for _, no := range []string{"kitchen-", "data-launcher", "data-aum-open", "open 24 hours"} {
		if strings.Contains(page, no) {
			t.Errorf("standard page contains %q", no)
		}
	}
}

func TestKitchenPreviewAndEmptyStoreOrderNothing(t *testing.T) {
	v := kitchenView()
	v.Preview, v.Draft = true, true
	page := renderStore(t, v)
	if strings.Contains(page, `method="post"`) || strings.Contains(page, `href="/shop/`) {
		t.Error("the owner's preview links into the live store or can post an order")
	}
	v = kitchenView()
	v.Products, v.Categories, v.CartCount = nil, nil, 0
	if page = renderStore(t, v); !strings.Contains(page, "The menu is coming soon.") || strings.Contains(page, "kitchen-bar") {
		t.Error("an empty store needs a plain message and no cart bar")
	}
}

func TestKitchenHoursOnlyWhenEveryDayMatches(t *testing.T) {
	v := kitchenView()
	v.Pickup.Hours[6] = "Sunday: 9:00 AM – 5:00 PM"
	if h := v.KitchenHours(); h != "" {
		t.Errorf("hours = %q for days that differ", h)
	}
	if !strings.Contains(renderStore(t, v), "<li>Sunday: 9:00 AM – 5:00 PM</li>") {
		t.Error("days that differ must be listed")
	}
}

func TestStudioFormReadsKitchenLayout(t *testing.T) {
	form := map[string][]string{"section-products": {"1"}, "layout": {"kitchen"}, "about": {"Hot food.\nCold drinks."}, "open_all_day": {"1"}, "featured": {"Sides"}}
	th, ok := studioThemeFromForm(form)
	if !ok || th.Layout != "kitchen" || th.About != "Hot food. Cold drinks." || !th.OpenAllDay || th.Featured != "Sides" {
		t.Fatalf("theme = %+v, %v", th, ok)
	}
	for _, bad := range []map[string][]string{{"layout": {"<b>"}}, {"about": {strings.Repeat("a", 201)}}} {
		bad["section-products"] = []string{"1"}
		if _, ok := studioThemeFromForm(bad); ok {
			t.Errorf("accepted %v", bad)
		}
	}
}

func TestFoodIcon(t *testing.T) {
	for name, want := range map[string]string{"Hand-Breaded Chicken, 1 piece": "chicken", "Chicken Sandwich": "sandwich", "Red Beans and Rice": "sauce",
		"Fries": "fries", "Iced Tea": "drink", "Motor oil": "bag", "Hot Wings": "chicken", "Bacon cheeseburger": "sandwich", "Add-ons": "sauce",
		"Steak": "bag", "Tire sidewall": "bag", "Watermelon": "bag"} {
		if got := foodIcon(name); got != want {
			t.Errorf("foodIcon(%q) = %q, want %q", name, got, want)
		}
	}
}

func TestFirstSentences(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"One. Two! Three?", "One. Two!"},
		{"No full stop", "No full stop"},
		{"Short. " + strings.Repeat("long ", 60) + "end.", "Short."},
		{strings.Repeat("long ", 60), ""},
		{"", ""},
		{"We are on St. Mark Road. Come in. Eat.", "We are on St. Mark Road. Come in."},
		{"Run by J. Smith and Dr. Lee. Open 5 a.m. to 8 p.m. Friday (Sat. Too). Hot food!", "Run by J. Smith and Dr. Lee. Open 5 a.m. to 8 p.m. Friday (Sat. Too)."},
		{"On U.S. Highway 11. Hot food. Cold drinks.", "On U.S. Highway 11. Hot food."},
	} {
		if got := domain.FirstSentences(c.in, 2, 200); got != c.want {
			t.Errorf("FirstSentences(%.20q) = %q, want %q", c.in, got, c.want)
		}
	}
}

// "Kitchen closed" is only for outside the kitchen's hours, and a closure
// day never says the store is open (#1412 review).
func TestKitchenStatusSaysWhyOrdersAreOff(t *testing.T) {
	for reason, want := range map[string]string{
		domain.PickupReasonClosed: "Kitchen closed now", domain.PickupReasonPaused: "Pickup orders are paused",
		domain.PickupReasonClosure: "No pickup orders today", domain.PickupReasonCutoff: "Pickup orders have ended for now",
	} {
		v := kitchenView()
		v.Pickup.Open, v.Pickup.Reason, v.Pickup.Notice = false, reason, "Why."
		page := renderStore(t, v)
		if !strings.Contains(page, "<strong>"+want+"</strong>") {
			t.Errorf("%s: page lacks %q", reason, want)
		}
		if reason != domain.PickupReasonClosed && strings.Contains(page, "Kitchen closed") {
			t.Errorf("%s: says the kitchen is closed", reason)
		}
		if open := strings.Contains(page, "open 24 hours"); open != (reason != domain.PickupReasonClosure) {
			t.Errorf("%s: open 24 hours shown = %v", reason, open)
		}
	}
}

func TestKitchenHoursAllDay(t *testing.T) {
	v := kitchenView()
	for i, l := range v.Pickup.Hours {
		day, _, _ := strings.Cut(l, ": ")
		v.Pickup.Hours[i] = day + ": all day"
	}
	if h := v.KitchenHours(); h != "all day, every day" {
		t.Errorf("hours = %q", h)
	}
}

// With more than one page of products, a category link opens the whole
// category instead of jumping to the part of it on this page.
func TestKitchenChipsOpenWholeCategoryWhenPartial(t *testing.T) {
	v := kitchenView()
	if c := v.KitchenChips(); c[0].Href != "#food-b" {
		t.Errorf("one page: chip goes to %q", c[0].Href)
	}
	v.Partial = true
	if c := v.KitchenChips(); c[0].Href != "/shop/fuel-stop?category=Drinks" || c[1].Href != "/shop/fuel-stop?category=Family+Meals" {
		t.Errorf("many pages: chips = %+v", c)
	}
}

// Featured products after the first 100 come forward, the page stays at the
// 100 items one cart form may hold, and the next page skips nothing.
func TestWithFeatured(t *testing.T) {
	list := func(from, to int) (ps []repository.PublicProduct) {
		for id := from; id <= to; id++ {
			ps = append(ps, repository.PublicProduct{ID: id})
		}
		return ps
	}
	page := list(1, 100)
	for _, c := range []struct {
		name         string
		featured     []repository.PublicProduct
		n, next, end int
	}{
		{"none", nil, 100, 100, 100},
		{"all on the page", list(5, 9), 100, 100, 100},
		{"after the page", list(201, 203), 100, 97, 203},
		{"some on the page", list(99, 102), 100, 96, 102},
		{"more than the row takes", list(201, 260), 100, 80, 220},
	} {
		got, next := withFeatured(page, c.featured)
		if len(got) > c.n || next != c.next || got[len(got)-1].ID != c.end {
			t.Errorf("%s: %d products to ID %d, next %d", c.name, len(got), got[len(got)-1].ID, next)
		}
		seen := map[int]bool{}
		for _, p := range got {
			if seen[p.ID] {
				t.Errorf("%s: product %d twice", c.name, p.ID)
			}
			seen[p.ID] = true
		}
		for id := 1; id <= next; id++ {
			if !seen[id] {
				t.Errorf("%s: product %d is on no page", c.name, id)
			}
		}
	}
}

// Without script the button that adds to the cart must be there: only the
// script hides it.
func TestKitchenOrdersWithoutScript(t *testing.T) {
	page := renderStore(t, kitchenView())
	i := strings.Index(page, `id="add-to-cart"`)
	if i < 0 {
		t.Fatal("no add to cart button")
	}
	bar := page[strings.LastIndex(page[:i], `class="kitchen-bar"`):i]
	if strings.Contains(bar, "hidden") {
		t.Error("the add to cart button is sent hidden")
	}
	if !strings.Contains(page, `method="post" action="/shop/fuel-stop/cart"`) {
		t.Error("the products are not in the cart form")
	}
}

func TestKitchenBannerMatchesWhatTheStoreTakes(t *testing.T) {
	v := kitchenView()
	v.Ordering, v.Asking = false, true
	if page := renderStore(t, v); strings.Contains(page, "Order ahead") || !strings.Contains(page, "Online ordering is paused") {
		t.Error("a paused store offers ordering ahead")
	}
	for i := range v.Products {
		v.Products[i].Pickup, v.Products[i].Inquiry = false, true
	}
	for _, v.Ordering = range []bool{false, true} {
		page := renderStore(t, v)
		if !strings.Contains(page, "See something you like? Ask us") || strings.Contains(page, "Order ahead") ||
			strings.Contains(page, "ordering is paused") || strings.Contains(page, "How pickup works") {
			t.Errorf("ordering %v: a quote-only store needs the ask text only", v.Ordering)
		}
	}
}

// A category really named "More" keeps its own link, and isn't mixed up
// with the products left without a category.
func TestKitchenCategoryNamedMore(t *testing.T) {
	v := kitchenView()
	v.Categories = append(v.Categories, "More")
	v.Products = append(v.Products, repository.PublicProduct{ID: 4, Name: "Ice", Category: "More", PriceCents: 100, Pickup: true, InStock: true})
	v.Theme.Featured = "More"
	groups, chips := v.KitchenGroups(), v.KitchenChips()
	if !groups[0].Featured || groups[len(groups)-1].Featured || chips[2].Href != "#"+groups[0].ID {
		t.Errorf("groups = %+v, chips = %+v", groups, chips)
	}
}

func TestFeaturedCategoryCannotBeHidden(t *testing.T) {
	th := domain.StoreTheme{Layout: "kitchen", Featured: "Sides", Categories: domain.CategoryChoice([]string{"Drinks"}, []string{"Sides"})}
	if th.Validate() == nil {
		t.Error("accepted a featured category that is hidden")
	}
	th.Featured = "Drinks"
	if err := th.Validate(); err != nil {
		t.Error(err)
	}
}
