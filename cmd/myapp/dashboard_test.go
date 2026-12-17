package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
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

	// A new workspace: the first sale is the one action, so no $0.00 sales
	// cards or empty order list (issue 609); all caught up, and the first-run
	// guide to a staff scorecard, open, in place of the general checklist.
	body := view(alice)
	expect("new", body, "Add your first product",
		"Nobody is clocked in.", "Set up and grow", "See your first staff scorecard", "0 of 3", `href="/addstaff"`,
		`<details class="grow" open>`)
	refuse("new", body, "Net sales are zero today", "No orders yet.", `id="sales-today"`)
	refuse("new", body, "Getting started", `id="attention"`, "Owner decisions")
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
	expect("recent order", body, `href="/orders/`+itoa(older.ID)+`/timeline"`)
	// Once the shop is selling, setup and growth stay folded (issue 609).
	refuse("owner", body, `<details class="grow" open>`)
	for _, pair := range [][2]string{
		{`id="attention"`, `id="sales-today"`},
		{`id="sales-today"`, `id="business-stage"`},
		{`id="sales-today"`, `id="first-run"`},
	} {
		first, second := strings.Index(body, pair[0]), strings.Index(body, pair[1])
		if first < 0 || second <= first {
			t.Errorf("dashboard should put %s before %s", pair[0], pair[1])
		}
	}

	// A member of the same workspace sees the team side, not the money.
	member := alice
	member.Role = domain.RoleMember
	body = view(member)
	expect("member", body, "Jane Doe", "1 shift open over 12 hours", "Clock in")
	refuse("member", body, "Sales today", "Owed to you", "Recent orders", "Carl Client", "past due", "New order")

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
	expect("after dismiss", body, "Getting started", "2 of 4") // product and sale done; time zone and store not yet (#940)
	refuse("after dismiss", body, "See your first staff scorecard")

	// The pickup destination shows only open pickups in the active workspace.
	if _, err := pool.Exec(ctx, "UPDATE orders SET channel = $1 WHERE id = $2", domain.OrderChannelOnlinePickup, older.ID); err != nil {
		t.Fatal(err)
	}
	pickupList := func(acct domain.Account) string {
		t.Helper()
		h := asAccount(acct, handlers.NewOrdersHandler(renderer, orders, customers, products, nil))
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/orders?show=pickup", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("pickup list: %d", rec.Code)
		}
		return rec.Body.String()
	}
	pickups := pickupList(alice)
	expect("pickup list", pickups, "Open pickup orders", "ORD-0001", "Online pickup")
	refuse("pickup list", pickups, "ORD-0002")
	refuse("other workspace pickup list", pickupList(bob), "ORD-0001", "Carl Client")

	// Bob's workspace sees none of Alice's data, and still has its guide.
	body = view(bob)
	refuse("other workspace", body, "Jane Doe", "Carl Client", "$20.00", "past due")
	expect("other workspace", body, "See your first staff scorecard", "0 of 3")
}

func TestDashboardLifecycleOverride(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_lifecycle")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}

	repos := repository.New(pool)
	clock := services.NewTimeClockService(repository.NewStaffRepository(repos), repository.NewTimeEntryRepository(repos))
	dash := services.NewDashboardService(repository.NewDashboardRepository(repos), clock, time.UTC)
	handler := handlers.NewDashboardHandler(render.NewRenderer(loadTemplates(t), false)).WithService(dash)
	owner := newAccount(t, ctx, pool, "lifecycle-owner@example.com")
	owner.Role = domain.RoleOwner
	other := newAccount(t, ctx, pool, "lifecycle-other@example.com")
	other.Role = domain.RoleOwner

	save := func(acct domain.Account, stage string) int {
		t.Helper()
		form := url.Values{"stage": {stage}}
		request := httptest.NewRequest(http.MethodPost, handlers.DashboardLifecyclePath, strings.NewReader(form.Encode()))
		request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		asAccount(acct, handler).ServeHTTP(rec, request)
		return rec.Code
	}
	dashboardHas := func(acct domain.Account, content string) bool {
		t.Helper()
		rec := httptest.NewRecorder()
		asAccount(acct, handler).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/dashboard", nil))
		return strings.Contains(rec.Body.String(), content)
	}

	if !dashboardHas(owner, "Business stage · Idea") {
		t.Fatal("empty workspace should start at idea")
	}
	if _, err := repository.SaveStartupPlan(ctx, repos, owner.Workspace.ID, owner.User.ID, "Test idea", []string{"Check demand"}); err != nil {
		t.Fatal(err)
	}
	if !dashboardHas(owner, "Business stage · Launch") {
		t.Fatal("saved plan should move the owner to launch")
	}
	member := owner
	member.Role = domain.RoleMember
	if got := save(member, "growth"); got != http.StatusForbidden {
		t.Errorf("member save status = %d, want 403", got)
	}
	if got := save(owner, "unsupported"); got != http.StatusBadRequest {
		t.Errorf("unsupported stage status = %d, want 400", got)
	}
	if got := save(owner, "plan"); got != http.StatusSeeOther ||
		!dashboardHas(owner, "Continue planning your business") || dashboardHas(owner, `id="first-sale"`) {
		t.Fatalf("manual plan should show only the planning action, status %d", got)
	}
	if got := save(owner, "growth"); got != http.StatusSeeOther || !dashboardHas(owner, "Business stage · Growth") {
		t.Fatalf("could not save and reload override, status = %d", got)
	}
	if dashboardHas(member, "Business stage ·") || !dashboardHas(other, "Business stage · Idea") {
		t.Fatal("stage was exposed to a member or affected another workspace")
	}
	if err := dash.SetLifecycleStage(ctx, other.Workspace.ID, owner.User.ID, "growth"); err != repository.ErrNotFound {
		t.Fatalf("cross-workspace stage update error = %v, want ErrNotFound", err)
	}
	if got := save(owner, ""); got != http.StatusSeeOther || !dashboardHas(owner, "Business stage · Launch") {
		t.Fatalf("could not restore automatic stage, status = %d", got)
	}
}
