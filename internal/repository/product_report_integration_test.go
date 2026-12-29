package repository

import (
	"context"
	"math"
	"os"
	"testing"
	"time"

	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5/pgxpool"
)

// The products report's totals are the executive report's sales and gross
// profit for the same dates (#1653): with an order discount, tax, a pack
// sale, a partial refund in a later period, a line with no recorded cost and
// a second channel.
func TestProductReportAgreesWithExecutive(t *testing.T) {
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
	if _, err := pool.Exec(ctx, "TRUNCATE users, workspaces RESTART IDENTITY CASCADE"); err != nil {
		t.Fatal(err)
	}
	ws := newWorkspace(t, ctx, pool, "report-a@example.test")
	other := newWorkspace(t, ctx, pool, "report-b@example.test")
	actor := domain.User{ID: ws.CreatedBy}
	repos := New(pool)
	orders := NewOrderRepository(repos)
	products := NewProductRepository(repos)
	reports := NewReportRepository(repos)
	product := func(sku string, price, cost float64) domain.Product {
		t.Helper()
		p, err := products.Create(ctx, domain.Product{
			WorkspaceID: ws.ID, SKU: sku, Name: sku, Unit: "each", Price: price, Cost: cost,
			StockQuantity: 100, Status: domain.ProductStatusActive,
		}, actor)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	a, b, c := product("ITEM-A", 10, 6), product("ITEM-B", 5, 2), product("NO-COST", 4, 0)
	pack, err := products.SavePack(ctx, ws.ID, a.ID, domain.Pack{Name: "Case", Units: 12, Price: 100, Active: true}, actor, "Added a case")
	if err != nil {
		t.Fatal(err)
	}
	if err := orders.SetTaxRate(ctx, ws.ID, actor.ID, 7); err != nil {
		t.Fatal(err)
	}
	d := func(day int) time.Time { return time.Date(2026, 12, day, 0, 0, 0, 0, time.UTC) }
	sell := func(date time.Time, discount float64, items ...domain.OrderItem) domain.Order {
		t.Helper()
		o, err := orders.Create(ctx, domain.Order{
			WorkspaceID: ws.ID, WalkIn: true, OrderDate: date, Status: domain.OrderStatusOpen, CreatedBy: actor,
			OrderDiscount: domain.Discount{Amount: discount}, Items: items,
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := orders.SetStatus(ctx, ws.ID, o.ID, domain.OrderStatusFulfilled); err != nil {
			t.Fatal(err)
		}
		return o
	}
	// Day 1: two singles of A with a $2 line discount, a case of A and one B,
	// with $3 off the order. Sold at the counter and paid, so it can be refunded.
	first, err := orders.CreateSale(ctx, domain.Order{
		WorkspaceID: ws.ID, WalkIn: true, OrderDate: d(1), Status: domain.OrderStatusOpen, CreatedBy: actor,
		OrderDiscount: domain.Discount{Amount: 3},
		Items: []domain.OrderItem{
			{ProductID: a.ID, Quantity: 2, LineDiscount: domain.Discount{Amount: 2}},
			{ProductID: a.ID, Quantity: 1, PackID: pack.ID},
			{ProductID: b.ID, Quantity: 1},
		},
	}, []domain.InvoicePayment{{Amount: 128.40, Method: domain.PayCash}}, actor.ID, d(1))
	if err != nil {
		t.Fatal(err)
	}
	if first, err = orders.Get(ctx, ws.ID, first.ID); err != nil {
		t.Fatal(err)
	}
	// Day 2: an online order with a product that has no cost.
	second := sell(d(2), 0, domain.OrderItem{ProductID: c.ID, Quantity: 1}, domain.OrderItem{ProductID: b.ID, Quantity: 2})
	if _, err := pool.Exec(ctx, "UPDATE orders SET channel = 'online_pickup' WHERE id = $1", second.ID); err != nil {
		t.Fatal(err)
	}
	// Day 3: one single of A comes back.
	refund := domain.SaleReversal{
		Token: "back", Date: d(3), Kind: domain.SaleRefund, Reason: "Returned one", Quote: true,
		Items: map[int]domain.ReturnItem{first.Items[0].ID: {Quantity: 1, Restock: true}},
	}
	quote, err := orders.ReverseSale(ctx, ws.ID, first.ID, actor, refund)
	if err != nil {
		t.Fatal(err)
	}
	refund.Quote, refund.Confirmation = false, quote.Confirmation
	if _, err := orders.ReverseSale(ctx, ws.ID, first.ID, actor, refund); err != nil {
		t.Fatal(err)
	}
	// Today's costs are not what was recorded.
	if _, err := pool.Exec(ctx, "UPDATE products SET cost = 99 WHERE workspace_id = $1", ws.ID); err != nil {
		t.Fatal(err)
	}

	cents := func(v float64) int64 { return int64(math.Round(v * 100)) }
	agree := func(label string, from, to time.Time) (domain.ProductReport, map[int]domain.ProductReportRow) {
		t.Helper()
		want, err := reports.Executive(ctx, ws.ID, from, to, to, from, to.AddDate(0, 0, 1))
		if err != nil {
			t.Fatal(err)
		}
		got, err := reports.ProductReport(ctx, ws.ID, from, to, "")
		if err != nil {
			t.Fatal(err)
		}
		rows := map[int]domain.ProductReportRow{}
		var sales int64
		for _, r := range got.Rows {
			rows[r.ProductID] = r
			sales += r.SalesCents
		}
		if sales != cents(want.Sales) || got.Total.SalesCents != cents(want.Sales) {
			t.Fatalf("%s: sales: rows %d, total %d, executive %d", label, sales, got.Total.SalesCents, cents(want.Sales))
		}
		profit, known := got.Total.Profit()
		if known != want.GrossProfitKnown || (known && profit != cents(want.GrossProfit)) {
			t.Fatalf("%s: gross profit %d (known %v), executive %d (known %v)", label, profit, known, cents(want.GrossProfit), want.GrossProfitKnown)
		}
		// A sale and its own return in one range are one sale here; the
		// executive report counts both.
		missing := int(want.MissingSalesCosts + want.MissingReturnCosts)
		if got.MissingCostSales > missing || (missing > 0) != (got.MissingCostSales > 0) {
			t.Fatalf("%s: missing sales %d, executive %d + %d", label, got.MissingCostSales, want.MissingSalesCosts, want.MissingReturnCosts)
		}
		return got, rows
	}

	_, rows := agree("sale day", d(1), d(1))
	// A: 2 singles + a case of 12 = 14 units, 14 × $6 of recorded cost.
	if r := rows[a.ID]; r.Units != 14 || r.CostCents != 8400 || !r.CostKnown {
		t.Fatalf("pack units and cost: %+v", r)
	}

	got, rows := agree("refund day alone", d(3), d(3))
	if r := rows[a.ID]; len(got.Rows) != 1 || r.Units != -1 || r.SalesCents >= 0 || r.CostCents != -600 {
		t.Fatalf("a later refund lands on its own day: %+v", got.Rows)
	}

	got, rows = agree("all days", d(1), d(3))
	if r := rows[c.ID]; r.CostKnown || r.CostCents != 0 || r.Units != 1 || r.SalesCents != 400 {
		t.Fatalf("unknown cost: %+v", r)
	}
	if _, ok := rows[c.ID].Profit(); ok {
		t.Fatal("profit given for an unknown cost")
	}
	if r := rows[a.ID]; r.Units != 13 || !r.CostKnown || r.CostCents != 7800 {
		t.Fatalf("A after the refund: %+v", r)
	}
	if got.MissingCostProducts != 1 || got.MissingCostSalesCents != 400 || got.MissingCostSales != 1 || got.Total.CostKnown {
		t.Fatalf("missing-cost summary: %+v", got)
	}

	// The executive report's top products count the case in units. The case
	// is its own entry there, by the name recorded on the line.
	summary, err := reports.Executive(ctx, ws.ID, d(1), d(1), d(1), d(1), d(2))
	if err != nil {
		t.Fatal(err)
	}
	if top := summary.TopProducts[0]; top.Name != "ITEM-A — Case" || top.Quantity != 12 {
		t.Fatalf("top product units: %+v", summary.TopProducts)
	}

	// Each channel alone, adding up to both.
	counter, err := reports.ProductReport(ctx, ws.ID, d(1), d(3), domain.OrderChannelCounter)
	if err != nil {
		t.Fatal(err)
	}
	online, err := reports.ProductReport(ctx, ws.ID, d(1), d(3), domain.OrderChannelOnlinePickup)
	if err != nil {
		t.Fatal(err)
	}
	if len(counter.Rows) != 2 || !counter.Total.CostKnown || len(online.Rows) != 2 || online.MissingCostProducts != 1 ||
		counter.Total.SalesCents+online.Total.SalesCents != got.Total.SalesCents {
		t.Fatalf("channels: counter %+v, online %+v", counter, online)
	}

	// An old order with no lines is still in the sales total.
	if _, err := pool.Exec(ctx, `INSERT INTO orders (workspace_id, customer_id, number, order_date, status, subtotal, total)
		SELECT workspace_id, customer_id, 900, $2, 'fulfilled', 12.34, 12.34 FROM orders WHERE id = $1`, first.ID, d(4)); err != nil {
		t.Fatal(err)
	}
	_, rows = agree("order without lines", d(4), d(4))
	if r := rows[0]; r.SalesCents != 1234 || r.CostKnown {
		t.Fatalf("order without lines: %+v", r)
	}
	// It is not a product, but its cost is still missing.
	lineless, _ := agree("order without lines again", d(4), d(4))
	if lineless.Products() != 0 || lineless.MissingCostProducts != 0 || !lineless.MissingCostUnlisted ||
		lineless.MissingCostSalesCents != 1234 || lineless.Total.CostKnown {
		t.Fatalf("order without lines summary: %+v", lineless)
	}

	// Sales value without a cost is net of returns, restocked or not: a sale
	// voided the same day, and one of two damaged units refunded.
	paid := func(day, qty int, amount float64) domain.Order {
		t.Helper()
		o, err := orders.CreateSale(ctx, domain.Order{
			WorkspaceID: ws.ID, WalkIn: true, OrderDate: d(day), Status: domain.OrderStatusOpen, CreatedBy: actor,
			Items: []domain.OrderItem{{ProductID: c.ID, Quantity: qty}},
		}, []domain.InvoicePayment{{Amount: amount, Method: domain.PayCash}}, actor.ID, d(day))
		if err != nil {
			t.Fatal(err)
		}
		if o, err = orders.Get(ctx, ws.ID, o.ID); err != nil {
			t.Fatal(err)
		}
		return o
	}
	reverse := func(o domain.Order, r domain.SaleReversal) {
		t.Helper()
		r.Quote = true
		q, err := orders.ReverseSale(ctx, ws.ID, o.ID, actor, r)
		if err != nil {
			t.Fatal(err)
		}
		r.Quote, r.Confirmation = false, q.Confirmation
		if _, err := orders.ReverseSale(ctx, ws.ID, o.ID, actor, r); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := pool.Exec(ctx, "UPDATE products SET cost = 0 WHERE id = $1", c.ID); err != nil {
		t.Fatal(err)
	}
	voided := paid(5, 1, 4.28)
	reverse(voided, domain.SaleReversal{Token: "void", Date: d(5), Kind: domain.SaleVoid, Reason: "Mistake"})
	got, _ = agree("voided the same day", d(5), d(5))
	if got.MissingCostSalesCents != 0 || got.Total.SalesCents != 0 || got.MissingCostProducts != 1 {
		t.Fatalf("voided sale without a cost: %+v", got)
	}
	damaged := paid(6, 2, 8.56)
	reverse(damaged, domain.SaleReversal{
		Token: "damaged", Date: d(6), Kind: domain.SaleRefund, Reason: "Broken",
		Items: map[int]domain.ReturnItem{damaged.Items[0].ID: {Quantity: 1}},
	})
	got, _ = agree("damaged return", d(6), d(6))
	if got.MissingCostSalesCents != 400 || got.Total.SalesCents != 400 {
		t.Fatalf("damaged return without a cost: %+v", got)
	}

	neighbor, err := reports.ProductReport(ctx, other.ID, d(1), d(4), "")
	if err != nil {
		t.Fatal(err)
	}
	if len(neighbor.Rows) != 0 || neighbor.Total.SalesCents != 0 || neighbor.MissingCostSales != 0 {
		t.Fatalf("another business sees: %+v", neighbor)
	}
}
