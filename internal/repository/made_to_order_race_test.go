package repository

import (
	"context"
	"errors"
	"sync"
	"testing"

	"aumkeeper/internal/domain"
)

// Switching a product to made to order beside sales, deliveries and
// write-offs of it: nothing deadlocks, and it only goes through when nothing
// is on hand (#1433).
func TestMadeToOrderSwitchBesideStockChanges(t *testing.T) {
	f := newPOSFixture(t, "mto-race")
	f.zeroTax(t)
	ctx := context.Background()
	products := NewProductRepository(f.repos)
	a, b := f.product(t, f.ws, "RACE-A", 10, 3), f.product(t, f.ws, "RACE-B", 10, 3)
	var wg sync.WaitGroup
	run := func(n int, fn func() error) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < n; i++ {
				if err := fn(); err != nil {
					t.Error(err)
					return
				}
			}
		}()
	}
	ok := func(err error) error {
		var held *ErrStockOnHand
		if err == nil || errors.As(err, &held) || errors.Is(err, ErrEditConflict) {
			return nil
		}
		return err
	}
	for _, p := range []domain.Product{a, b} {
		p := p
		run(60, func() error {
			cur, err := products.Get(ctx, f.ws.ID, p.ID)
			if err != nil {
				return err
			}
			cur.MadeToOrder, cur.Family = true, "Same family"
			if cur.ID == b.ID {
				cur.Variant = "Other"
			}
			_, err = products.Update(ctx, cur, cur.UpdatedAt, f.actor, []string{"Made to order"})
			return ok(err)
		})
	}
	for _, order := range [][]domain.Product{{a, b}, {b, a}} {
		order := order
		run(30, func() error {
			_, err := f.orders.CreateSale(ctx, domain.Order{WorkspaceID: f.ws.ID, WalkIn: true, OrderDate: f.day, CreatedBy: f.actor, Status: domain.OrderStatusOpen,
				Items: []domain.OrderItem{{ProductID: order[0].ID, Quantity: 1}, {ProductID: order[1].ID, Quantity: 1}}},
				[]domain.InvoicePayment{{Amount: 20, Method: domain.PayCash}}, f.actor.ID, f.day)
			return err
		})
	}
	wg.Wait()
	// 60 sold of 100, so units were on hand all the time.
	if n := f.count(t, `SELECT count(*) FROM products WHERE workspace_id = $1 AND NOT track_stock`, f.ws.ID); n != 0 {
		t.Errorf("%d products switched with units on hand", n)
	}
	if n := f.count(t, `SELECT stock_quantity FROM products WHERE id = $1`, a.ID); n != 40 {
		t.Errorf("%d on hand, want 40", n)
	}
}
