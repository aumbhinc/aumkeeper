package main

import (
	"context"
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

// Units on an open order are already out of stock but may still be in the
// building, so the count form and review say to leave them out (#1479).
func TestStockCountSaysWhatOpenOrdersHold(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_stock_count_held")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	repos := repository.New(pool)
	orders := repository.NewOrderRepository(repos)
	owner := newAccount(t, ctx, pool, "held-owner@example.test")
	ws := owner.Workspace.ID
	var apples int
	if err := pool.QueryRow(ctx, `INSERT INTO products (workspace_id, sku, name, price, stock_quantity) VALUES ($1, 'APP', 'Apples', 1, 10) RETURNING id`,
		ws).Scan(&apples); err != nil {
		t.Fatal(err)
	}
	token := strings.Repeat("h", 43)
	if err := repository.NewAccountRepository(repos).CreateSession(ctx, owner.User.ID, scheduleTokenHash(token), time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	b := &browser{t: t, app: secureHandler(buildRoutes(render.NewRenderer(loadTemplates(t), false), pool), false),
		cookies: map[string]string{"aumkeeper_session": token}}
	order := func() domain.Order {
		t.Helper()
		o, err := orders.Create(ctx, domain.Order{WorkspaceID: ws, WalkIn: true, Status: domain.OrderStatusOpen, OrderDate: time.Now(),
			Items: []domain.OrderItem{{ProductID: apples, Quantity: 3}}})
		if err != nil {
			t.Fatal(err)
		}
		return o
	}

	if page := b.page("/products/counts"); strings.Contains(page, "in open orders") {
		t.Fatal("nothing is held yet")
	}
	o := order()
	if page := b.page("/products/counts"); !strings.Contains(page, "3 more in open orders: don't count them") {
		t.Fatalf("the form does not say 3 are held:\n%s", page)
	}
	rec := b.do(http.MethodPost, "/products/counts", url.Values{"token": {"h1"}, "count-" + strconv.Itoa(apples): {"10"}})
	review := rec.Header().Get("Location")
	if page := b.page(review); !strings.Contains(page, "3 in open orders are not part of Expected") {
		t.Fatalf("the review does not say 3 are held:\n%s", page)
	}

	// An order placed after the count was saved is part of its Expected, so
	// the review must not say to count again.
	if err := orders.SetStatus(ctx, ws, o.ID, domain.OrderStatusCancelled); err != nil {
		t.Fatal(err)
	}
	rec = b.do(http.MethodPost, "/products/counts", url.Values{"token": {"h2"}, "count-" + strconv.Itoa(apples): {"10"}})
	later := rec.Header().Get("Location")
	o = order()
	if page := b.page(later); strings.Contains(page, "in open orders") {
		t.Fatalf("an order placed after the count is called not part of Expected:\n%s", page)
	}
	// The same for one placed while counting, before the count was saved.
	if err := orders.SetStatus(ctx, ws, o.ID, domain.OrderStatusCancelled); err != nil {
		t.Fatal(err)
	}
	since, err := repository.LatestStockMovement(ctx, pool, ws)
	if err != nil {
		t.Fatal(err)
	}
	o = order()
	rec = b.do(http.MethodPost, "/products/counts", url.Values{"token": {"h3"}, "since": {strconv.FormatInt(since, 10)},
		"count-" + strconv.Itoa(apples): {"10"}})
	if page := b.page(rec.Header().Get("Location")); strings.Contains(page, "in open orders") {
		t.Fatalf("an order placed while counting is called not part of Expected:\n%s", page)
	}

	// Cancelled orders hold nothing.
	if err := orders.SetStatus(ctx, ws, o.ID, domain.OrderStatusCancelled); err != nil {
		t.Fatal(err)
	}
	if page := b.page("/products/counts"); strings.Contains(page, "in open orders") {
		t.Fatal("a cancelled order still holds units")
	}
}
