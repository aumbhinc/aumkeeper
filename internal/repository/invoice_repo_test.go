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
func TestInvoiceRepositoryIntegration(t *testing.T) {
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
	if _, err := pool.Exec(ctx, "TRUNCATE invoices, order_items, orders, products, customers, users, workspaces RESTART IDENTITY CASCADE"); err != nil {
		t.Fatal(err)
	}

	ws := newWorkspace(t, ctx, pool, "a@example.com")
	other := newWorkspace(t, ctx, pool, "b@example.com")
	cust, err := NewCustomerRepository(New(pool)).Create(ctx, domain.Customer{
		WorkspaceID: ws.ID, FirstName: "Ann", LastName: "Lee", Company: "Acme", Email: "ann@acme.com",
		Street: "1 Main St", City: "Austin", State: "Texas", ZipCode: "78701", Status: "active"})
	if err != nil {
		t.Fatal(err)
	}
	rice, err := NewProductRepository(New(pool)).Create(ctx, domain.Product{WorkspaceID: ws.ID, SKU: "RICE", Name: "Rice", Unit: "bag", Price: 12.99, StockQuantity: 10, Status: "active"}, domain.User{})
	if err != nil {
		t.Fatal(err)
	}
	orders := NewOrderRepository(New(pool))
	day := time.Date(2026, 12, 6, 0, 0, 0, 0, time.UTC)
	place := func() domain.Order {
		t.Helper()
		o, err := orders.Create(ctx, domain.Order{WorkspaceID: ws.ID, CustomerID: cust.ID, OrderDate: day, Status: "open", Notes: "PO 77",
			Items: []domain.OrderItem{{ProductID: rice.ID, Quantity: 2}}})
		if err != nil {
			t.Fatal(err)
		}
		return o
	}
	o1, o2 := place(), place()

	repo := NewInvoiceRepository(New(pool))
	due := day.AddDate(0, 0, 30)
	inv, err := repo.Create(ctx, ws.ID, o1.ID, day, due)
	if err != nil {
		t.Fatal(err)
	}
	if inv.Number != 1 || inv.Amount != 25.98 || inv.Status != "unpaid" {
		t.Fatalf("invoice: %+v", inv)
	}
	if _, err := repo.Create(ctx, ws.ID, o1.ID, day, due); !errors.Is(err, ErrDuplicate) {
		t.Fatalf("second invoice for an order: got %v", err)
	}
	if _, err := repo.Create(ctx, other.ID, o2.ID, day, due); !errors.Is(err, ErrNotFound) {
		t.Fatalf("other workspace's order: got %v", err)
	}

	// An invoiced order cannot be cancelled until the invoice is void.
	if err := orders.SetStatus(ctx, ws.ID, o1.ID, "cancelled"); !errors.Is(err, ErrOrderInvoiced) {
		t.Fatalf("cancel invoiced order: got %v", err)
	}

	// A cancelled order cannot be invoiced.
	if err := orders.SetStatus(ctx, ws.ID, o2.ID, "cancelled"); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.Create(ctx, ws.ID, o2.ID, day, due); !errors.Is(err, ErrOrderCancelled) {
		t.Fatalf("invoice cancelled order: got %v", err)
	}

	// List: customer, items and order details come along.
	list, err := repo.List(ctx, ws.ID, 50)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].Customer.Company != "Acme" || list[0].Customer.City != "Austin" ||
		len(list[0].Order.Items) != 1 || list[0].Order.Number != o1.Number || list[0].Order.Notes != "PO 77" ||
		!list[0].DueDate.Equal(due) || !list[0].PaidOn.IsZero() {
		t.Fatalf("list: %+v", list)
	}
	if l, err := repo.List(ctx, other.ID, 50); err != nil || len(l) != 0 {
		t.Fatalf("other workspace list: %v %d", err, len(l))
	}

	// Orders list shows the invoice.
	ol, err := orders.List(ctx, ws.ID, 50)
	if err != nil {
		t.Fatal(err)
	}
	for _, o := range ol {
		if o.ID == o1.ID && (o.InvoiceID != inv.ID || o.InvoiceNumber != 1) {
			t.Fatalf("order list invoice: %+v", o)
		}
	}

	// Status: paid sets paid_on; final after that; other workspaces 404.
	if err := repo.SetStatus(ctx, other.ID, inv.ID, "paid", day); !errors.Is(err, ErrNotFound) {
		t.Fatalf("other workspace pay: got %v", err)
	}
	if err := repo.SetStatus(ctx, ws.ID, inv.ID, "paid", day.AddDate(0, 0, 3)); err != nil {
		t.Fatal(err)
	}
	if err := repo.SetStatus(ctx, ws.ID, inv.ID, "void", day); !errors.Is(err, ErrStatusChange) {
		t.Fatalf("void a paid invoice: got %v", err)
	}
	list, _ = repo.List(ctx, ws.ID, 50)
	if list[0].Status != "paid" || !list[0].PaidOn.Equal(day.AddDate(0, 0, 3)) {
		t.Fatalf("after paid: %+v", list[0])
	}
}
