package repository

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"aumkeeper/internal/domain"
)

// The booked time and the accept deadline (#530, #531) are what the order
// and the expiry really hold: the deadline is there only while the expiry
// would cancel the order, and it is the moment it does. The clocks change in
// New York on 14 March 2027, inside the pickup time chosen here.
func TestPickupTimesMatchBookingAndExpiry(t *testing.T) {
	ctx, pool := domainTestPool(t)
	ny, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Skip("time zone data unavailable")
	}
	ws := newWorkspace(t, ctx, pool, "times-a@example.test").ID
	other := newWorkspace(t, ctx, pool, "times-b@example.test").ID
	if _, err := pool.Exec(ctx, `UPDATE workspaces SET sales_tax_rate = 0, time_zone = 'America/New_York' WHERE id = $1`, ws); err != nil {
		t.Fatal(err)
	}
	if err := SaveStorefront(ctx, pool, ws, Storefront{WorkspaceID: ws, Slug: "times-a", DisplayName: "Times", PickupAddress: "1 Main St", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	var hours []domain.PickupInterval
	for d := time.Sunday; d <= time.Saturday; d++ {
		hours = append(hours, domain.PickupInterval{Weekday: d, Opens: 9 * 60, Closes: 17 * 60})
	}
	if err := SavePickupSchedule(ctx, pool, ws, hours, 0, 0); err != nil {
		t.Fatal(err)
	}
	var tea int
	if err := pool.QueryRow(ctx, `INSERT INTO products (workspace_id, sku, name, price, stock_quantity, status, online_published, online_pickup, online_price)
		VALUES ($1, 'TEA', 'Tea', 4, 50, 'active', true, true, 4) RETURNING id`, ws).Scan(&tea); err != nil {
		t.Fatal(err)
	}
	n := 0
	place := func(slot time.Time) int {
		t.Helper()
		n++
		o, err := CreateGuestPickup(ctx, pool, GuestPickup{
			WorkspaceID: ws, Slug: "times-a", Name: "Ana Lee", Email: fmt.Sprintf("ana%d@example.test", n), Phone: "555-0100",
			Token: fmt.Sprintf("%s-%03d", strings.Repeat("t", 36), n), ExpectedCents: 400, UnitPrices: []int64{400},
			Items: []domain.OrderItem{{ProductID: tea, Quantity: 1}}, Now: time.Date(2027, 3, 13, 12, 0, 0, 0, ny), SlotStart: slot,
		})
		if err != nil {
			t.Fatal(err)
		}
		return o.ID
	}
	asap, accepted, invoiced, old := place(time.Time{}), place(time.Time{}), place(time.Time{}), place(time.Time{})
	if err := SavePickupSlots(ctx, pool, ws, 30, 1); err != nil {
		t.Fatal(err)
	}
	slot := time.Date(2027, 3, 14, 10, 0, 0, 0, ny)
	booked := place(slot)

	repo := NewPickupWorkflowRepository(New(pool))
	if _, err := repo.Transition(ctx, ws, accepted, PickupAction{Action: "accept", EventKey: "times-accept-order-1", EstimateMinutes: 10, Actor: domain.User{Email: "staff"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO invoices (workspace_id, number, order_id, issue_date, due_date, amount)
		VALUES ($1, 90001, $2, CURRENT_DATE, CURRENT_DATE, 4)`, ws, invoiced); err != nil {
		t.Fatal(err)
	}
	// Placed before automatic expiry went live: never cancelled by itself.
	if _, err := pool.Exec(ctx, `UPDATE orders SET created_at = '2020-01-01' WHERE id = $1`, old); err != nil {
		t.Fatal(err)
	}

	queue, err := repo.Queue(ctx, ws)
	if err != nil || len(queue) != 5 {
		t.Fatalf("queue: %d orders, %v", len(queue), err)
	}
	var deadline time.Time
	for _, row := range queue {
		if got := row.Times.Slot; (got != nil) != (row.OrderID == booked) {
			t.Errorf("order %d: booked time %+v", row.OrderID, got)
		} else if got != nil && PickupSlotLabel(domain.PickupSlot{Start: got.Start.In(ny), End: got.End.In(ny)}) != "Sunday, Mar 14, 10:00 AM – 10:30 AM" {
			t.Errorf("booked %v to %v", got.Start.In(ny), got.End.In(ny))
		}
		if got, want := row.Times.AcceptBy, row.OrderID == asap || row.OrderID == booked; (got != nil) != want {
			t.Errorf("order %d: deadline %v, want one: %t", row.OrderID, got, want)
		} else if row.OrderID == asap && got != nil {
			deadline = *got
			if !deadline.Equal(UnacceptedDeadline(row.PlacedAt)) {
				t.Errorf("deadline %v for an order placed %v", deadline, row.PlacedAt)
			}
		}
	}

	// The customer's own link carries the same times.
	token, err := IssuePickupStatusLink(ctx, pool, ws, booked, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if s, err := PickupStatusByToken(ctx, pool, ws, token, time.Now()); err != nil || s.Times.Slot == nil || !s.Times.Slot.Start.Equal(slot) || s.Times.AcceptBy == nil {
		t.Errorf("status %+v, %v", s, err)
	}
	// Another business reads nothing about these orders.
	if times, err := PickupTimesFor(ctx, pool, other, []int{asap, booked}); err != nil || len(times) != 0 {
		t.Errorf("another business reads %+v, %v", times, err)
	}

	// The deadline follows the rules the order was placed under. Without any
	// it is 48 hours, or the end of the booked time when that is later.
	placed := slot.Add(-72 * time.Hour)
	bookedDeadline := func(what string, want time.Time) {
		t.Helper()
		times, err := PickupTimesFor(ctx, pool, ws, []int{booked})
		if at := times[booked].AcceptBy; err != nil || at == nil || !at.Equal(want) {
			t.Errorf("%s: deadline %v, want %v (%v)", what, at, want, err)
		}
	}
	if _, err := pool.Exec(ctx, `UPDATE orders SET created_at = $2 WHERE id = $1`, booked, placed); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE pickup_order_rules SET accept_hours = 4, hold_booked = false WHERE order_id = $1`, booked); err != nil {
		t.Fatal(err)
	}
	bookedDeadline("the store's 4 hours", placed.Add(4*time.Hour))
	if _, err := pool.Exec(ctx, `DELETE FROM pickup_order_rules WHERE order_id = $1`, booked); err != nil {
		t.Fatal(err)
	}
	bookedDeadline("no rules of its own", slot.Add(30*time.Minute))

	// The expiry leaves the order alone until the deadline, then cancels it.
	goLive, ok, err := repo.PickupExpiryGoLive(ctx)
	if err != nil || !ok {
		t.Fatalf("go-live: %t, %v", ok, err)
	}
	for _, step := range []struct {
		now  time.Time
		want string
	}{{deadline.Add(-time.Second), domain.OrderStatusOpen}, {deadline, domain.OrderStatusCancelled}} {
		if _, err := repo.ExpireUnacceptedWith(ctx, ExpireOptions{Now: step.now, GoLive: goLive}); err != nil {
			t.Fatal(err)
		}
		var status string
		if err := pool.QueryRow(ctx, `SELECT status FROM orders WHERE id = $1`, asap).Scan(&status); err != nil || status != step.want {
			t.Errorf("at %v the order is %q, want %q (%v)", step.now, status, step.want, err)
		}
	}
	// A cancelled order has no times to show.
	if times, err := PickupTimesFor(ctx, pool, ws, []int{asap}); err != nil || len(times) != 0 {
		t.Errorf("a cancelled order still has %+v, %v", times, err)
	}
}
