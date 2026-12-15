package repository

import (
	"context"
	"errors"
	"testing"
	"time"

	"aumkeeper/internal/domain"
)

// #546 against a real database: a charged counter sale carries the business
// date it is charged on, because its invoice, tenders and journal do.
func TestCounterSaleRejectsBackdatedOrderDate(t *testing.T) {
	f := newPOSFixture(t, "sale-date")
	ctx := context.Background()
	item := f.product(t, f.ws, "DATED", 10, 4)
	sale := func(orderDate time.Time, token string) (domain.Order, error) {
		return f.orders.CreateSale(ctx, domain.Order{WorkspaceID: f.ws.ID, OrderDate: orderDate, CreatedBy: f.actor, Status: domain.OrderStatusOpen,
			WalkIn: true, ClientToken: token, Items: []domain.OrderItem{{ProductID: item.ID, Quantity: 1}}},
			[]domain.InvoicePayment{{Amount: 10, Method: domain.PayCash}}, f.actor.ID, f.day)
	}
	count := func(table string) int {
		t.Helper()
		var n int
		if err := f.pool.QueryRow(ctx, "SELECT COUNT(*) FROM "+table+" WHERE workspace_id = $1", f.ws.ID).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	for name, date := range map[string]time.Time{
		"yesterday": f.day.AddDate(0, 0, -1),
		"tomorrow":  f.day.AddDate(0, 0, 1),
		"15 days":   f.day.AddDate(0, 0, -15),
	} {
		var dated *ErrSaleDateNotToday
		if _, err := sale(date, "date-"+name); !errors.As(err, &dated) || dated.Today.Format(time.DateOnly) != "2026-12-15" {
			t.Fatalf("%s: want ErrSaleDateNotToday, got %v", name, err)
		}
	}
	if count("orders") != 0 || count("invoices") != 0 || count("invoice_payments") != 0 {
		t.Fatalf("a refused sale must save nothing: orders=%d invoices=%d payments=%d", count("orders"), count("invoices"), count("invoice_payments"))
	}

	o, err := sale(f.day, "date-today")
	if err != nil {
		t.Fatalf("today: %v", err)
	}
	if o.OrderDate.Format(time.DateOnly) != "2026-12-15" || o.Status != domain.OrderStatusFulfilled || o.InvoiceID == 0 {
		t.Fatalf("today's sale: %+v", o)
	}

	// An order that is not charged keeps its own date.
	past, err := f.orders.Create(ctx, domain.Order{WorkspaceID: f.ws.ID, OrderDate: f.day.AddDate(0, 0, -15), CreatedBy: f.actor, Status: domain.OrderStatusOpen,
		WalkIn: true, ClientToken: "date-unpaid", Items: []domain.OrderItem{{ProductID: item.ID, Quantity: 1}}})
	if err != nil {
		t.Fatalf("unpaid order dated in the past: %v", err)
	}
	if past.OrderDate.Format(time.DateOnly) != "2026-11-30" {
		t.Fatalf("unpaid order date %v", past.OrderDate)
	}
}
