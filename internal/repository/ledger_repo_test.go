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
func TestLedgerRepositoryIntegration(t *testing.T) {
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
	if _, err := pool.Exec(ctx, "TRUNCATE ledger_entries, invoices, order_items, orders, products, customers, users, workspaces RESTART IDENTITY CASCADE"); err != nil {
		t.Fatal(err)
	}

	ws := newWorkspace(t, ctx, pool, "a@example.com")
	other := newWorkspace(t, ctx, pool, "b@example.com")
	d := func(day int) time.Time { return time.Date(2026, 12, day, 0, 0, 0, 0, time.UTC) }

	repo := NewLedgerRepository(New(pool))
	rent, err := repo.Create(ctx, domain.LedgerEntry{WorkspaceID: ws.ID, Date: d(1), Kind: "expense", Category: "Rent", Description: "December", Amount: 1200}, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repo.Create(ctx, domain.LedgerEntry{WorkspaceID: ws.ID, Date: d(20), Kind: "income", Category: "Services", Amount: 99.99}, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.Create(ctx, domain.LedgerEntry{WorkspaceID: other.ID, Date: d(2), Kind: "expense", Category: "Secret", Amount: 5}, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.Create(ctx, domain.LedgerEntry{WorkspaceID: ws.ID, Date: d(2), Kind: "expense", Category: "X", Amount: 0}, 0); err == nil {
		t.Fatal("database CHECK should reject a zero amount")
	}

	// A paid invoice appears as income on the day it was paid.
	cust, _ := NewCustomerRepository(New(pool)).Create(ctx, domain.Customer{WorkspaceID: ws.ID, Company: "Acme", Status: "active"})
	rice, _ := NewProductRepository(New(pool)).Create(ctx, domain.Product{WorkspaceID: ws.ID, SKU: "R", Name: "Rice", Unit: "bag", Price: 12.5, StockQuantity: 9, Status: "active"}, domain.User{})
	o, err := NewOrderRepository(New(pool)).Create(ctx, domain.Order{WorkspaceID: ws.ID, CustomerID: cust.ID, OrderDate: d(2), Status: "open",
		Items: []domain.OrderItem{{ProductID: rice.ID, Quantity: 2}}})
	if err != nil {
		t.Fatal(err)
	}
	invoices := NewInvoiceRepository(New(pool))
	inv, err := invoices.Create(ctx, ws.ID, o.ID, d(2), d(30))
	if err != nil {
		t.Fatal(err)
	}

	list, err := repo.List(ctx, ws.ID, d(1), d(10))
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].ID != rent.ID || list[0].Amount != 1200 {
		t.Fatalf("before payment: %+v", list)
	}

	if err := invoices.SetStatus(ctx, ws.ID, inv.ID, "paid", d(5)); err != nil {
		t.Fatal(err)
	}
	list, err = repo.List(ctx, ws.ID, d(1), d(10))
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 {
		t.Fatalf("after payment: %+v", list)
	}
	pay := list[0] // newest first
	if !pay.FromInvoice() || pay.ID != 0 || pay.Kind != "income" || pay.Category != "Sales" || pay.Amount != 25 ||
		!pay.Date.Equal(d(5)) || pay.InvoiceNumber != 1 || pay.Description != "Payment for INV-0001 · Acme" {
		t.Fatalf("invoice entry: %+v", pay)
	}

	in, ex, err := repo.Categories(ctx, ws.ID)
	if err != nil || len(in) != 1 || in[0] != "Services" || len(ex) != 1 || ex[0] != "Rent" {
		t.Fatalf("categories: %v %v %v", in, ex, err)
	}

	if err := repo.Delete(ctx, other.ID, rent.ID, 0); !errors.Is(err, ErrNotFound) {
		t.Fatalf("delete from other workspace: %v", err)
	}
	if err := repo.Delete(ctx, ws.ID, rent.ID, 0); err != nil {
		t.Fatal(err)
	}
	if list, _ := repo.List(ctx, ws.ID, d(1), d(10)); len(list) != 1 || !list[0].FromInvoice() {
		t.Fatalf("after delete: %+v", list)
	}
}
