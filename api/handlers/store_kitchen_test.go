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
	for _, want := range []string{`/b/logo`, "Store open 24 hours", "5:00 AM – 8:00 PM daily", `/b/banner`, `aria-label="Categories"`,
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
// button included.
func TestStandardLayoutUnchangedByKitchen(t *testing.T) {
	v := kitchenView()
	v.applyTheme(domain.StoreTheme{})
	page := renderStore(t, v)
	for _, no := range []string{"kitchen-", "food-icon", "data-launcher", "data-aum-open", "open 24 hours"} {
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
		"Fries": "fries", "Iced Tea": "drink", "Motor oil": "bag"} {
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
	} {
		if got := domain.FirstSentences(c.in, 2, 200); got != c.want {
			t.Errorf("FirstSentences(%.20q) = %q, want %q", c.in, got, c.want)
		}
	}
}
