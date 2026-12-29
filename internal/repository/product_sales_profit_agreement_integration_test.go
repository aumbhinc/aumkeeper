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

// The product page and the executive report's top products give a product the
// same revenue for the same period, including its share of an order-level
// discount and every cent of several partial returns (#578).
func TestProductSalesProfitAgreesWithExecutiveTopProducts(t *testing.T) {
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
	ws := newWorkspace(t, ctx, pool, "agree-a@example.test")
	actor := domain.User{ID: ws.CreatedBy}
	repos := New(pool)
	orders := NewOrderRepository(repos)
	products := NewProductRepository(repos)
	product := func(sku string, price, cost float64) domain.Product {
		t.Helper()
		p, err := products.Create(ctx, domain.Product{
			WorkspaceID: ws.ID, SKU: sku, Name: sku, Unit: "each", Price: price, Cost: cost,
			StockQuantity: 20, Status: domain.ProductStatusActive,
		}, actor)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	a, b := product("ITEM-A", 10, 6), product("ITEM-B", 5, 2)
	sold := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	returned := sold.AddDate(0, 0, 1)
	later := returned.AddDate(0, 0, 1)
	if err := setTestRate(ctx, orders, ws.ID, 7); err != nil {
		t.Fatal(err)
	}
	// Same sale as the financial reconciliation test: a $3 order discount, a
	// $2 line discount and 7% tax, so the lines carry unequal cent shares.
	o, err := orders.CreateSale(ctx, domain.Order{
		WorkspaceID: ws.ID, WalkIn: true, OrderDate: sold, Status: domain.OrderStatusOpen, CreatedBy: actor,
		OrderDiscount: domain.Discount{Amount: 3},
		Items: []domain.OrderItem{
			{ProductID: a.ID, Quantity: 2, LineDiscount: domain.Discount{Amount: 2}},
			{ProductID: b.ID, Quantity: 1},
		},
	}, []domain.InvoicePayment{{Amount: 12, Method: domain.PayCash}, {Amount: 9.40, Method: domain.PayCard}}, actor.ID, sold)
	if err != nil {
		t.Fatal(err)
	}
	if o, err = orders.Get(ctx, ws.ID, o.ID); err != nil || len(o.Items) != 2 {
		t.Fatalf("read the sale back: %+v %v", o, err)
	}
	// Today's cost differs from the cost recorded on the sale.
	if _, err := pool.Exec(ctx, "UPDATE products SET cost = 99 WHERE id IN ($1, $2)", a.ID, b.ID); err != nil {
		t.Fatal(err)
	}
	refund := func(token string, date time.Time) {
		t.Helper()
		r := domain.SaleReversal{
			Token: token, Date: date, Kind: domain.SaleRefund, Reason: "Returned one item", Quote: true,
			Items: map[int]domain.ReturnItem{o.Items[0].ID: {Quantity: 1, Restock: true}},
		}
		quote, err := orders.ReverseSale(ctx, ws.ID, o.ID, actor, r)
		if err != nil {
			t.Fatal(err)
		}
		r.Quote, r.Confirmation = false, quote.Confirmation
		if _, err := orders.ReverseSale(ctx, ws.ID, o.ID, actor, r); err != nil {
			t.Fatal(err)
		}
	}
	// Both views for one period: the executive report's amount for the
	// product, and the product page's revenue in cents.
	agree := func(label string, from, to time.Time, product domain.Product, wantCents int64) domain.ProductSales {
		t.Helper()
		summary, err := NewReportRepository(repos).Executive(ctx, ws.ID, from, to, to, from, to.AddDate(0, 0, 1))
		if err != nil {
			t.Fatal(err)
		}
		var reported int64 = math.MinInt64
		for _, top := range summary.TopProducts {
			if top.Name == product.SKU {
				reported = int64(math.Round(top.Amount * 100))
			}
		}
		page, err := products.Sales(ctx, ws.ID, product.ID, from)
		if err != nil {
			t.Fatal(err)
		}
		if reported != wantCents || page.RevenueCents != wantCents {
			t.Fatalf("%s: executive report %d cents, product page %d cents, want %d", label, reported, page.RevenueCents, wantCents)
		}
		return page
	}
	// The page counts everything from the start of its period to today, so
	// each stage is compared as it stands: the report's range ends on the
	// latest day with activity.
	// A: line $18 of the $23 subtotal takes 1565 of the $20.00 net sales
	// after the order discount; B takes 435.
	agree("sale day, product B", sold, sold, b, 435)
	if p := agree("sale day, product A", sold, sold, a, 1565); p.CostCents != 1200 || p.ProfitCents != 365 {
		t.Fatalf("sale day cost of A: %+v", p)
	}
	// One unit of A comes back: 782 cents of revenue and $6 of recorded cost.
	refund("first", returned)
	if p := agree("first return, product A", sold, returned, a, 783); p.CostCents != 600 || p.ProfitCents != 183 {
		t.Fatalf("first return cost of A: %+v", p)
	}
	agree("first return alone, product A", returned, returned, a, -782)
	// The last unit takes the remaining 783: no cent lost or invented.
	refund("second", later)
	agree("second return alone, product A", later, later, a, -783)
	if p := agree("all returns, product A", sold, later, a, 0); p.CostCents != 0 || p.ProfitCents != 0 || p.MissingCost != 0 {
		t.Fatalf("fully returned line: %+v", p)
	}
	agree("all returns, product B", sold, later, b, 435)
}
