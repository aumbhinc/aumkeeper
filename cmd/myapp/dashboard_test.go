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

	// A new workspace: zeros, all caught up, and the first-run guide to a
	// staff scorecard in place of the general checklist.
	body := view(alice)
	expect("new", body, "Sales today", "$0.00", "Net sales are zero today", "No outstanding alerts from the checks shown here.",
		"Nobody is clocked in.", "No orders yet.", "See your first staff scorecard", "0 of 3", `href="/addstaff"`)
	refuse("new", body, "Getting started")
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
		// Sales count fulfilled orders only (#143); both orders are open.
		"$20.00", "Net sales are zero today",
		"1 invoice overdue", "$10.00 past due",
		"2 orders to fulfill", "1 product to restock", `href="/products?show=restock"`,
		"1 shift open over 12 hours", "Jane Doe", "JD",
		"Carl Client", "ORD-0002", "Today",
		"See your first staff scorecard", "1 of 3", "Assign them a task")
	expect("owner sales tile", body, `id="sales-today">Sales today</div>
        <p class="note">Fulfilled sales less refunds, excluding sales tax.</p>
        <div class="amount num">$0.00</div>`)
	refuse("owner", body, "No outstanding alerts from the checks shown here.")

	// A member of the same workspace sees the team side, not the money.
	member := alice
	member.Role = domain.RoleMember
	body = view(member)
	expect("member", body, "Jane Doe", "1 shift open over 12 hours", "Clock In")
	refuse("member", body, "Sales today", "Owed to you", "Recent orders", "Carl Client", "past due", "New Order")

	// Members can't hide the owner's guide; owners can, for good, and the
	// general checklist comes back.
	dismiss := func(acct domain.Account) int {
		t.Helper()
		h := asAccount(acct, handlers.NewDashboardHandler(renderer).WithService(dash))
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, handlers.DismissFirstRunPath, nil))
		return rec.Code
	}
	if code := dismiss(member); code != http.StatusForbidden {
		t.Errorf("member dismiss: %d, want 403", code)
	}
	if code := dismiss(alice); code != http.StatusSeeOther {
		t.Fatalf("owner dismiss: %d, want 303", code)
	}
	body = view(alice)
	expect("after dismiss", body, "Getting started", "4 of 5")
	refuse("after dismiss", body, "See your first staff scorecard")

	// Bob's workspace sees none of Alice's data, and still has its guide.
	body = view(bob)
	refuse("other workspace", body, "Jane Doe", "Carl Client", "$20.00", "past due")
	expect("other workspace", body, "See your first staff scorecard", "0 of 3")
}
