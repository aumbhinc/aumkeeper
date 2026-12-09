package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"aumkeeper/api/handlers"
	"aumkeeper/db"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

// The dashboard shows the workspace's real numbers, only its own, and
// money only to owners and admins.
func TestDashboardShowsWorkspaceNumbers(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_dashboard")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}

	repos := repository.New(pool)
	staffRepo := repository.NewStaffRepository(repos)
	staffSvc := services.NewStaffService(staffRepo)
	clock := services.NewTimeClockService(staffRepo, repository.NewTimeEntryRepository(repos))
	dash := services.NewDashboardService(repository.NewDashboardRepository(repos), clock, time.UTC)
	customers := services.NewCustomerService(repository.NewCustomerRepository(repos))
	products := services.NewProductService(repository.NewProductRepository(repos))
	orders := services.NewOrderService(repository.NewOrderRepository(repos), nil)
	invoices := services.NewInvoiceService(repository.NewInvoiceRepository(repos), nil)
	renderer := render.NewRenderer(loadTemplates(t), false)

	view := func(acct domain.Account) string {
		t.Helper()
		h := asAccount(acct, handlers.NewDashboardHandler(renderer).WithService(dash))
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/dashboard", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("dashboard: %d", rec.Code)
		}
		return rec.Body.String()
	}
	expect := func(who, body string, want ...string) {
		t.Helper()
		for _, w := range want {
			if !strings.Contains(body, w) {
				t.Errorf("%s dashboard missing %q", who, w)
			}
		}
	}
	refuse := func(who, body string, bad ...string) {
		t.Helper()
		for _, b := range bad {
			if strings.Contains(body, b) {
				t.Errorf("%s dashboard should not show %q", who, b)
			}
		}
	}

	alice := newAccount(t, ctx, pool, "alice@example.com")
	alice.Role = domain.RoleOwner
	bob := newAccount(t, ctx, pool, "bob@example.com")
	bob.Role = domain.RoleOwner
	ws := alice.Workspace.ID

	// A new workspace: zeros, all caught up, the full checklist.
	body := view(alice)
	expect("new", body, "Sales today", "$0.00", "No sales yet today", "No outstanding alerts from the checks shown here.",
		"Nobody is clocked in.", "No orders yet.", "Getting started", "0 of 5")
	refuse("new", body, "$2.1M", "Net Worth", "fonts.googleapis.com")

	// Some business: two open orders (today and a week ago), the older one
	// invoiced and overdue, a product at its reorder level, and a shift
	// left open for 13 hours.
	carl, err := customers.CreateCustomer(ctx, domain.Customer{WorkspaceID: ws, FirstName: "Carl", LastName: "Client", Email: "carl@example.com"})
	if err != nil {
		t.Fatal(err)
	}
	rice, err := products.CreateProduct(ctx, domain.Product{WorkspaceID: ws, SKU: "RICE", Name: "Rice", Price: 10, StockQuantity: 10, ReorderLevel: 8})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	older, err := orders.CreateOrder(ctx, domain.Order{WorkspaceID: ws, CustomerID: carl.ID, OrderDate: today.AddDate(0, 0, -7),
		Items: []domain.OrderItem{{ProductID: rice.ID, Quantity: 1}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := orders.CreateOrder(ctx, domain.Order{WorkspaceID: ws, CustomerID: carl.ID,
		Items: []domain.OrderItem{{ProductID: rice.ID, Quantity: 2}}}); err != nil {
		t.Fatal(err)
	}
	inv, err := invoices.CreateInvoice(ctx, ws, older.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE invoices SET issue_date = CURRENT_DATE - 40, due_date = CURRENT_DATE - 10 WHERE id = $1`, inv.ID); err != nil {
		t.Fatal(err)
	}
	jane, err := staffSvc.CreateStaff(ctx, domain.Staff{
		WorkspaceID: ws, FirstName: "Jane", LastName: "Doe", Role: "Cashier",
		Email: "jane@example.com", PhoneNumber: "555-123-4567",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := clock.ClockIn(ctx, ws, jane.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE time_entries SET clock_in = NOW() - interval '13 hours' WHERE staff_id = $1`, jane.ID); err != nil {
		t.Fatal(err)
	}

	body = view(alice)
	expect("owner", body,
		"$20.00", "2 orders", "▲ 100% vs last "+now.Format("Monday"),
		"1 invoice overdue", "$10.00 past due",
		"2 orders to fulfill", "1 product to restock", `href="/products?show=restock"`,
		"1 shift open over 12 hours", "Jane Doe", "JD",
		"Carl Client", "ORD-0002", "Today",
		"4 of 5")
	refuse("owner", body, "No outstanding alerts from the checks shown here.")

	// A member of the same workspace sees the team side, not the money.
	member := alice
	member.Role = domain.RoleMember
	body = view(member)
	expect("member", body, "Jane Doe", "1 shift open over 12 hours", "Clock In")
	refuse("member", body, "Sales today", "Owed to you", "Recent orders", "Carl Client", "past due", "New Order")

	// Bob's workspace sees none of Alice's data.
	body = view(bob)
	refuse("other workspace", body, "Jane Doe", "Carl Client", "$20.00", "past due")
	expect("other workspace", body, "0 of 5")
}
