package repository

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"testing"
	"time"

	migrations "aumkeeper/db"
	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Choices on a dish (#1555): the server prices what was picked, the line
// keeps each choice's price as sold and is taxed with it, changing the menu
// never changes a past order, and another business's choices can't be
// picked or changed.
func TestDishChoicesOnOrders(t *testing.T) {
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if err := migrations.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	suffix := strconv.FormatInt(time.Now().UnixNano(), 36)
	type shop struct {
		ws    int
		slug  string
		actor domain.User
	}
	open := func(name string) shop {
		t.Helper()
		email := name + "-" + suffix + "@example.test"
		s := shop{ws: newWorkspace(t, ctx, pool, email).ID, slug: name + "-" + suffix}
		if err := pool.QueryRow(ctx, `SELECT id, email FROM users WHERE email = $1`, email).Scan(&s.actor.ID, &s.actor.Email); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `UPDATE workspaces SET sales_tax_rate = 8, prices_include_tax = false WHERE id = $1`, s.ws); err != nil {
			t.Fatal(err)
		}
		if err := SaveStorefront(ctx, pool, s.ws, Storefront{WorkspaceID: s.ws, Slug: s.slug, DisplayName: name, PickupAddress: "1 Main St", Enabled: true}); err != nil {
			t.Fatal(err)
		}
		return s
	}
	product := func(s shop, sku, name string) int {
		t.Helper()
		var id int
		if err := pool.QueryRow(ctx, `INSERT INTO products (workspace_id, sku, name, price, stock_quantity, status, online_published, online_pickup, online_price)
			VALUES ($1, $2, $3, 8, 100, 'active', true, true, 8) RETURNING id`, s.ws, sku, name).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	diner, other := open("choices-diner"), open("choices-other")
	burger, tea := product(diner, "BURGER", "Burger"), product(diner, "TEA", "Tea")
	theirBurger := product(other, "BURGER", "Burger")

	save := func(s shop, productID int, g domain.ChoiceGroup) (domain.ChoiceGroup, error) {
		t.Helper()
		id, err := SaveChoiceGroup(ctx, pool, s.ws, productID, g, s.actor)
		if err != nil {
			return domain.ChoiceGroup{}, err
		}
		groups, err := ProductChoiceGroups(ctx, pool, s.ws, productID)
		if err != nil {
			t.Fatal(err)
		}
		for _, g := range groups {
			if g.ID == id {
				return g, nil
			}
		}
		t.Fatalf("group %d not saved", id)
		return domain.ChoiceGroup{}, nil
	}
	side, err := save(diner, burger, domain.ChoiceGroup{Name: "Which side?", Required: true, Choices: []domain.Choice{{Name: "Fries"}, {Name: "Salad", PriceCents: 50}}})
	if err != nil {
		t.Fatal(err)
	}
	extras, err := save(diner, burger, domain.ChoiceGroup{Name: "Extras", MaxPicks: 2, Choices: []domain.Choice{{Name: "Cheese", PriceCents: 75}, {Name: "Bacon", PriceCents: 150}}})
	if err != nil {
		t.Fatal(err)
	}
	fries, salad, cheese, bacon := side.Choices[0].ID, side.Choices[1].ID, extras.Choices[0].ID, extras.Choices[1].ID
	theirs, err := save(other, theirBurger, domain.ChoiceGroup{Name: "Extras", Choices: []domain.Choice{{Name: "Truffle", PriceCents: 1}}})
	if err != nil {
		t.Fatal(err)
	}

	n := 0
	place := func(unitCents, totalCents, taxCents int64, items ...domain.OrderItem) (domain.Order, error) {
		t.Helper()
		n++
		var prices []int64
		for range items {
			prices = append(prices, unitCents)
		}
		return CreateGuestPickup(ctx, pool, GuestPickup{
			WorkspaceID: diner.ws, Slug: diner.slug, Name: "Ana Lee", Email: fmt.Sprintf("ana%d-%s@example.test", n, suffix), Phone: "555-0100",
			Token: fmt.Sprintf("choices-order-token-%s-%03d", suffix, n), ExpectedCents: totalCents, ExpectedTax: taxCents, UnitPrices: prices, Items: items,
		})
	}

	// Burger 8.00 + salad 0.50 + cheese 0.75 = 9.25, taxed like the burger:
	// 8% of 9.25 is 0.74, so 9.99.
	o, err := place(925, 999, 74, domain.OrderItem{ProductID: burger, Quantity: 1, Choices: []int{cheese, salad}})
	if err != nil {
		t.Fatal(err)
	}
	if it := o.Items[0]; it.Name != "Burger (Salad, Cheese)" || domain.Cents(it.UnitPrice) != 925 || it.Sold.TaxCents != 74 {
		t.Fatalf("the line: %+v", it)
	}
	want := []domain.PickedChoice{{ChoiceID: salad, Group: "Which side?", Name: "Salad", PriceCents: 50}, {ChoiceID: cheese, Group: "Extras", Name: "Cheese", PriceCents: 75}}
	kept := func() []domain.PickedChoice {
		t.Helper()
		got, err := LineChoices(ctx, pool, diner.ws, o.ID)
		if err != nil {
			t.Fatal(err)
		}
		return got[o.Items[0].ID]
	}
	if got := kept(); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("kept %+v, want %+v", got, want)
	}

	// The cart's own price is never taken: a quote without the extras is a
	// changed quote, and nothing is placed.
	if _, err := place(800, 864, 64, domain.OrderItem{ProductID: burger, Quantity: 1, Choices: []int{cheese, salad}}); !errors.Is(err, ErrQuoteChanged) {
		t.Errorf("a quote without the extras: %v", err)
	}

	// Refused: no side online, two sides, a removed choice, another
	// business's choice, choices on a product that has none.
	var missing *domain.ChoiceMissingError
	var many *domain.ChoiceTooManyError
	for name, c := range map[string]struct {
		item domain.OrderItem
		ok   func(error) bool
	}{
		"no side":       {domain.OrderItem{ProductID: burger, Quantity: 1, Choices: []int{cheese}}, func(e error) bool { return errors.As(e, &missing) }},
		"two sides":     {domain.OrderItem{ProductID: burger, Quantity: 1, Choices: []int{fries, salad}}, func(e error) bool { return errors.As(e, &many) }},
		"theirs":        {domain.OrderItem{ProductID: burger, Quantity: 1, Choices: []int{fries, theirs.Choices[0].ID}}, func(e error) bool { return errors.Is(e, domain.ErrChoiceUnknown) }},
		"tea and fries": {domain.OrderItem{ProductID: tea, Quantity: 1, Choices: []int{fries}}, func(e error) bool { return errors.Is(e, domain.ErrChoiceUnknown) }},
	} {
		var ec *ErrChoices
		if _, err := place(800, 864, 64, c.item); !errors.As(err, &ec) || !c.ok(err) {
			t.Errorf("%s: %v", name, err)
		}
	}

	// The owner changes the menu: cheese costs more, salad goes. The order
	// already placed keeps what it was sold with.
	extras.Choices[0].PriceCents = 100
	if _, err := save(diner, burger, extras); err != nil {
		t.Fatal(err)
	}
	side.Choices = side.Choices[:1]
	if _, err := save(diner, burger, side); err != nil {
		t.Fatal(err)
	}
	if got := kept(); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("after the menu changed, kept %+v", got)
	}
	var unit, total float64
	var name string
	if err := pool.QueryRow(ctx, `SELECT name, unit_price::float8, line_total::float8 FROM order_items WHERE id = $1`, o.Items[0].ID).Scan(&name, &unit, &total); err != nil {
		t.Fatal(err)
	}
	if name != "Burger (Salad, Cheese)" || unit != 9.25 || total != 9.25 {
		t.Errorf("the sold line changed: %s %.2f %.2f", name, unit, total)
	}
	if _, err := place(850, 918, 68, domain.OrderItem{ProductID: burger, Quantity: 1, Choices: []int{fries, salad}}); !errors.Is(err, domain.ErrChoiceUnknown) {
		t.Errorf("salad after it was removed: %v", err)
	}
	// Today's price for new orders: fries 0 + cheese 1.00 + bacon 1.50, two
	// burgers: 2 × 10.50 = 21.00, tax 1.68.
	o2, err := place(1050, 2268, 168, domain.OrderItem{ProductID: burger, Quantity: 2, Choices: []int{bacon, cheese, fries}})
	if err != nil {
		t.Fatal(err)
	}
	if it := o2.Items[0]; it.Name != "Burger (Fries, Cheese, Bacon)" || domain.Cents(it.LineTotal) != 2100 {
		t.Errorf("the new line: %+v", it)
	}

	// At the counter nobody is asked yet, so a burger with no choices sells
	// at its own price.
	counter, err := NewOrderRepository(New(pool)).Create(ctx, domain.Order{WorkspaceID: diner.ws, WalkIn: true, Status: domain.OrderStatusOpen,
		OrderDate: time.Now(), Items: []domain.OrderItem{{ProductID: burger, Quantity: 1}}})
	if err != nil {
		t.Fatal(err)
	}
	if it := counter.Items[0]; it.Name != "Burger" || domain.Cents(it.UnitPrice) != 800 {
		t.Errorf("counter: %+v", it)
	}

	// Another business can't read, change or remove this business's choices.
	if g, err := ProductChoiceGroups(ctx, pool, other.ws, burger); err != nil || len(g) != 0 {
		t.Errorf("the other business read %d groups (%v)", len(g), err)
	}
	if _, err := SaveChoiceGroup(ctx, pool, other.ws, burger, domain.ChoiceGroup{Name: "Free", Choices: []domain.Choice{{Name: "Gold"}}}, other.actor); !errors.Is(err, pgx.ErrNoRows) {
		t.Errorf("the other business added to this burger: %v", err)
	}
	stolen := extras
	if _, err := SaveChoiceGroup(ctx, pool, other.ws, theirBurger, stolen, other.actor); !errors.Is(err, pgx.ErrNoRows) {
		t.Errorf("the other business changed this group through its own burger: %v", err)
	}
	if err := RemoveChoiceGroup(ctx, pool, other.ws, theirBurger, extras.ID, other.actor); !errors.Is(err, pgx.ErrNoRows) {
		t.Errorf("the other business removed this group: %v", err)
	}
	if got, _ := LineChoices(ctx, pool, other.ws, o.ID); len(got) != 0 {
		t.Errorf("the other business read this order's choices: %+v", got)
	}

	// Removing a question stops asking it; sold lines keep their choices.
	if err := RemoveChoiceGroup(ctx, pool, diner.ws, burger, side.ID, diner.actor); err != nil {
		t.Fatal(err)
	}
	if _, err := place(800, 864, 64, domain.OrderItem{ProductID: burger, Quantity: 1}); err != nil {
		t.Errorf("no side asked after removing the question: %v", err)
	}
	if got := kept(); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("after removing the question, kept %+v", got)
	}
	var history int
	if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM product_events WHERE workspace_id = $1 AND product_id = $2 AND summary LIKE 'Choices %'`, diner.ws, burger).Scan(&history); err != nil || history != 5 {
		t.Errorf("history lines: %d (%v)", history, err)
	}
}
