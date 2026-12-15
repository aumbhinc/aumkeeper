package repository

import (
	"context"
	"os"
	"testing"
	"time"

	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5/pgxpool"
)

// The product page's profit uses the cost recorded on each sale line, less
// returns, for fulfilled orders of the one business only (#578).
func TestProductSalesProfitUsesRecordedCostAndReturns(t *testing.T) {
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
	ws := newWorkspace(t, ctx, pool, "profit-a@example.test")
	neighbor := newWorkspace(t, ctx, pool, "profit-b@example.test")
	actor := domain.User{ID: ws.CreatedBy}
	repos := New(pool)
	orders := NewOrderRepository(repos)
	products := NewProductRepository(repos)
	newProduct := func(workspace int, sku string, price, cost float64) domain.Product {
		t.Helper()
		p, err := products.Create(ctx, domain.Product{
			WorkspaceID: workspace, SKU: sku, Name: sku, Unit: "each", Price: price, Cost: cost,
			StockQuantity: 100, Status: domain.ProductStatusActive,
		}, domain.User{ID: actor.ID})
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	item := newProduct(ws.ID, "ITEM", 5, 2)
	other := newProduct(neighbor.ID, "ITEM", 5, 2)

	sold := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	returned := sold.AddDate(0, 0, 1)
	since := sold.AddDate(0, 0, -29)
	sell := func(workspace int, p domain.Product, qty int, user domain.User) domain.Order {
		t.Helper()
		o, err := orders.CreateSale(ctx, domain.Order{
			WorkspaceID: workspace, WalkIn: true, OrderDate: sold, Status: domain.OrderStatusOpen, CreatedBy: user,
			Items: []domain.OrderItem{{ProductID: p.ID, Quantity: qty}},
		}, []domain.InvoicePayment{{Amount: float64(5 * qty), Method: domain.PayCash}}, user.ID, sold)
		if err != nil {
			t.Fatal(err)
		}
		return o
	}
	o := sell(ws.ID, item, 10, actor)
	// CreateSale does not set the line ids on what it returns: read them back.
	if o, err = orders.Get(ctx, ws.ID, o.ID); err != nil || len(o.Items) != 1 {
		t.Fatalf("read the sale back: %+v %v", o, err)
	}
	sell(neighbor.ID, other, 7, domain.User{ID: neighbor.CreatedBy})

	// An open (unfulfilled) order and an order before the period never count.
	buyer, err := NewCustomerRepository(repos).Create(ctx, domain.Customer{WorkspaceID: ws.ID, Company: "Fixture", Status: "active"})
	if err != nil {
		t.Fatal(err)
	}
	customer := buyer.ID
	extra := func(number int, date time.Time, status string, cost *float64) {
		t.Helper()
		var id int
		if err := pool.QueryRow(ctx, `INSERT INTO orders (workspace_id,number,customer_id,order_date,status,subtotal,discount,total,tax)
			VALUES ($1,$2,$3,$4,$5,5,0,5,0) RETURNING id`, ws.ID, number, customer, date, status).Scan(&id); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `INSERT INTO order_items (order_id,product_id,sku,name,quantity,unit_price,discount,line_total,unit_cost_snapshot,pack_units)
			VALUES ($1,$2,'ITEM','ITEM',1,5,0,5,$3,1)`, id, item.ID, cost); err != nil {
			t.Fatal(err)
		}
	}
	two := 2.0
	extra(9001, sold, "open", &two)
	extra(9002, since.AddDate(0, 0, -1), "fulfilled", &two)

	profit := func(workspace, product int) domain.ProductSales {
		t.Helper()
		s, err := products.Sales(ctx, workspace, product, since)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	// 10 sold at $5 with a recorded cost of $2: $30 profit.
	if s := profit(ws.ID, item.ID); s.RevenueCents != 5000 || s.CostCents != 2000 || s.ProfitCents != 3000 || s.MissingCost != 0 {
		t.Fatalf("after the sale: %+v", s)
	}

	// The cost changes after the sale: past profit does not move.
	if _, err := pool.Exec(ctx, "UPDATE products SET cost = 4 WHERE id = $1", item.ID); err != nil {
		t.Fatal(err)
	}
	if s := profit(ws.ID, item.ID); s.ProfitCents != 3000 {
		t.Fatalf("after a cost change: %+v", s)
	}

	// Returning 4 restocked units takes back $20 of revenue and $8 of the
	// recorded cost: $18 profit. One more return of 3 in a second step keeps
	// the share exact.
	refund := func(token string, qty int, restock bool) {
		t.Helper()
		r := domain.SaleReversal{
			Token: token, Date: returned, Kind: domain.SaleRefund, Reason: "Returned", Quote: true,
			Items: map[int]domain.ReturnItem{o.Items[0].ID: {Quantity: qty, Restock: restock}},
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
	refund("first", 4, true)
	if s := profit(ws.ID, item.ID); s.RevenueCents != 3000 || s.CostCents != 1200 || s.ProfitCents != 1800 {
		t.Fatalf("after a return: %+v", s)
	}
	// Damaged units come back with no cost: the revenue goes, the cost stays.
	refund("second", 3, false)
	if s := profit(ws.ID, item.ID); s.RevenueCents != 1500 || s.CostCents != 1200 || s.ProfitCents != 300 {
		t.Fatalf("after a damaged return: %+v", s)
	}

	// Another business's sales never count, in either direction.
	if s := profit(neighbor.ID, other.ID); s.ProfitCents != 2100 {
		t.Fatalf("neighbor profit: %+v", s)
	}
	if s := profit(neighbor.ID, item.ID); s != (domain.ProductSales{Units: 0}) {
		t.Fatalf("neighbor read another business's product: %+v", s)
	}

	// A sold line with no recorded cost makes the profit unknown, not a
	// guess from today's cost.
	extra(9003, sold, "fulfilled", nil)
	if s := profit(ws.ID, item.ID); s.MissingCost != 1 {
		t.Fatalf("missing cost not flagged: %+v", s)
	}
}
