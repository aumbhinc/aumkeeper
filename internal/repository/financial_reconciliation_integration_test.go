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
			err := pool.QueryRow(ctx, "INSERT INTO orders (workspace_id,number,customer_id,order_date,status,subtotal,discount,total,tax) VALUES ($1,$2,$3,$4,$5,24,4,22,2) RETURNING id", ws, i+1, customer.ID, day, status).Scan(&id)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := pool.Exec(ctx, "INSERT INTO order_items (order_id,product_id,sku,name,quantity,unit_price,discount,line_total,unit_cost_snapshot,pack_units) VALUES ($1,$2,'FIX','Fixture',2,15,6,24,4,1)", id, product.ID); err != nil {
				t.Fatal(err)
			}
		}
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
	if len(business.Last7) != 7 || business.Last7[6].Amount != 20 {
		t.Fatalf("daily sales: %+v", business.Last7)
	}
	if business.SalesToday != 20 || business.SalesMonth != 20 || business.OrdersToday != 1 || business.OpenOrders != 1 || profit.RevenueCents != 2000 || gross != 1200 || !ok {
		t.Fatalf("business=%+v profit=%+v gross=%d known=%v", business, profit, gross, ok)
	}
}
