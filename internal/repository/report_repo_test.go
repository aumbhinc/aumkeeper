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

// Integration test: runs only when TEST_DATABASE_URL points at a disposable
// database with migrations applied. Never point it at production.
func TestExecutiveReportIntegration(t *testing.T) {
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
	if _, err := pool.Exec(ctx, "TRUNCATE invoices, order_items, orders, products, customers, time_entries, staff, users, workspaces RESTART IDENTITY CASCADE"); err != nil {
		t.Fatal(err)
	}

	ws := newWorkspace(t, ctx, pool, "a@example.com")
	other := newWorkspace(t, ctx, pool, "b@example.com")
	customers := NewCustomerRepository(New(pool))
	acme, _ := customers.Create(ctx, domain.Customer{WorkspaceID: ws.ID, Company: "Acme", Status: "active"})
	bob, _ := customers.Create(ctx, domain.Customer{WorkspaceID: ws.ID, FirstName: "Bob", LastName: "Ray", Status: "active"})
	otherCust, _ := customers.Create(ctx, domain.Customer{WorkspaceID: other.ID, Company: "Other", Status: "active"})
	products := NewProductRepository(New(pool))
	rice, _ := products.Create(ctx, domain.Product{WorkspaceID: ws.ID, SKU: "RICE", Name: "Rice", Unit: "bag", Price: 10, StockQuantity: 20, ReorderLevel: 15, Status: "active"}, domain.User{})
	oil, _ := products.Create(ctx, domain.Product{WorkspaceID: ws.ID, SKU: "OIL", Name: "Oil", Unit: "each", Price: 2.5, StockQuantity: 100, ReorderLevel: 5, Status: "active"}, domain.User{})
	otherProd, _ := products.Create(ctx, domain.Product{WorkspaceID: other.ID, SKU: "X", Name: "X", Unit: "each", Price: 999, StockQuantity: 9, Status: "active"}, domain.User{})

	orders := NewOrderRepository(New(pool))
	d := func(day int) time.Time { return time.Date(2026, 12, day, 0, 0, 0, 0, time.UTC) }
	place := func(wsID, cust int, day int, items ...domain.OrderItem) domain.Order {
		t.Helper()
		o, err := orders.Create(ctx, domain.Order{WorkspaceID: wsID, CustomerID: cust, OrderDate: d(day), Status: "open", Items: items})
		if err != nil {
			t.Fatal(err)
		}
		return o
	}
	o1 := place(ws.ID, acme.ID, 2, domain.OrderItem{ProductID: rice.ID, Quantity: 3}) // 30.00
	o2 := place(ws.ID, bob.ID, 4, domain.OrderItem{ProductID: oil.ID, Quantity: 4})   // 10.00
	o3 := place(ws.ID, acme.ID, 4, domain.OrderItem{ProductID: oil.ID, Quantity: 2})  // 5.00, cancelled below
	place(ws.ID, bob.ID, 9, domain.OrderItem{ProductID: rice.ID, Quantity: 1})        // outside range
	place(other.ID, otherCust.ID, 3, domain.OrderItem{ProductID: otherProd.ID, Quantity: 1})
	if err := orders.SetStatus(ctx, ws.ID, o3.ID, "cancelled"); err != nil {
		t.Fatal(err)
	}

	// o1 is invoiced before it is fulfilled. Fulfilling o2 issues its
	// invoice today (#1662), after the report's range.
	invoices := NewInvoiceRepository(New(pool))
	inv, err := invoices.Create(ctx, ws.ID, o1.ID, d(2), d(3)) // due Dec 3: overdue on Dec 5
	if err != nil {
		t.Fatal(err)
	}
	_ = inv
	for _, id := range []int{o1.ID, o2.ID} {
		if err := orders.SetStatus(ctx, ws.ID, id, domain.OrderStatusFulfilled); err != nil {
			t.Fatal(err)
		}
	}

	// Staff: one 8h shift inside the range, one shift straddling its end.
	var staffID int
	if err := pool.QueryRow(ctx, `INSERT INTO staff (workspace_id, first_name, last_name, job_role, email, status)
		VALUES ($1, 'Jane', 'Doe', 'Cashier', 'j@x.co', 'active') RETURNING id`, ws.ID).Scan(&staffID); err != nil {
		t.Fatal(err)
	}
	start, end := time.Date(2026, 12, 1, 6, 0, 0, 0, time.UTC), time.Date(2026, 12, 6, 6, 0, 0, 0, time.UTC)
	if _, err := pool.Exec(ctx, `INSERT INTO time_entries (staff_id, clock_in, clock_out) VALUES
		($1, '2026-12-02 14:00Z', '2026-12-02 22:00Z'),
		($1, '2026-12-06 04:00Z', '2026-12-06 08:00Z')`, staffID); err != nil {
		t.Fatal(err)
	}

	s, err := NewReportRepository(New(pool)).Executive(ctx, ws.ID, d(1), d(5), d(5), start, end)
	if err != nil {
		t.Fatal(err)
	}
	if s.Orders != 2 || s.Sales != 40 {
		t.Errorf("sales: %d orders, %v", s.Orders, s.Sales)
	}
	if len(s.DailySales) != 5 || s.DailySales[1].Amount != 30 || s.DailySales[3].Amount != 10 || s.DailySales[0].Amount != 0 {
		t.Errorf("daily: %+v", s.DailySales)
	}
	// Outstanding is what is owed now: o1's $30.00 and o2's $10.00, whose
	// invoice fulfilling it issued (#1662).
	if s.Invoiced != 30 || s.Collected != 0 || s.Outstanding != 40 || s.Overdue != 30 || s.OverdueCount != 1 {
		t.Errorf("invoices: %+v", s)
	}
	if len(s.TopProducts) != 2 || s.TopProducts[0] != (domain.RankedAmount{Name: "Rice", Quantity: 3, Amount: 30}) {
		t.Errorf("top products: %+v", s.TopProducts)
	}
	if len(s.TopCustomers) != 2 || s.TopCustomers[0].Name != "Acme" || s.TopCustomers[1] != (domain.RankedAmount{Name: "Bob Ray", Quantity: 1, Amount: 10}) {
		t.Errorf("top customers: %+v", s.TopCustomers)
	}
	// Rice: 20 - 3 - 1 = 16 > 15 → fine; make it low and check again below.
	if len(s.LowStock) != 0 {
		t.Errorf("low stock: %+v", s.LowStock)
	}
	if math.Abs(s.StaffHours-10) > 0.001 || s.ActiveStaff != 1 {
		t.Errorf("staff: %v hours, %d active", s.StaffHours, s.ActiveStaff)
	}

	place(ws.ID, bob.ID, 5, domain.OrderItem{ProductID: rice.ID, Quantity: 2}) // rice 14 ≤ 15
	s, err = NewReportRepository(New(pool)).Executive(ctx, ws.ID, d(1), d(5), d(5), start, end)
	if err != nil {
		t.Fatal(err)
	}
	if len(s.LowStock) != 1 || s.LowStock[0].Name != "Rice" || s.LowStock[0].StockQuantity != 14 {
		t.Errorf("low stock after order: %+v", s.LowStock)
	}
}
