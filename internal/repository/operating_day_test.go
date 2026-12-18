package repository

import (
	"context"
	"fmt"
	"math"
	"strconv"
	"testing"
	"time"

	"aumkeeper/internal/domain"
)

// TestOperatingDayPicayuneGMart is the #1100 acceptance day, run on test
// records in the test database only: a convenience store receives a
// delivery, sells at the counter and online, records an expense, and the
// owner reads one daily report. It checks that the report's figures agree
// with the records behind them (financial consistency), that every
// product's stock equals its movements (inventory accuracy), that the
// books balance, and that the exceptions name the things that need a
// person. It logs how many separate pages the report replaces.
func TestOperatingDayPicayuneGMart(t *testing.T) {
	f := newPOFixture(t, "picayune")
	ctx := context.Background()
	pool := f.pool
	today := time.Now().UTC().Truncate(24 * time.Hour)
	suffix := strconv.FormatInt(time.Now().UnixNano(), 36)
	if _, err := pool.Exec(ctx, `UPDATE workspaces SET name = 'Picayune G Mart (test)' WHERE id = $1`, f.ws.ID); err != nil {
		t.Fatal(err)
	}
	if err := f.orders.SetTaxRate(ctx, f.ws.ID, 0); err != nil {
		t.Fatal(err)
	}
	slug := "picayune-" + suffix
	if err := SaveStorefront(ctx, pool, f.ws.ID, Storefront{WorkspaceID: f.ws.ID, Slug: slug, DisplayName: "Picayune G Mart (test)", PickupAddress: "1 Test St", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	product := func(sku, name string, price, cost float64, stock, reorder int, online bool) domain.Product {
		t.Helper()
		// Create records the opening stock as a movement.
		p, err := NewProductRepository(f.repos).Create(ctx, domain.Product{
			WorkspaceID: f.ws.ID, SKU: sku, Name: name, Unit: "each", Price: price, Cost: cost,
			StockQuantity: stock, ReorderLevel: reorder, Status: domain.ProductStatusActive,
		}, f.actor)
		if err != nil {
			t.Fatal(err)
		}
		if online {
			if _, err := pool.Exec(ctx, `UPDATE products SET online_published = true, online_pickup = true, online_price = price WHERE id = $1`, p.ID); err != nil {
				t.Fatal(err)
			}
		}
		return p
	}
	milk := product("MILK", "Milk 1 gal", 3.99, 2.50, 4, 6, false)
	bread := product("BREAD", "White bread", 2.49, 1.20, 20, 5, false)
	ice := product("ICE", "Bag of ice", 1.50, 1.80, 30, 0, false)
	eggs := product("EGGS", "Eggs dozen", 3.50, 2.00, 12, 4, true)

	// 7:00 Delivery: 24 gallons of milk ordered at $2.50 and received.
	po := f.order(t, milk, 24, 250)
	if _, err := f.receive(po, 24, poKey("picayune-milk"), f.actor); err != nil {
		t.Fatalf("receive milk: %v", err)
	}
	f.agree(t, milk, po, "after delivery")

	// Counter sales through the day.
	sale := func(token string, items []domain.OrderItem, pays []domain.InvoicePayment) {
		t.Helper()
		if _, err := f.orders.CreateSale(ctx, domain.Order{WorkspaceID: f.ws.ID, OrderDate: today, CreatedBy: f.actor, Status: domain.OrderStatusOpen,
			WalkIn: true, ClientToken: token + "-" + suffix, Items: items}, pays, f.actor.ID, today); err != nil {
			t.Fatalf("counter sale %s: %v", token, err)
		}
	}
	sale("counter-1", []domain.OrderItem{{ProductID: milk.ID, Quantity: 3}, {ProductID: bread.ID, Quantity: 2}}, // 11.97 + 4.98
		[]domain.InvoicePayment{{Amount: 16.95, Method: domain.PayCash}})
	sale("counter-2", []domain.OrderItem{{ProductID: ice.ID, Quantity: 4}}, // 6.00, below cost
		[]domain.InvoicePayment{{Amount: 6, Method: domain.PayCard}})
	sale("counter-3", []domain.OrderItem{{ProductID: milk.ID, Quantity: 2}, {ProductID: eggs.ID, Quantity: 1}}, // 7.98 + 3.50
		[]domain.InvoicePayment{{Amount: 5, Method: domain.PayCash}, {Amount: 6.48, Method: domain.PayCard}})

	// An online pickup order for two dozen eggs: prepared, paid by card
	// and collected.
	flow := NewPickupWorkflowRepository(New(pool))
	placed := 0
	place := func() domain.Order {
		t.Helper()
		placed++
		o, err := CreateGuestPickup(ctx, pool, GuestPickup{WorkspaceID: f.ws.ID, Slug: slug, Name: "Test Customer",
			Email: "picayune-" + suffix + "@example.test", Phone: "555-0100", Token: fmt.Sprintf("picayune-order-token-%s-%03d", suffix, placed),
			ExpectedCents: 700, UnitPrices: []int64{350}, Items: []domain.OrderItem{{ProductID: eggs.ID, Quantity: 2}}})
		if err != nil {
			t.Fatalf("online order: %v", err)
		}
		return o
	}
	online := place()
	for v, action := range []string{"accept", "prepare", "ready"} {
		a := PickupAction{Action: action, Version: v, EventKey: fmt.Sprintf("picayune-%s-%d-%s", suffix, online.ID, action), Actor: f.actor, EstimateMinutes: 10}
		if _, err := flow.Transition(ctx, f.ws.ID, online.ID, a); err != nil {
			t.Fatalf("online order %s: %v", action, err)
		}
	}
	invoices := NewInvoiceRepository(f.repos)
	inv, err := invoices.Create(ctx, f.ws.ID, online.ID, today, today)
	if err != nil {
		t.Fatalf("invoice online order: %v", err)
	}
	if _, err := invoices.AddPayment(ctx, f.ws.ID, inv.ID, domain.InvoicePayment{PaidOn: today, Amount: 7, Method: domain.PayCard}, f.ws.CreatedBy); err != nil {
		t.Fatalf("pay online order: %v", err)
	}
	if _, err := flow.Transition(ctx, f.ws.ID, online.ID, PickupAction{Action: "collect", Version: 3, EventKey: "picayune-collect-" + suffix, Actor: f.actor}); err != nil {
		t.Fatalf("collect online order: %v", err)
	}
	// A second online order comes in and nobody starts it.
	waiting := place()

	// An expense: shopping bags, $12.00.
	if _, err := NewLedgerRepository(f.repos).Create(ctx, domain.LedgerEntry{WorkspaceID: f.ws.ID, Date: today,
		Kind: "expense", Category: "Supplies", Description: "Shopping bags", Amount: 12}, f.ws.CreatedBy); err != nil {
		t.Fatalf("expense: %v", err)
	}

	// Closing: the owner reads the daily report three hours later.
	now := time.Now().Add(3 * time.Hour)
	rep, err := NewDailyReportRepository(f.repos).Read(ctx, f.ws.ID, DailyReportScope{
		Today: today, Yesterday: today.AddDate(0, 0, -1), Start: today, End: today.AddDate(0, 0, 1), Now: now,
	})
	if err != nil {
		t.Fatalf("daily report: %v", err)
	}

	// Financial consistency: the report agrees with the documents.
	const counter, onlineSales = 16.95 + 6 + 11.48, 7.0
	near := func(a, b float64) bool { return math.Abs(a-b) < 0.005 }
	if !near(rep.CounterSales, counter) || !near(rep.OnlineSales, onlineSales) || !near(rep.SalesToday, counter+onlineSales) {
		t.Errorf("sales: counter %v online %v total %v, want %v %v %v", rep.CounterSales, rep.OnlineSales, rep.SalesToday, counter, onlineSales, counter+onlineSales)
	}
	if rep.OrdersToday != 4 {
		t.Errorf("orders today %d, want 4", rep.OrdersToday)
	}
	if !near(rep.CollectedToday, rep.SalesToday) {
		t.Errorf("collected %v, sold %v: every sale was paid in full", rep.CollectedToday, rep.SalesToday)
	}
	var invoiced, tendered float64
	if err := pool.QueryRow(ctx, `SELECT COALESCE(SUM(amount), 0)::float8 FROM invoices WHERE workspace_id = $1 AND status <> 'void'`, f.ws.ID).Scan(&invoiced); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `SELECT COALESCE(SUM(amount), 0)::float8 FROM invoice_payments WHERE workspace_id = $1`, f.ws.ID).Scan(&tendered); err != nil {
		t.Fatal(err)
	}
	if !near(invoiced, rep.SalesToday) || !near(tendered, rep.CollectedToday) {
		t.Errorf("invoices %v and payments %v do not match the report's sales %v and collections %v", invoiced, tendered, rep.SalesToday, rep.CollectedToday)
	}
	// Cost of what sold: 5 milk at 2.50, 2 bread at 1.20, 4 ice at 1.80,
	// 3 eggs at 2.00.
	cogs := 5*2.50 + 2*1.20 + 4*1.80 + 3*2.00
	if !rep.GrossProfitKnown || !near(rep.GrossProfit, counter+onlineSales-cogs) {
		t.Errorf("gross profit %v known %v, want %v", rep.GrossProfit, rep.GrossProfitKnown, counter+onlineSales-cogs)
	}
	if !near(rep.ExpensesToday, 12) {
		t.Errorf("expenses %v, want 12", rep.ExpensesToday)
	}
	if net, ok := rep.EstimatedNet(); !ok || !near(net, counter+onlineSales-cogs-12) {
		t.Errorf("estimated net %v %v", net, ok)
	}
	f.checkBooksBalance(t, f.ws, "end of day")

	// Inventory accuracy: every product's stock is the sum of its
	// movements, and the report's stock value is stock times cost.
	if n := f.count(t, `SELECT count(*) FROM products p WHERE p.workspace_id = $1
		AND p.stock_quantity <> COALESCE((SELECT SUM(change) FROM stock_movements m WHERE m.product_id = p.id), 0)`, f.ws.ID); n != 0 {
		t.Errorf("%d products have stock that differs from their movements", n)
	}
	wantStock := map[int]int{milk.ID: 4 + 24 - 5, bread.ID: 18, ice.ID: 26, eggs.ID: 12 - 1 - 2 - 2}
	var value float64
	for id, want := range wantStock {
		p, err := NewProductRepository(f.repos).Get(ctx, f.ws.ID, id)
		if err != nil {
			t.Fatal(err)
		}
		if p.StockQuantity != want {
			t.Errorf("%s stock %d, want %d", p.Name, p.StockQuantity, want)
		}
		value += float64(p.StockQuantity) * p.Cost
	}
	if !near(rep.InventoryCost, value) {
		t.Errorf("inventory at cost %v, want %v", rep.InventoryCost, value)
	}

	// Exceptions: ice sells below cost, an online order waits, and nothing
	// else is raised on a healthy day.
	kinds := map[string][]string{}
	for _, e := range rep.Exceptions {
		kinds[e.Kind] = append(kinds[e.Kind], e.Title)
	}
	if got := kinds[domain.ExceptionBelowCost]; len(got) != 1 || got[0] != "Bag of ice" {
		t.Errorf("below cost: %v, want Bag of ice", got)
	}
	if got := kinds[domain.ExceptionPickupWaiting]; len(got) != 1 || got[0] != fmt.Sprintf("Pickup ORD-%04d", waiting.Number) {
		t.Errorf("waiting pickups: %v, want ORD-%04d", got, waiting.Number)
	}
	if len(rep.Exceptions) != 2 {
		t.Errorf("exceptions: %+v, want exactly two", rep.Exceptions)
	}
	if rep.PickupsWaiting != 1 || rep.PickupsReady != 0 || rep.OpenCounterOrders != 0 {
		t.Errorf("open work: waiting %d ready %d counter %d", rep.PickupsWaiting, rep.PickupsReady, rep.OpenCounterOrders)
	}

	// Owner time: the figures on this one page otherwise come from the
	// executive report, the ledger, the products list, the purchasing page,
	// the pickup queue, the orders list, the timesheet and the decisions
	// page, and the exceptions from reading every product's stock, cost
	// and sales.
	const pagesReplaced = 8
	t.Logf("Picayune G Mart (test) day: sales $%.2f (counter $%.2f, online $%.2f), gross profit $%.2f, expenses $%.2f, inventory $%.2f at cost; %d exceptions from %d products and %d orders; one page in place of %d",
		rep.SalesToday, rep.CounterSales, rep.OnlineSales, rep.GrossProfit, rep.ExpensesToday, rep.InventoryCost, len(rep.Exceptions), len(wantStock), 5, pagesReplaced)
}
