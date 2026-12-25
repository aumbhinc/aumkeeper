package repository

import (
	"context"
	"math"
	"testing"

	"aumkeeper/internal/domain"
)

// A customer's total sales leave out what was refunded or voided, tax and
// discounts included, on their page and on the merge page (#1487).
func TestCustomerSalesLessRefundsAndVoids(t *testing.T) {
	f := newPOSFixture(t, "customer-sales-net")
	ctx := context.Background()
	actor := domain.User{ID: f.ws.CreatedBy}
	if err := f.orders.SetTaxRate(ctx, f.ws.ID, f.ws.CreatedBy, 8.25); err != nil {
		t.Fatal(err)
	}
	customers := NewCustomerRepository(f.repos)
	newCustomer := func(name string) int {
		t.Helper()
		c, err := customers.Create(ctx, domain.Customer{WorkspaceID: f.ws.ID, Company: name, Status: "active"})
		if err != nil {
			t.Fatal(err)
		}
		return c.ID
	}
	ana, ben := newCustomer("Ana"), newCustomer("Ben")
	tea := f.product(t, f.ws, "TEA", 10, 4)
	sell := func(customer, units int, paid float64) domain.Order {
		t.Helper()
		o, err := f.orders.CreateSale(ctx, domain.Order{WorkspaceID: f.ws.ID, CustomerID: customer, OrderDate: f.day, CreatedBy: actor, Status: domain.OrderStatusOpen,
			OrderDiscount: domain.Discount{Amount: 1}, Items: []domain.OrderItem{{ProductID: tea.ID, Quantity: units}}},
			[]domain.InvoicePayment{{Amount: paid, Method: domain.PayCash}}, actor.ID, f.day)
		if err != nil {
			t.Fatal(err)
		}
		if o, err = f.orders.Get(ctx, f.ws.ID, o.ID); err != nil {
			t.Fatal(err)
		}
		return o
	}
	reverse := func(o domain.Order, kind, token string, units int) {
		t.Helper()
		r := domain.SaleReversal{Token: token, Kind: kind, Date: f.day, Reason: "Returned", Quote: true}
		if units > 0 {
			r.Items = map[int]domain.ReturnItem{o.Items[0].ID: {Quantity: units, Restock: true}}
		}
		q, err := f.orders.ReverseSale(ctx, f.ws.ID, o.ID, actor, r)
		if err != nil {
			t.Fatal(err)
		}
		r.Quote, r.Confirmation = false, q.Confirmation
		if _, err := f.orders.ReverseSale(ctx, f.ws.ID, o.ID, actor, r); err != nil {
			t.Fatal(err)
		}
	}
	check := func(step string, customer int, want int64) {
		t.Helper()
		all, err := customers.Activity(ctx, f.ws.ID, 5)
		if err != nil {
			t.Fatal(err)
		}
		if got := int64(math.Round(all[customer].Sales * 100)); got != want {
			t.Errorf("%s: customer page %d cents, want %d", step, got, want)
		}
		m, _, err := loadMergeCustomer(ctx, f.repos.DB, f.ws.ID, customer, false)
		if err != nil {
			t.Fatal(err)
		}
		if m.OrderTotalCents != want {
			t.Errorf("%s: merge page %d cents, want %d", step, m.OrderTotalCents, want)
		}
	}

	// 3 x 10.00 less 1.00, plus 8.25% (2.39) = 31.39.
	kept := sell(ana, 3, 31.39)
	sell(ben, 3, 31.39)
	check("sold", ana, 3139)
	// Two partial refunds must not count the order twice, and all units
	// back must leave exactly nothing.
	reverse(kept, domain.SaleRefund, "refund-1", 1)
	check("one of three back", ana, 3139-966-79)
	reverse(kept, domain.SaleRefund, "refund-2", 2)
	check("all back", ana, 0)
	reverse(sell(ana, 1, 9.74), domain.SaleVoid, "void-1", 0)
	check("voided", ana, 0)
	check("untouched customer", ben, 3139)
}
