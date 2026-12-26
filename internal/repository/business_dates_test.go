package repository

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"aumkeeper/internal/accounting"
	"aumkeeper/internal/domain"
)

// 6 pm on 31 December in Los Angeles is already 1 January in UTC (#1313).
var newYearsEve = time.Date(2026, 1, 1, 2, 0, 0, 0, time.UTC)

func setZone(t *testing.T, f posFixture, zone string) {
	t.Helper()
	if _, err := f.pool.Exec(context.Background(), `UPDATE workspaces SET time_zone = $2 WHERE id = $1`, f.ws.ID, zone); err != nil {
		t.Fatal(err)
	}
}

func TestOnlineOrderTakesTheStoresDate(t *testing.T) {
	t.Setenv("APP_TIMEZONE", "America/New_York")
	f := newPOSFixture(t, "bizdate")
	ctx := context.Background()
	setZone(t, f, "America/Los_Angeles")
	suffix := fmt.Sprint(time.Now().UnixNano())
	slug := "bizdate-" + suffix
	if err := SaveStorefront(ctx, f.pool, f.ws.ID, Storefront{WorkspaceID: f.ws.ID, Slug: slug, DisplayName: "Dates", PickupAddress: "1 Main St", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	var tea int
	if err := f.pool.QueryRow(ctx, `INSERT INTO products (workspace_id, sku, name, price, cost, stock_quantity, status, online_published, online_pickup, online_price)
		VALUES ($1, 'TEA', 'Tea', 5, 2, 40, 'active', true, true, 5) RETURNING id`, f.ws.ID).Scan(&tea); err != nil {
		t.Fatal(err)
	}
	placed := 0
	place := func(at time.Time, want string) domain.Order {
		t.Helper()
		placed++
		o, err := CreateGuestPickup(ctx, f.pool, GuestPickup{WorkspaceID: f.ws.ID, Slug: slug, Name: "Ana Lee",
			Email: "ana-" + suffix + "@example.test", Phone: "555-0100", Token: fmt.Sprintf("business-date-token-%s-%d", suffix, placed),
			ExpectedCents: 500, UnitPrices: []int64{500}, Items: []domain.OrderItem{{ProductID: tea, Quantity: 1}}, Now: at})
		if err != nil {
			t.Fatal(err)
		}
		got, err := f.orders.Get(ctx, f.ws.ID, o.ID)
		if err != nil {
			t.Fatal(err)
		}
		if d := got.OrderDate.Format(time.DateOnly); d != want {
			t.Fatalf("order dated %s, want %s", d, want)
		}
		return got
	}

	day := time.Date(2025, 12, 31, 0, 0, 0, 0, time.UTC)
	flow := NewPickupWorkflowRepository(New(f.pool))
	invoices := NewInvoiceRepository(f.repos)
	actor := domain.User{ID: f.ws.CreatedBy}
	// A refund and a void that same evening are accepted.
	for _, kind := range []string{domain.SaleRefund, domain.SaleVoid} {
		o := place(newYearsEve, "2025-12-31")
		step := func(version int, action string) {
			t.Helper()
			a := PickupAction{Action: action, Version: version, EventKey: fmt.Sprintf("bd-%s-%d-%s", suffix, o.ID, action), Actor: actor, EstimateMinutes: 10}
			if _, err := flow.Transition(ctx, f.ws.ID, o.ID, a); err != nil {
				t.Fatalf("%s: %s: %v", kind, action, err)
			}
		}
		step(0, "accept")
		step(1, "prepare")
		step(2, "ready")
		inv, err := invoices.Create(ctx, f.ws.ID, o.ID, day, day)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := invoices.AddPayment(ctx, f.ws.ID, inv.ID, domain.InvoicePayment{PaidOn: day, Amount: 5, Method: domain.PayCard}, f.ws.CreatedBy); err != nil {
			t.Fatal(err)
		}
		step(3, "collect")
		r := domain.SaleReversal{Token: "bd-" + kind + "-" + suffix, Kind: kind, Date: day, Reason: "Same evening", Quote: true}
		if kind == domain.SaleRefund {
			r.Items = map[int]domain.ReturnItem{o.Items[0].ID: {Quantity: 1, Restock: true}}
		}
		q, err := f.orders.ReverseSale(ctx, f.ws.ID, o.ID, actor, r)
		if err != nil {
			t.Fatalf("%s quote: %v", kind, err)
		}
		r.Quote, r.Confirmation = false, q.Confirmation
		if _, err := f.orders.ReverseSale(ctx, f.ws.ID, o.ID, actor, r); err != nil {
			t.Fatalf("%s: %v", kind, err)
		}
	}

	// With no zone of its own the business takes the app's: 11:30 pm on
	// 31 December in New York.
	setZone(t, f, "")
	place(time.Date(2026, 1, 1, 4, 30, 0, 0, time.UTC), "2025-12-31")
}

func TestSupplierBillAndPaymentTakeTheBusinessDate(t *testing.T) {
	f := newPOFixture(t, "bizdatepo")
	ctx := context.Background()
	setZone(t, f.posFixture, "America/Los_Angeles")
	p := f.poProduct(t, "DATED", 0, 0, 0)
	po := f.order(t, p, 4, 500)
	if _, err := f.receive(po, 4, poKey("dated-recv"), f.actor); err != nil {
		t.Fatal(err)
	}
	bill, err := RecordSupplierBill(ctx, f.pool, f.ws.ID, po.ID, POBillInput{Cents: 1000, Key: poKey("dated-bill"), Now: newYearsEve}, f.actor)
	if err != nil {
		t.Fatal(err)
	}
	if d := bill.BilledOn.Format(time.DateOnly); d != "2025-12-31" {
		t.Fatalf("bill dated %s, want 2025-12-31", d)
	}
	accounts, err := PayAccounts(ctx, f.pool, f.ws.ID)
	if err != nil || len(accounts) == 0 {
		t.Fatalf("pay accounts: %v, %v", accounts, err)
	}
	pay := SupplierPayInput{BillID: bill.ID, Cents: 400, AccountID: accounts[0].ID, Key: poKey("dated-pay"), Now: newYearsEve}
	res, err := PaySupplierBill(ctx, f.pool, f.ws.ID, po.ID, pay, f.actor)
	if err != nil {
		t.Fatal(err)
	}
	var paidOn time.Time
	if err := f.pool.QueryRow(ctx, `SELECT entry_date FROM accounting_journals WHERE workspace_id = $1 AND id = $2`, f.ws.ID, res.JournalID).Scan(&paidOn); err != nil {
		t.Fatal(err)
	}
	if d := paidOn.Format(time.DateOnly); d != "2025-12-31" {
		t.Fatalf("payment dated %s, want 2025-12-31", d)
	}

	// Books closed through 31 December: that evening is still in the closed
	// period, although it is already January in UTC.
	if err := accounting.CloseBooks(ctx, f.pool, int64(f.ws.ID), int64(f.actor.ID), time.Date(2025, 12, 31, 0, 0, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	late := POBillInput{Cents: 500, Key: poKey("dated-closed"), Now: newYearsEve}
	if _, err := RecordSupplierBill(ctx, f.pool, f.ws.ID, po.ID, late, f.actor); !errors.Is(err, ErrBillPeriodClosed) {
		t.Fatalf("bill in the closed period = %v, want ErrBillPeriodClosed", err)
	}
	pay.Key = poKey("dated-closed-pay")
	if _, err := PaySupplierBill(ctx, f.pool, f.ws.ID, po.ID, pay, f.actor); !errors.Is(err, ErrPayPeriodClosed) {
		t.Fatalf("payment in the closed period = %v, want ErrPayPeriodClosed", err)
	}
}

// The same payment form sent before and after midnight pays once (#1354).
func TestSupplierPaymentSentAgainAfterMidnightPaysOnce(t *testing.T) {
	f := newPOFixture(t, "bizdatepayonce")
	ctx := context.Background()
	setZone(t, f.posFixture, "America/Los_Angeles")
	po := f.order(t, f.poProduct(t, "ONCE", 0, 0, 0), 4, 500)
	if _, err := f.receive(po, 4, poKey("once-recv"), f.actor); err != nil {
		t.Fatal(err)
	}
	bill, err := RecordSupplierBill(ctx, f.pool, f.ws.ID, po.ID, POBillInput{Cents: 2000, Key: poKey("once-bill"), Now: newYearsEve}, f.actor)
	if err != nil {
		t.Fatal(err)
	}
	accounts, err := PayAccounts(ctx, f.pool, f.ws.ID)
	if err != nil || len(accounts) == 0 {
		t.Fatalf("pay accounts: %v, %v", accounts, err)
	}
	payments := func() (n int, cents int64) {
		if err := f.pool.QueryRow(ctx, `SELECT count(DISTINCT j.id), COALESCE(sum(l.credit_cents), 0) FROM accounting_journals j JOIN accounting_lines l ON l.journal_id = j.id
			WHERE j.workspace_id = $1 AND j.description LIKE 'Vendor payment %'`, f.ws.ID).Scan(&n, &cents); err != nil {
			t.Fatal(err)
		}
		return n, cents
	}
	pay := SupplierPayInput{BillID: bill.ID, Cents: 400, AccountID: accounts[0].ID, Key: poKey("once-pay"), Now: newYearsEve}
	first, err := PaySupplierBill(ctx, f.pool, f.ws.ID, po.ID, pay, f.actor)
	if err != nil || first.Duplicate {
		t.Fatalf("first: %+v, %v", first, err)
	}
	pay.Now = newYearsEve.Add(24 * time.Hour)
	again, err := PaySupplierBill(ctx, f.pool, f.ws.ID, po.ID, pay, f.actor)
	if err != nil || !again.Duplicate || again.JournalID != first.JournalID {
		t.Fatalf("after midnight: %+v, %v", again, err)
	}
	// A different amount under the same form is refused, not dated anew.
	other := pay
	other.Cents = 500
	if _, err := PaySupplierBill(ctx, f.pool, f.ws.ID, po.ID, other, f.actor); !errors.Is(err, ErrPayKeyUsed) {
		t.Fatalf("another amount = %v, want ErrPayKeyUsed", err)
	}
	// Both at once, one on each side of midnight.
	var wg sync.WaitGroup
	results, key := make([]error, 8), poKey("once-race")
	for i := range results {
		in := pay
		in.Key, in.Now = key, newYearsEve.Add(time.Duration(i%2)*24*time.Hour)
		wg.Go(func() { _, results[i] = PaySupplierBill(ctx, f.pool, f.ws.ID, po.ID, in, f.actor) })
	}
	wg.Wait()
	for _, err := range results {
		if err != nil {
			t.Errorf("race: %v", err)
		}
	}
	if n, cents := payments(); n != 2 || cents != 800 {
		t.Fatalf("%d payments of %d cents, want 2 of 800", n, cents)
	}
}
