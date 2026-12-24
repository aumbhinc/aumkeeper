package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"

	"aumkeeper/api/handlers"
	"aumkeeper/db"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
)

// Publishing everything holds back a category where many products look
// like tobacco, vapor or alcohol (#1639). The look goes by names: in a
// category it doesn't recognise it misses the brands it doesn't know, and
// they sit beside the ones it does. The owner publishes that category by
// name, after a page that says so and a tick that they looked.
func TestPublishAllHoldsBackMixedCategories(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_publish_held")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	owner := newAccount(t, ctx, pool, "held-owner@example.test")
	owner.Role = domain.RoleOwner
	other := newAccount(t, ctx, pool, "held-other@example.test")
	other.Role = domain.RoleOwner
	products := repository.NewProductRepository(repository.New(pool))
	add := func(a domain.Account, category string, names ...string) {
		t.Helper()
		for _, name := range names {
			if _, err := products.Create(ctx, domain.Product{WorkspaceID: a.Workspace.ID, Name: name, SKU: name, Category: category, Price: 5, StockQuantity: 3, Status: "active"}, a.User); err != nil {
				t.Fatal(err)
			}
		}
	}
	// "TOB" means nothing to the look. It knows three of these brands and
	// misses the last two.
	add(owner, "TOB", "Marlboro Gold Box", "Newport Menthol Box", "Camel Blue", "Pyramid Red 100", "Doral Gold 100")
	for name, want := range map[string]bool{"Marlboro Gold Box": true, "Newport Menthol Box": true, "Camel Blue": true, "Pyramid Red 100": false, "Doral Gold 100": false} {
		if got := domain.LooksAgeRestricted(name, "TOB", "") != ""; got != want {
			t.Fatalf("the look for %q is %v, and this test needs %v", name, got, want)
		}
	}
	// One look-alike among four snacks holds nothing back.
	add(owner, "Snacks", "Potato chips", "Trail mix", "Pretzels", "Marlboro Red")
	add(owner, "", "Motor oil")
	// Another business's shelf never counts toward ours.
	add(other, "Snacks", "Marlboro Silver", "Marlboro Black", "Marlboro Menthol")

	const list = "/online-store/products"
	do := func(method, path string, form url.Values) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(form.Encode()))
		if method == http.MethodPost {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			req.Header.Set("Sec-Fetch-Site", "same-origin")
		}
		rec := httptest.NewRecorder()
		asAccount(owner, handlers.NewPublishingHandler(pool)).ServeHTTP(rec, req)
		return rec
	}
	has := func(what, body string, wants ...string) {
		t.Helper()
		for _, w := range wants {
			if !strings.Contains(body, w) {
				t.Errorf("%s: missing %q", what, w)
			}
		}
	}
	online := func() string {
		t.Helper()
		var names string
		if err := pool.QueryRow(ctx, `SELECT COALESCE(string_agg(name, ',' ORDER BY id), '') FROM products WHERE online_published`).Scan(&names); err != nil {
			t.Fatal(err)
		}
		return names
	}

	has("list", do(http.MethodGet, list, nil).Body.String(),
		"<strong>0</strong> online", "<strong>4</strong> ready to publish", "<strong>4</strong> left out: may need an age limit",
		"<strong>2</strong> left out: in a category where many products have an age limit or look like tobacco, vapor or alcohol (TOB).",
		`<option value="Snacks">Snacks (3)</option>`, `<option value="TOB">TOB (2), look through it first</option>`)
	confirmAll := do(http.MethodGet, list+"?confirm=all", nil).Body.String()
	has("confirm all", confirmAll,
		"Publish 4 products?", "Yes, publish 4", "None of the 4 needs an age limit.", "<strong>2</strong> left out: in a category where many products have an age limit or look like")

	// The review of what isn't online lists the two with a box that isn't
	// ticked in advance, so "Sell the chosen ones" doesn't carry them past
	// the hold. The four ordinary ones start ticked, as before.
	waiting := do(http.MethodGet, list+"?show=waiting", nil).Body.String()
	if boxes, ticked := strings.Count(waiting, `name="pick"`), strings.Count(waiting, `form="publish-picked" checked>`); boxes != 6 || ticked != 4 {
		t.Fatalf("review: %d boxes, %d ticked in advance; want 6 and 4", boxes, ticked)
	}
	has("review", waiting, "Not ticked: many products in its category have an age limit or look like tobacco, vapor or alcohol.")

	// Everything: the two unknown brands stay out with their category.
	rec := do(http.MethodPost, list, url.Values{"action": {"all"}, "confirm": {"yes"}, "seen": {seenOn(t, confirmAll)}, "checked": {"yes"}})
	if loc := rec.Header().Get("Location"); rec.Code != http.StatusSeeOther || loc != list+"?added=4&left=1" || online() != "Potato chips,Trail mix,Pretzels,Motor oil" {
		t.Fatalf("publish all: %d %q, online %q", rec.Code, loc, online())
	}
	// The category is still offered by name, alone, and its page says why
	// to look first.
	page := do(http.MethodGet, list, nil).Body.String()
	has("after publishing all", page, "<strong>4</strong> online", "<strong>0</strong> ready to publish", "Publish one category", `<option value="TOB">TOB (2), look through it first</option>`)
	if strings.Contains(page, "Publish all eligible products") {
		t.Error("only a held category is left, but the button for everything is still there")
	}
	held := do(http.MethodGet, list+"?confirm=category&category=TOB", nil).Body.String()
	has("confirm the held category", held,
		"Publish 2 products?", "Category: TOB", "3 products in this category have an age limit or look like tobacco, vapor or alcohol.",
		"may be the same kind of thing under a name we don't know", "None of the 2 needs an age limit.", "<strong>4</strong> left out: may need an age limit")
	if strings.Contains(held, "left out: in a category") {
		t.Error("the page lists the products it is about to publish as left out")
	}
	rec = do(http.MethodPost, list, url.Values{"action": {"category"}, "category": {"TOB"}, "confirm": {"yes"}, "seen": {seenOn(t, held)}})
	if loc := rec.Header().Get("Location"); rec.Code != http.StatusSeeOther || loc != list+"?category=TOB&confirm=category&tick=1#age-check" || online() != "Potato chips,Trail mix,Pretzels,Motor oil" {
		t.Fatalf("held category without the tick: %d %q, online %q", rec.Code, loc, online())
	}
	// By name and with the tick it is the owner's decision. The three the
	// look knows still stay out.
	rec = do(http.MethodPost, list, url.Values{"action": {"category"}, "category": {"TOB"}, "confirm": {"yes"}, "seen": {seenOn(t, held)}, "checked": {"yes"}})
	if loc := rec.Header().Get("Location"); rec.Code != http.StatusSeeOther || loc != list+"?added=2&left=1" || online() != "Pyramid Red 100,Doral Gold 100,Potato chips,Trail mix,Pretzels,Motor oil" {
		t.Fatalf("publish the held category by name: %d %q, online %q", rec.Code, loc, online())
	}
	has("at the end", do(http.MethodGet, list, nil).Body.String(), "<strong>6</strong> online", "<strong>0</strong> ready to publish", "<strong>4</strong> left out: may need an age limit")

	// The products that hold a category back may all be online already
	// (the owner said anyone can buy them), with no age limit anywhere. No
	// look-alike is then left to count, and the tick is still asked for
	// what remains in that category.
	if _, err := pool.Exec(ctx, `UPDATE products SET online_published=TRUE, online_pickup=TRUE, online_price=price
		WHERE workspace_id=$1 AND name IN ('Marlboro Gold Box','Newport Menthol Box','Camel Blue','Marlboro Red')`, owner.Workspace.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE products SET online_published=FALSE, online_pickup=FALSE WHERE workspace_id=$1 AND name='Doral Gold 100'`, owner.Workspace.ID); err != nil {
		t.Fatal(err)
	}
	page = do(http.MethodGet, list, nil).Body.String()
	has("held by products already online", page, "<strong>9</strong> online", "<strong>1</strong> left out: in a category where many products have an age limit or look like")
	if strings.Contains(page, "may need an age limit") {
		t.Fatal("a look-alike is still counted, so this doesn't test the held category alone")
	}
	last := do(http.MethodGet, list+"?confirm=category&category=TOB", nil).Body.String()
	has("its confirmation", last, "Publish 1 product?", "3 products in this category have an age limit or look like tobacco, vapor or alcohol.", "I've looked. It doesn't need an age limit.")
	rec = do(http.MethodPost, list, url.Values{"action": {"category"}, "category": {"TOB"}, "confirm": {"yes"}, "seen": {seenOn(t, last)}})
	if loc := rec.Header().Get("Location"); rec.Code != http.StatusSeeOther || loc != list+"?category=TOB&confirm=category&tick=1#age-check" {
		t.Fatalf("a held category whose look-alikes are all online, without the tick: %d %q", rec.Code, loc)
	}
}
