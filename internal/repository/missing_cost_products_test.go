package repository

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5/pgxpool"
)

// The executive report names the products whose sales lack a cost (#1294):
// most sale lines first, fulfilled orders in the range only, this workspace
// only, and a cost added later shows as on file without changing the count.
func TestExecutiveNamesProductsMissingCost(t *testing.T) {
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

	ws := newWorkspace(t, ctx, pool, "missing-cost-a@example.com")
	other := newWorkspace(t, ctx, pool, "missing-cost-b@example.com")
	customers := NewCustomerRepository(New(pool))
	buyer := map[int]int{}
	for _, w := range []int{ws.ID, other.ID} {
		c, err := customers.Create(ctx, domain.Customer{WorkspaceID: w, Company: "Walk-in", Status: "active"})
		if err != nil {
			t.Fatal(err)
		}
		buyer[w] = c.ID
	}
	products := NewProductRepository(New(pool))
	product := func(wsID int, name string, cost float64) domain.Product {
		t.Helper()
		p, err := products.Create(ctx, domain.Product{WorkspaceID: wsID, SKU: name, Name: name, Unit: "each", Price: 5, Cost: cost, StockQuantity: 500, Status: "active"}, domain.User{})
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	curry, naan, beans := product(ws.ID, "Curry", 0), product(ws.ID, "Naan", 0), product(ws.ID, "Beans", 0)
	salt := product(ws.ID, "Salt", 1)
	otherDish := product(other.ID, "Other dish", 0)

	orders := NewOrderRepository(New(pool))
	d := func(day int) time.Time { return time.Date(2026, 11, day, 0, 0, 0, 0, time.UTC) }
	sell := func(wsID, day int, status string, items ...domain.OrderItem) {
		t.Helper()
		o, err := orders.Create(ctx, domain.Order{WorkspaceID: wsID, CustomerID: buyer[wsID], OrderDate: d(day), Status: "open", Items: items})
		if err != nil {
			t.Fatal(err)
		}
		if status != "open" {
			if err := orders.SetStatus(ctx, wsID, o.ID, status); err != nil {
				t.Fatalf("order %d in workspace %d: %v", o.ID, wsID, err)
			}
		}
	}
	line := func(p domain.Product) domain.OrderItem { return domain.OrderItem{ProductID: p.ID, Quantity: 1} }
	sell(ws.ID, 2, domain.OrderStatusFulfilled, line(curry), line(naan), line(salt))
	sell(ws.ID, 3, domain.OrderStatusFulfilled, line(curry))
	sell(ws.ID, 3, domain.OrderStatusFulfilled, line(beans))
	sell(ws.ID, 4, "open", line(naan), line(naan))           // not fulfilled: not counted
	sell(ws.ID, 20, domain.OrderStatusFulfilled, line(naan)) // outside the range
	sell(other.ID, 2, domain.OrderStatusFulfilled, line(otherDish))
	if _, err := pool.Exec(ctx, `UPDATE products SET cost = 3 WHERE id = $1`, beans.ID); err != nil {
		t.Fatal(err)
	}

	s, err := NewReportRepository(New(pool)).Executive(ctx, ws.ID, d(1), d(10), d(10), d(1), d(10))
	if err != nil {
		t.Fatal(err)
	}
	if s.GrossProfitKnown || s.MissingSalesCosts != 3 {
		t.Fatalf("profit known %v, missing %d; want unknown, 3 sales", s.GrossProfitKnown, s.MissingSalesCosts)
	}
	want := []domain.MissingCostProduct{
		{ProductID: curry.ID, Name: "Curry", Lines: 2},
		{ProductID: beans.ID, Name: "Beans", Lines: 1, CostNow: true},
		{ProductID: naan.ID, Name: "Naan", Lines: 1},
	}
	if s.MissingCostMore || fmt.Sprint(s.MissingCostProducts) != fmt.Sprint(want) {
		t.Errorf("missing-cost products = %+v (more %v); want %+v", s.MissingCostProducts, s.MissingCostMore, want)
	}

	// The other workspace sees only its own dish.
	s, err = NewReportRepository(New(pool)).Executive(ctx, other.ID, d(1), d(10), d(10), d(1), d(10))
	if err != nil {
		t.Fatal(err)
	}
	if len(s.MissingCostProducts) != 1 || s.MissingCostProducts[0].ProductID != otherDish.ID {
		t.Errorf("other workspace: %+v", s.MissingCostProducts)
	}

	// A period whose sales all have costs lists nothing.
	sell(ws.ID, 25, domain.OrderStatusFulfilled, line(salt))
	s, err = NewReportRepository(New(pool)).Executive(ctx, ws.ID, d(25), d(26), d(26), d(25), d(26))
	if err != nil {
		t.Fatal(err)
	}
	if !s.GrossProfitKnown || len(s.MissingCostProducts) != 0 {
		t.Errorf("all costed: known %v, listed %+v", s.GrossProfitKnown, s.MissingCostProducts)
	}

	// More products than the limit: the first ten are named and the rest noted.
	var many []domain.OrderItem
	for i := 0; i < domain.MissingCostLimit+2; i++ {
		many = append(many, line(product(ws.ID, fmt.Sprintf("Dish %02d", i), 0)))
	}
	sell(ws.ID, 27, domain.OrderStatusFulfilled, many...)
	s, err = NewReportRepository(New(pool)).Executive(ctx, ws.ID, d(27), d(27), d(27), d(27), d(28))
	if err != nil {
		t.Fatal(err)
	}
	if len(s.MissingCostProducts) != domain.MissingCostLimit || !s.MissingCostMore || s.MissingCostProducts[0].Name != "Dish 00" {
		t.Errorf("limit: %d listed, more %v, first %+v", len(s.MissingCostProducts), s.MissingCostMore, s.MissingCostProducts)
	}
}
