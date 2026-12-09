package repository

import (
	"context"
	"os"
	"testing"
	"time"

	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5/pgxpool"
)

func TestFinancialReconciliationFulfilledSales(t *testing.T) {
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
	a := newWorkspace(t, ctx, pool, "finance-a@example.test")
	b := newWorkspace(t, ctx, pool, "finance-b@example.test")
	repos := New(pool)
	day := time.Date(2026, 1, 15, 0, 0, 0, 0, time.UTC)
	for _, ws := range []int{a.ID, b.ID} {
		customer, err := NewCustomerRepository(repos).Create(ctx, domain.Customer{WorkspaceID: ws, Company: "Fixture", Status: "active"})
		if err != nil {
			t.Fatal(err)
		}
		product, err := NewProductRepository(repos).Create(ctx, domain.Product{WorkspaceID: ws, SKU: "FIX", Name: "Fixture", Category: "Grocery", Unit: "each", Price: 10, Cost: 4, StockQuantity: 100, Status: domain.ProductStatusActive}, domain.User{})
		if err != nil {
			t.Fatal(err)
		}
		for i, status := range []string{"fulfilled", "open", "cancelled"} {
			var id int
			err := pool.QueryRow(ctx, "INSERT INTO orders (workspace_id,number,customer_id,order_date,status,total,tax) VALUES ($1,$2,$3,$4,$5,22,2) RETURNING id", ws, i+1, customer.ID, day, status).Scan(&id)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := pool.Exec(ctx, "INSERT INTO order_items (order_id,product_id,sku,name,quantity,unit_price,line_total,unit_cost_snapshot,pack_units) VALUES ($1,$2,'FIX','Fixture',2,10,20,4,1)", id, product.ID); err != nil {
				t.Fatal(err)
			}
		}
	}
	// Partial collections include tax and must not be confused with revenue.
	if _, err := pool.Exec(ctx, `INSERT INTO invoices (workspace_id,number,order_id,issue_date,due_date,amount,amount_paid)
		SELECT workspace_id,1,id,order_date,order_date,22,7 FROM orders WHERE status='fulfilled'`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO invoice_payments (workspace_id,invoice_id,paid_on,amount,method)
		SELECT workspace_id,id,issue_date,7,'cash' FROM invoices`); err != nil {
		t.Fatal(err)
	}
	r := &dashboardRepository{repos: repos}
	business, err := r.Business(ctx, a.ID, day, day.AddDate(0, 0, -14), day.AddDate(0, -1, -14), day.AddDate(0, -1, 0))
	if err != nil {
		t.Fatal(err)
	}
	profit, err := r.Profit(ctx, a.ID, day, day)
	if err != nil {
		t.Fatal(err)
	}
	gross, ok := profit.GrossProfit()
	if business.SalesToday != 20 || business.SalesMonth != 20 || business.OrdersToday != 1 || business.OpenOrders != 1 || business.CollectedToday != 7 || business.Owed != 15 || profit.RevenueCents != 2000 || gross != 1200 || !ok {
		t.Fatalf("business=%+v profit=%+v gross=%d known=%v", business, profit, gross, ok)
	}
	entries, err := NewLedgerRepository(repos).List(ctx, a.ID, day, day)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Amount != 7 || entries[0].Kind != domain.LedgerIncome {
		t.Fatalf("cash ledger entries=%+v", entries)
	}
}
