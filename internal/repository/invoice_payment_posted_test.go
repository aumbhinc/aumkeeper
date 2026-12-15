package repository

// #780 against a real database: a payment that a counter sale's journal
// holds cannot be removed from the invoice; an invoice with no journal
// still can. Skipped without TEST_DATABASE_URL.

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"aumkeeper/internal/domain"
)

func TestDeletePaymentRefusedOnPostedSale(t *testing.T) {
	f := newPOSFixture(t, "payposted")
	ctx := context.Background()
	item := f.product(t, f.ws, "FIFTY", 50, 20)
	o, err := f.orders.CreateSale(ctx, domain.Order{WorkspaceID: f.ws.ID, OrderDate: f.day, CreatedBy: f.actor, Status: domain.OrderStatusOpen, WalkIn: true, ClientToken: "pos-780",
		Items: []domain.OrderItem{{ProductID: item.ID, Quantity: 1}}},
		[]domain.InvoicePayment{{Amount: 50, Method: domain.PayCash}}, f.actor.ID, f.day)
	if err != nil {
		t.Fatal(err)
	}
	sale, err := f.orders.Get(ctx, f.ws.ID, o.ID)
	if err != nil || len(sale.Payments) != 1 {
		t.Fatalf("read sale: %+v %v", sale, err)
	}
	source := fmt.Sprintf("pos-sale:%d", o.ID)
	journals := `SELECT COUNT(*) FROM accounting_journals WHERE workspace_id = $1 AND source_key = $2 AND posted`
	if n := f.count(t, journals, f.ws.ID, source); n != 1 {
		t.Fatalf("sale journals = %d, want 1", n)
	}

	err = NewInvoiceRepository(f.repos).DeletePayment(ctx, f.ws.ID, sale.InvoiceID, sale.Payments[0].ID)
	if !errors.Is(err, ErrPaymentPosted) {
		t.Fatalf("remove payment of a posted sale: %v", err)
	}

	if n := f.count(t, `SELECT COUNT(*) FROM invoice_payments WHERE id = $1 AND workspace_id = $2`, sale.Payments[0].ID, f.ws.ID); n != 1 {
		t.Errorf("payment rows = %d, want 1", n)
	}
	var status string
	var paid float64
	if err := f.pool.QueryRow(ctx, `SELECT status, amount_paid::float8 FROM invoices WHERE id = $1 AND workspace_id = $2`,
		sale.InvoiceID, f.ws.ID).Scan(&status, &paid); err != nil {
		t.Fatal(err)
	}
	if status != domain.InvoiceStatusPaid || paid != 50 {
		t.Errorf("invoice is %s with %.2f paid, want paid with 50.00", status, paid)
	}
	if n := f.count(t, journals, f.ws.ID, source); n != 1 {
		t.Errorf("sale journals = %d, want 1", n)
	}
	if b := f.balances(t, f.ws.ID, source); b["1100"] != 5000 || b["4090"] != 5000 {
		t.Errorf("journal balances %v, want cash and revenue 5000", b)
	}
}

func TestDeletePaymentStillAllowedWithoutJournal(t *testing.T) {
	f := newPOSFixture(t, "paynojournal")
	ctx := context.Background()
	item := f.product(t, f.ws, "TWENTY", 20, 5)
	cust, err := NewCustomerRepository(f.repos).Create(ctx, domain.Customer{WorkspaceID: f.ws.ID, Company: "Acme", Status: "active"})
	if err != nil {
		t.Fatal(err)
	}
	o, err := f.orders.Create(ctx, domain.Order{WorkspaceID: f.ws.ID, CustomerID: cust.ID, OrderDate: f.day, Status: "open",
		Items: []domain.OrderItem{{ProductID: item.ID, Quantity: 1}}})
	if err != nil {
		t.Fatal(err)
	}
	repo := NewInvoiceRepository(f.repos)
	inv, err := repo.Create(ctx, f.ws.ID, o.ID, f.day, f.day.AddDate(0, 0, 30))
	if err != nil {
		t.Fatal(err)
	}
	got, err := repo.AddPayment(ctx, f.ws.ID, inv.ID, domain.InvoicePayment{PaidOn: f.day, Amount: 5, Method: domain.PayCash}, 0)
	if err != nil || got.AmountPaid != 5 {
		t.Fatalf("part payment: %+v %v", got, err)
	}
	list, err := repo.List(ctx, f.ws.ID, 10)
	if err != nil || len(list) != 1 || len(list[0].Payments) != 1 {
		t.Fatalf("list: %+v %v", list, err)
	}
	if err := repo.DeletePayment(ctx, f.ws.ID, inv.ID, list[0].Payments[0].ID); err != nil {
		t.Fatalf("remove payment without a journal: %v", err)
	}
	list, err = repo.List(ctx, f.ws.ID, 10)
	if err != nil || len(list) != 1 || list[0].Balance() != 20 || list[0].Status != domain.InvoiceStatusUnpaid {
		t.Fatalf("after removing: %+v %v", list, err)
	}
}
