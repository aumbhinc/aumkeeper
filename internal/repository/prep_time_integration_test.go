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

// A dish's usual preparation time (#1555): the owner sets or clears it, each
// change is in the product's history, another business can neither read nor
// change it, and accepting a pickup order offers the longest one among its
// lines. An order whose products have none offers nothing new.
func TestDishPrepTime(t *testing.T) {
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
	repo := NewPickupWorkflowRepository(New(pool))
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
		if _, err := pool.Exec(ctx, `UPDATE workspaces SET sales_tax_rate = 0 WHERE id = $1`, s.ws); err != nil {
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
			VALUES ($1, $2, $3, 5, 100, 'active', true, true, 5) RETURNING id`, s.ws, sku, name).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	minutes := func(n int) *int { return &n }
	history := func(s shop, id int) []string {
		t.Helper()
		rows, err := pool.Query(ctx, `SELECT summary FROM product_events WHERE workspace_id = $1 AND product_id = $2 AND summary LIKE 'Usual preparation%' ORDER BY id`, s.ws, id)
		if err != nil {
			t.Fatal(err)
		}
		out, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	n := 0
	place := func(s shop, products ...int) int {
		t.Helper()
		n++
		var items []domain.OrderItem
		var prices []int64
		for _, p := range products {
			items = append(items, domain.OrderItem{ProductID: p, Quantity: 1})
			prices = append(prices, 500)
		}
		o, err := CreateGuestPickup(ctx, pool, GuestPickup{
			WorkspaceID: s.ws, Slug: s.slug, Name: "Ana Lee", Email: fmt.Sprintf("ana%d-%s@example.test", n, suffix), Phone: "555-0100",
			Token: fmt.Sprintf("prep-time-order-token-%s-%03d", suffix, n), ExpectedCents: int64(500 * len(products)), UnitPrices: prices,
			Items: items,
		})
		if err != nil {
			t.Fatal(err)
		}
		return o.ID
	}
	queued := func(s shop, order int) PickupWorkflow {
		t.Helper()
		rows, err := repo.Queue(ctx, s.ws)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range rows {
			if r.OrderID == order {
				return r
			}
		}
		t.Fatalf("order %d is not in the queue", order)
		return PickupWorkflow{}
	}

	diner, other := open("diner"), open("other")
	rice, soup, tea := product(diner, "RICE", "Fried rice"), product(diner, "SOUP", "Soup"), product(diner, "TEA", "Tea")
	theirs := product(other, "PIE", "Pie")

	// Nothing set yet: the order offers no suggestion.
	if m, err := ProductPrepMinutes(ctx, pool, diner.ws, rice); err != nil || m != nil {
		t.Fatalf("a new product has a time: %v %v", m, err)
	}
	plain := place(diner, tea, rice)
	if q := queued(diner, plain); q.PrepMinutes != 0 || q.PrepItem != "" {
		t.Errorf("no product has a time, the queue says %d from %q", q.PrepMinutes, q.PrepItem)
	}

	// The owner sets times; saving the same time again changes nothing.
	for _, set := range []struct {
		id, m int
	}{{rice, 25}, {soup, 10}, {rice, 25}} {
		if err := SetProductPrepMinutes(ctx, pool, diner.ws, set.id, minutes(set.m), diner.actor); err != nil {
			t.Fatal(err)
		}
	}
	if m, err := ProductPrepMinutes(ctx, pool, diner.ws, rice); err != nil || m == nil || *m != 25 {
		t.Fatalf("rice: %v %v", m, err)
	}
	if h := history(diner, rice); len(h) != 1 || h[0] != "Usual preparation time set to 25 minutes" {
		t.Errorf("rice's history: %q", h)
	}

	// The longest time among the lines, and the line it comes from. It is
	// read now, so the order placed before the times were set gets it too.
	if q := queued(diner, plain); q.PrepMinutes != 25 || q.PrepItem != "Fried rice" {
		t.Errorf("tea and rice: %d from %q", q.PrepMinutes, q.PrepItem)
	}
	mixed := place(diner, soup, tea, rice)
	if q := queued(diner, mixed); q.PrepMinutes != 25 || q.PrepItem != "Fried rice" {
		t.Errorf("soup, tea and rice: %d from %q", q.PrepMinutes, q.PrepItem)
	}
	justSoup := place(diner, soup, tea)
	if q := queued(diner, justSoup); q.PrepMinutes != 10 || q.PrepItem != "Soup" {
		t.Errorf("soup and tea: %d from %q", q.PrepMinutes, q.PrepItem)
	}
	justTea := place(diner, tea)
	if q := queued(diner, justTea); q.PrepMinutes != 0 {
		t.Errorf("tea alone: %d from %q", q.PrepMinutes, q.PrepItem)
	}

	// Out of range is refused, by the code and by the database.
	for _, bad := range []int{0, -5, 1441} {
		if err := SetProductPrepMinutes(ctx, pool, diner.ws, rice, minutes(bad), diner.actor); !errors.Is(err, ErrInvalidPrepMinutes) {
			t.Errorf("%d minutes: %v", bad, err)
		}
		if _, err := pool.Exec(ctx, `UPDATE products SET prep_minutes = $2 WHERE id = $1`, rice, bad); err == nil {
			t.Errorf("the database took %d minutes", bad)
		}
	}

	// Another business can't read or change it, and its own time never
	// reaches this business's orders.
	if err := SetProductPrepMinutes(ctx, pool, other.ws, rice, minutes(90), other.actor); !errors.Is(err, pgx.ErrNoRows) {
		t.Errorf("another business changed rice: %v", err)
	}
	if _, err := ProductPrepMinutes(ctx, pool, other.ws, rice); !errors.Is(err, pgx.ErrNoRows) {
		t.Errorf("another business read rice: %v", err)
	}
	if err := SetProductPrepMinutes(ctx, pool, other.ws, theirs, minutes(600), other.actor); err != nil {
		t.Fatal(err)
	}
	if m, _ := ProductPrepMinutes(ctx, pool, diner.ws, rice); m == nil || *m != 25 {
		t.Errorf("rice after the other business tried: %v", m)
	}
	if q := queued(diner, mixed); q.PrepMinutes != 25 {
		t.Errorf("another business's time reached this one: %d", q.PrepMinutes)
	}

	// Clearing it goes back to no suggestion, and says so in the history.
	if err := SetProductPrepMinutes(ctx, pool, diner.ws, rice, nil, diner.actor); err != nil {
		t.Fatal(err)
	}
	if m, _ := ProductPrepMinutes(ctx, pool, diner.ws, rice); m != nil {
		t.Errorf("rice still has %d", *m)
	}
	if h := history(diner, rice); len(h) != 2 || h[1] != "Usual preparation time removed" {
		t.Errorf("rice's history: %q", h)
	}
	if q := queued(diner, plain); q.PrepMinutes != 0 {
		t.Errorf("after clearing: %d from %q", q.PrepMinutes, q.PrepItem)
	}
	if q := queued(diner, mixed); q.PrepMinutes != 10 || q.PrepItem != "Soup" {
		t.Errorf("after clearing rice: %d from %q", q.PrepMinutes, q.PrepItem)
	}

	// Accepting still takes whatever the person typed.
	if _, err := repo.Transition(ctx, diner.ws, mixed, PickupAction{Action: "accept", Version: 0, EventKey: "prep-accept-" + suffix, EstimateMinutes: 45, Actor: diner.actor}); err != nil {
		t.Fatal(err)
	}
	var at time.Time
	if err := pool.QueryRow(ctx, `SELECT estimate_at FROM pickup_workflows WHERE order_id = $1`, mixed).Scan(&at); err != nil {
		t.Fatal(err)
	}
	if d := time.Until(at); d < 44*time.Minute || d > 46*time.Minute {
		t.Errorf("ready in %v, want the 45 minutes typed", d)
	}
}

func TestPrepMinutesLabel(t *testing.T) {
	for m, want := range map[int]string{1: "1 minute", 25: "25 minutes", 60: "1 hour", 61: "1 hour 1 minute", 90: "1 hour 30 minutes", 120: "2 hours", 1440: "24 hours"} {
		if got := PrepMinutesLabel(m); got != want {
			t.Errorf("%d: %q, want %q", m, got, want)
		}
	}
}
