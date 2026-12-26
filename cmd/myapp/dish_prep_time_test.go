package main

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"aumkeeper/db"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
)

// Dishes, part 3 (#1555). The owner sets a dish's usual preparation time on
// its page; accepting an online pickup order then offers the longest one
// among its items as the ready time, says where it came from, and takes
// whatever the person types instead. An order of products with no time is
// offered the same 20 minutes as before. Members can't set it, and nobody
// can set another business's.
func TestDishPrepTimeSuggestsReadyTime(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_dish_prep_time")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	owner := newAccount(t, ctx, pool, "prep-owner@example.test")
	neighbor := newAccount(t, ctx, pool, "prep-neighbor@example.test")
	ws := owner.Workspace.ID
	if _, err := pool.Exec(ctx, `UPDATE workspaces SET sales_tax_rate = 0 WHERE id = $1`, ws); err != nil {
		t.Fatal(err)
	}
	products := repository.NewProductRepository(repository.New(pool))
	create := func(a domain.Account, name string) int {
		t.Helper()
		p, err := products.Create(ctx, domain.Product{WorkspaceID: a.Workspace.ID, Name: name, SKU: strings.ToUpper(name), Price: 5, StockQuantity: 50, Status: "active"}, a.User)
		if err != nil {
			t.Fatal(err)
		}
		if err := repository.SaveOnlinePublishing(ctx, pool, a.Workspace.ID, p.ID, repository.OnlinePublishing{Published: true, Pickup: true, PriceCents: 500}); err != nil {
			t.Fatal(err)
		}
		return p.ID
	}
	if err := repository.SaveStorefront(ctx, pool, ws, repository.Storefront{WorkspaceID: ws, Slug: "prep-diner", DisplayName: "Prep Diner", PickupAddress: "1 Main St", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	curry, tea, theirs := create(owner, "Curry"), create(owner, "Tea"), create(neighbor, "Pie")

	accounts := repository.NewAccountRepository(repository.New(pool))
	token := strings.Repeat("p", 43)
	if err := accounts.CreateSession(ctx, owner.User.ID, scheduleTokenHash(token), time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	app := secureHandler(buildRoutesWithMailer(render.NewRenderer(loadTemplates(t), false), pool, &sentMail{}), false)
	office := &browser{t: t, app: app, cookies: map[string]string{"aumkeeper_session": token}}
	path := "/products/" + strconv.Itoa(curry)

	if page := office.page(path); !strings.Contains(page, `id="prep"`) || !strings.Contains(page, `name="prepMinutes"`) {
		t.Fatal("the product page should offer a usual preparation time")
	}
	for _, bad := range []string{"0", "1441", "12.5", "soon"} {
		rec := office.do(http.MethodPost, path+"/prep", url.Values{"prepMinutes": {bad}})
		if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "Enter whole minutes from 1 to 1440") ||
			!strings.Contains(rec.Body.String(), `value="`+bad+`"`) {
			t.Errorf("%q: status %d", bad, rec.Code)
		}
	}
	if m, _ := repository.ProductPrepMinutes(ctx, pool, ws, curry); m != nil {
		t.Fatalf("a refused time was saved: %d", *m)
	}
	if rec := office.do(http.MethodPost, path+"/prep", url.Values{"prepMinutes": {" 25 "}}); rec.Code != http.StatusSeeOther {
		t.Fatalf("set 25: status %d %s", rec.Code, rec.Body)
	}
	page := office.page(path + "?msg=prep")
	for _, want := range []string{"Usual preparation time saved.", `value="25"`, "Usually takes 25 minutes.", "Usual preparation time set to 25 minutes"} {
		if !strings.Contains(page, want) {
			t.Errorf("the product page lacks %q", want)
		}
	}

	// A member can't change it; another business's product is not found.
	clerk := addMember(t, ctx, pool, accounts, app, ws, "prep-clerk@example.test", domain.RoleMember, "q")
	if rec := clerk.do(http.MethodPost, path+"/prep", url.Values{"prepMinutes": {"5"}}); rec.Code != http.StatusForbidden {
		t.Errorf("member: status %d", rec.Code)
	}
	if rec := office.do(http.MethodPost, "/products/"+strconv.Itoa(theirs)+"/prep", url.Values{"prepMinutes": {"5"}}); rec.Code != http.StatusNotFound {
		t.Errorf("another business: status %d", rec.Code)
	}
	if m, _ := repository.ProductPrepMinutes(ctx, pool, neighbor.Workspace.ID, theirs); m != nil {
		t.Errorf("the neighbor's product got %d", *m)
	}
	if m, _ := repository.ProductPrepMinutes(ctx, pool, ws, curry); m == nil || *m != 25 {
		t.Errorf("curry after the member and the neighbor tried: %v", m)
	}

	n := 0
	place := func(ids ...int) int {
		t.Helper()
		n++
		var items []domain.OrderItem
		var prices []int64
		for _, id := range ids {
			items, prices = append(items, domain.OrderItem{ProductID: id, Quantity: 1}), append(prices, 500)
		}
		o, err := repository.CreateGuestPickup(ctx, pool, repository.GuestPickup{
			WorkspaceID: ws, Slug: "prep-diner", Name: "Ana Lee", Email: fmt.Sprintf("ana%d@example.test", n), Phone: "555-0100",
			Token: fmt.Sprintf("dish-prep-time-order-token-%03d-xxxxxxxxxx", n), ExpectedCents: int64(500 * len(ids)), UnitPrices: prices, Items: items,
		})
		if err != nil {
			t.Fatal(err)
		}
		return o.ID
	}
	withCurry, teaOnly := place(tea, curry), place(tea)

	// The queue offers each order its own ready time.
	queue := office.page("/orders/pickups")
	form := func(order int) string {
		t.Helper()
		start := strings.Index(queue, fmt.Sprintf(`<li id="pickup-%d">`, order))
		if start < 0 {
			t.Fatalf("order %d is not in the queue", order)
		}
		rest := queue[start:]
		if end := strings.Index(rest[1:], `<li id="pickup-`); end >= 0 {
			rest = rest[:end+1]
		}
		return rest
	}
	if f := form(withCurry); !strings.Contains(f, `name="estimate" min="1" max="1440" value="25"`) ||
		!strings.Contains(f, "Suggested from Curry, which usually takes 25 minutes. Change it if needed.") {
		t.Errorf("curry and tea should be offered 25 minutes from the curry:\n%s", f)
	}
	if f := form(teaOnly); !strings.Contains(f, `name="estimate" min="1" max="1440" value="20"`) || strings.Contains(f, "Suggested from") {
		t.Errorf("tea alone should be offered the usual 20 minutes, with no suggestion:\n%s", f)
	}

	// Whoever accepts it can change the suggestion.
	rec := office.do(http.MethodPost, "/orders/pickups/"+strconv.Itoa(withCurry), url.Values{
		"action": {"accept"}, "estimate": {"40"}, "version": {"0"}, "event": {"dish-prep-accept-0001"},
	})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("accept: status %d %s", rec.Code, rec.Body)
	}
	var at time.Time
	if err := pool.QueryRow(ctx, `SELECT estimate_at FROM pickup_workflows WHERE order_id = $1`, withCurry).Scan(&at); err != nil {
		t.Fatal(err)
	}
	if d := time.Until(at); d < 39*time.Minute || d > 41*time.Minute {
		t.Errorf("ready in %v, want the 40 minutes typed", d)
	}

	// Clearing the time leaves no suggestion.
	if rec := office.do(http.MethodPost, path+"/prep", url.Values{"prepMinutes": {""}}); rec.Code != http.StatusSeeOther {
		t.Fatalf("clear: status %d", rec.Code)
	}
	if m, _ := repository.ProductPrepMinutes(ctx, pool, ws, curry); m != nil {
		t.Errorf("still %d", *m)
	}
	if !strings.Contains(office.page(path), "Usual preparation time removed") {
		t.Error("the history lacks the removal")
	}
	again := place(curry)
	queue = office.page("/orders/pickups")
	if f := form(again); !strings.Contains(f, `value="20"`) || strings.Contains(f, "Suggested from") {
		t.Errorf("after clearing, curry should be offered the usual 20 minutes:\n%s", f)
	}
}
