package repository

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Integration test: runs only when TEST_DATABASE_URL points at a disposable
// database with migrations applied. Never point it at production.
func TestOrderRepositoryIntegration(t *testing.T) {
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
	if _, err := pool.Exec(ctx, "TRUNCATE order_items, orders, products, customers, users, workspaces RESTART IDENTITY CASCADE"); err != nil {
		t.Fatal(err)
	}

	ws := newWorkspace(t, ctx, pool, "a@example.com")
	other := newWorkspace(t, ctx, pool, "b@example.com")

	cust, err := NewCustomerRepository(New(pool)).Create(ctx, domain.Customer{WorkspaceID: ws.ID, Company: "Acme", Status: "active"})
	if err != nil {
		t.Fatal(err)
	}
	otherCust, err := NewCustomerRepository(New(pool)).Create(ctx, domain.Customer{WorkspaceID: other.ID, Company: "Other", Status: "active"})
	if err != nil {
		t.Fatal(err)
	}
	products := NewProductRepository(New(pool))
	rice, err := products.Create(ctx, domain.Product{WorkspaceID: ws.ID, SKU: "RICE", Name: "Rice", Unit: "bag", Price: 12.99, StockQuantity: 10, Status: "active"}, domain.User{})
	if err != nil {
		t.Fatal(err)
	}
	oil, err := products.Create(ctx, domain.Product{WorkspaceID: ws.ID, SKU: "OIL", Name: "Oil", Unit: "each", Price: 0.10, StockQuantity: 5, Status: "active"}, domain.User{})
	if err != nil {
		t.Fatal(err)
	}
	stock := func(id int) int {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx, "SELECT stock_quantity FROM products WHERE id = $1", id).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	repo := NewOrderRepository(New(pool))
	day := time.Date(2026, 12, 6, 0, 0, 0, 0, time.UTC)
	order := func(customer int, items ...domain.OrderItem) domain.Order {
		return domain.Order{WorkspaceID: ws.ID, CustomerID: customer, OrderDate: day, Status: "open", Items: items}
	}

	// Place an order: prices copied, exact NUMERIC totals, stock taken out.
	o1, err := repo.Create(ctx, order(cust.ID, domain.OrderItem{ProductID: rice.ID, Quantity: 3}, domain.OrderItem{ProductID: oil.ID, Quantity: 3}))
	if err != nil {
		t.Fatal(err)
	}
	if o1.Number != 1 || o1.CustomerName != "Acme" || o1.Total != 39.27 {
		t.Fatalf("order 1: number=%d customer=%q total=%v", o1.Number, o1.CustomerName, o1.Total)
	}
	if o1.Items[0].UnitPrice != 12.99 || o1.Items[0].LineTotal != 38.97 || o1.Items[1].LineTotal != 0.30 || o1.Items[0].Name != "Rice" {
		t.Fatalf("items: %+v", o1.Items)
	}
	if stock(rice.ID) != 7 || stock(oil.ID) != 2 {
		t.Fatalf("stock after order: rice=%d oil=%d", stock(rice.ID), stock(oil.ID))
	}

	// Not enough stock: nothing is saved and stock is unchanged.
	_, err = repo.Create(ctx, order(cust.ID, domain.OrderItem{ProductID: rice.ID, Quantity: 1}, domain.OrderItem{ProductID: oil.ID, Quantity: 3}))
	var short *ErrInsufficientStock
	if !errors.As(err, &short) || short.Product != "Oil" || short.Available != 2 {
		t.Fatalf("short stock: got %v", err)
	}
	if stock(rice.ID) != 7 {
		t.Fatal("a refused order must not change stock")
	}

	// Another workspace's customer or product: not found.
	if _, err := repo.Create(ctx, order(otherCust.ID, domain.OrderItem{ProductID: rice.ID, Quantity: 1})); !errors.Is(err, ErrNotFound) {
		t.Fatalf("other workspace's customer: got %v", err)
	}
	foreign := domain.Order{WorkspaceID: other.ID, CustomerID: otherCust.ID, OrderDate: day, Status: "open",
		Items: []domain.OrderItem{{ProductID: rice.ID, Quantity: 1}}}
	if _, err := repo.Create(ctx, foreign); !errors.Is(err, ErrNotFound) {
		t.Fatalf("other workspace's product: got %v", err)
	}

	o2, err := repo.Create(ctx, order(cust.ID, domain.OrderItem{ProductID: rice.ID, Quantity: 2}))
	if err != nil {
		t.Fatal(err)
	}
	if o2.Number != 2 || stock(rice.ID) != 5 {
		t.Fatalf("order 2: number=%d rice=%d", o2.Number, stock(rice.ID))
	}

	// List: newest first with items; the other workspace sees nothing.
	list, err := repo.List(ctx, ws.ID, 50)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 || list[0].ID != o2.ID || len(list[1].Items) != 2 || list[1].Total != 39.27 || !list[1].OrderDate.Equal(day) {
		t.Fatalf("list: %+v", list)
	}
	if l, err := repo.List(ctx, other.ID, 50); err != nil || len(l) != 0 {
		t.Fatalf("other workspace list: %v %d", err, len(l))
	}

	// A foreign workspace cannot read or cancel an open order.
	if _, err := repo.Get(ctx, other.ID, o1.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("other workspace order detail: got %v", err)
	}
	if err := repo.SetStatus(ctx, other.ID, o1.ID, "cancelled"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("other workspace open order cancellation: got %v", err)
	}
	unchanged, err := repo.Get(ctx, ws.ID, o1.ID)
	if err != nil || unchanged.Status != "open" || stock(rice.ID) != 5 || stock(oil.ID) != 2 {
		t.Fatalf("foreign cancellation changed owner order or stock: %+v, err %v", unchanged, err)
	}

	// Cancel puts stock back; closed orders cannot change again.
	if err := repo.SetStatus(ctx, ws.ID, o1.ID, "cancelled"); err != nil {
		t.Fatal(err)
	}
	if stock(rice.ID) != 8 || stock(oil.ID) != 5 {
		t.Fatalf("stock after cancel: rice=%d oil=%d", stock(rice.ID), stock(oil.ID))
	}
	if err := repo.SetStatus(ctx, ws.ID, o1.ID, "fulfilled"); !errors.Is(err, ErrStatusChange) {
		t.Fatalf("cancelled -> fulfilled: got %v", err)
	}
	if err := repo.SetStatus(ctx, ws.ID, o2.ID, "fulfilled"); err != nil {
		t.Fatal(err)
	}
	if stock(rice.ID) != 8 {
		t.Fatal("fulfilling must not change stock")
	}
	if err := repo.SetStatus(ctx, ws.ID, o2.ID, "cancelled"); !errors.Is(err, ErrStatusChange) {
		t.Fatalf("fulfilled -> cancelled: got %v", err)
	}
	if err := repo.SetStatus(ctx, other.ID, o2.ID, "cancelled"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("other workspace status change: got %v", err)
	}

	// Customers and products with orders cannot be deleted.
	if _, err := pool.Exec(ctx, "DELETE FROM products WHERE id = $1", rice.ID); err == nil {
		t.Fatal("deleting an ordered product should be refused")
	}
}
