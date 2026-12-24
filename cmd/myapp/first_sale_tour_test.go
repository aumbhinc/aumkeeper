package main

import (
	"context"
	"fmt"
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

// #1177: the first-sale tour keeps each owner's place on the server, picks up
// where they left off, starts over on request, and never mixes businesses.
func TestFirstSaleTour(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_first_sale_tour")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}

	repos := repository.New(pool)
	staffRepo := repository.NewStaffRepository(repos)
	clock := services.NewTimeClockService(staffRepo, repository.NewTimeEntryRepository(repos))
	dash := services.NewDashboardService(repository.NewDashboardRepository(repos), clock, time.UTC)
	customers := services.NewCustomerService(repository.NewCustomerRepository(repos))
	products := services.NewProductService(repository.NewProductRepository(repos))
	orders := services.NewOrderService(repository.NewOrderRepository(repos), nil)
	renderer := render.NewRenderer(loadTemplates(t), false)
	tours := repository.NewFirstSaleTourRepository(pool)

	dashboard := handlers.NewDashboardHandler(renderer).WithService(dash)
	dashboard.Tours = tours
	tourActions := &handlers.FirstSaleTourHandler{Tours: tours}

	view := func(acct domain.Account) string {
		t.Helper()
		rec := httptest.NewRecorder()
		asAccount(acct, dashboard).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/dashboard", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("dashboard: %d", rec.Code)
		}
		return rec.Body.String()
	}
	act := func(acct domain.Account, path string) *httptest.ResponseRecorder {
		t.Helper()
		rec := httptest.NewRecorder()
		asAccount(acct, tourActions).ServeHTTP(rec, httptest.NewRequest(http.MethodPost, path, nil))
		return rec
	}
	has := func(who, body string, want ...string) {
		t.Helper()
		for _, w := range want {
			if !strings.Contains(body, w) {
				t.Errorf("%s: dashboard missing %q", who, w)
			}
		}
	}
	lacks := func(who, body string, bad ...string) {
		t.Helper()
		for _, b := range bad {
			if strings.Contains(body, b) {
				t.Errorf("%s: dashboard should not show %q", who, b)
			}
		}
	}
	const title = "Your first sale in five minutes"

	alice := newAccount(t, ctx, pool, "alice@example.com")
	alice.Role = domain.RoleOwner
	bob := newAccount(t, ctx, pool, "bob@example.com")
	bob.Role = domain.RoleOwner
	ws := alice.Workspace.ID

	// Step 1 of 3: a brand-new owner is guided to add a product.
	body := view(alice)
	has("new owner", body, title, "0 of 3", "Add your first product", "Skip for now")

	// Alice adds a product: step 1 ticks, step 2 is next. Bob's business is untouched.
	rice, err := products.CreateProduct(ctx, domain.Product{WorkspaceID: ws, SKU: "RICE", Name: "Rice", Price: 10, StockQuantity: 10})
	if err != nil {
		t.Fatal(err)
	}
	body = view(alice)
	has("after product", body, title, "1 of 3", "Ring up a sale")
	has("bob after alice's product", view(bob), title, "0 of 3")

	// Skip hides the steps but keeps the place; Resume brings it back.
	if rec := act(alice, handlers.TourSkipPath); rec.Code != http.StatusSeeOther {
		t.Fatalf("skip: %d, want 303", rec.Code)
	}
	body = view(alice)
	has("skipped", body, "You skipped this", "Resume", "Practice with a sample shop", "1 of 3")
	lacks("skipped", body, "Skip for now")
	// Skipping is Alice's own choice: Bob still sees the tour.
	has("bob after alice skipped", view(bob), title, "Skip for now")
	if rec := act(alice, handlers.TourResumePath); rec.Code != http.StatusSeeOther {
		t.Fatalf("resume: %d, want 303", rec.Code)
	}
	has("resumed", view(alice), title, "1 of 3")

	// An open order is not a sale yet, and neither is a cancelled one
	// (review of #1187): step 2 ticks only for a completed sale.
	carl, err := customers.CreateCustomer(ctx, domain.Customer{WorkspaceID: ws, FirstName: "Carl", LastName: "Client", Email: "carl@example.com"})
	if err != nil {
		t.Fatal(err)
	}
	sale := func() int {
		t.Helper()
		o, err := orders.CreateOrder(ctx, domain.Order{WorkspaceID: ws, CustomerID: carl.ID,
			Items: []domain.OrderItem{{ProductID: rice.ID, Quantity: 1}}})
		if err != nil {
			t.Fatal(err)
		}
		return o.ID
	}
	setStatus := func(id int, status string) {
		t.Helper()
		if _, err := pool.Exec(ctx, `UPDATE orders SET status = $2 WHERE id = $1`, id, status); err != nil {
			t.Fatal(err)
		}
	}
	open := sale()
	has("open order", view(alice), "1 of 3", "Ring up a sale")
	cancelled := sale()
	setStatus(cancelled, domain.OrderStatusCancelled)
	has("cancelled order", view(alice), "1 of 3", "Ring up a sale")
	// Looking at the sales list before a completed sale doesn't count.
	if rec := act(alice, handlers.TourReportPath); rec.Code != http.StatusSeeOther {
		t.Fatalf("early report: %d, want 303", rec.Code)
	}
	if a, err := tours.Get(ctx, ws, alice.User.ID); err != nil || a.ReportSeen || a.HasSale {
		t.Fatalf("report before a completed sale = %+v, %v; want nothing counted", a, err)
	}
	// Complete the sale: step 2 ticks, step 3 (see it in the sales list) is next.
	setStatus(open, domain.OrderStatusFulfilled)
	body = view(alice)
	has("after sale", body, "2 of 3", "See your sale in your sales list", "Show me")
	has("bob after alice's sale", view(bob), "0 of 3")

	// Opening the sales list finishes the tour and goes to /orders.
	rec := act(alice, handlers.TourReportPath)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/orders" {
		t.Fatalf("report: %d to %q, want 303 to /orders", rec.Code, rec.Header().Get("Location"))
	}
	body = view(alice)
	has("done", body, "You made your first sale", "Practice with a sample shop", `href="/demo"`, "3 of 3")
	lacks("done", body, "Skip for now", "today's sales")
	// Closing the finished card removes it for good (review of #1187).
	if rec := act(alice, handlers.TourSkipPath); rec.Code != http.StatusSeeOther {
		t.Fatalf("close finished tour: %d, want 303", rec.Code)
	}
	lacks("closed", view(alice), "You made your first sale", title)

	// Isolation at the data layer: one workspace's tour rows and records are
	// invisible to another, even for the same user id.
	a, err := tours.Get(ctx, ws, alice.User.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !a.Started || !a.HasProduct || !a.HasSale || !a.ReportSeen {
		t.Errorf("alice when done = %+v, want every step counted", a)
	}
	crossed, err := tours.Get(ctx, bob.Workspace.ID, alice.User.ID)
	if err != nil {
		t.Fatal(err)
	}
	if crossed.Started || crossed.HasProduct || crossed.HasSale {
		t.Errorf("another workspace read alice's tour: %+v", crossed)
	}
	var rows int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM first_sale_tour WHERE workspace_id = $1
		AND (skipped_at IS NOT NULL OR report_seen_at IS NOT NULL)`, bob.Workspace.ID).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != 0 {
		t.Errorf("bob's workspace has %d changed tour rows, want 0 (only alice acted)", rows)
	}

	// Team members can't use it; an older business that never used it
	// doesn't get nagged.
	member := alice
	member.Role = domain.RoleMember
	if rec := act(member, handlers.TourSkipPath); rec.Code != http.StatusForbidden {
		t.Errorf("member skip: %d, want 403", rec.Code)
	}
	lacks("member", view(member), title)
	carol := newAccount(t, ctx, pool, "carol@example.com")
	carol.Role = domain.RoleOwner
	if _, err := pool.Exec(ctx, `UPDATE workspaces SET created_at = NOW() - interval '90 days' WHERE id = $1`, carol.Workspace.ID); err != nil {
		t.Fatal(err)
	}
	lacks("older business", view(carol), title, "Skip for now")

	// #1296: a restaurant's new owner sees the same steps in menu words, and
	// Bob's retail business keeps the retail words.
	dina := newAccount(t, ctx, pool, "dina@example.com")
	dina.Role = domain.RoleOwner
	dina.Workspace.Industry = services.IndustryRestaurant
	body = view(dina)
	has("restaurant owner", body, title, "0 of 3", "Add your first menu item", "how many you can make today", "Ring up an order", `href="/addproduct?next=order"`)
	lacks("restaurant owner", body, "Add your first product")
	has("retail owner", view(bob), "Add your first product")

	// #1328: the onboarding photo leaves a draft, then an active product with
	// no stock. Neither can be sold at the counter, so neither ticks step 1;
	// the unstocked one sends the tour and the first-sale card to its stock
	// form instead of to New sale.
	erin := newAccount(t, ctx, pool, "erin@example.com")
	erin.Role = domain.RoleOwner
	mug, err := products.CreateProduct(ctx, domain.Product{WorkspaceID: erin.Workspace.ID, SKU: "MUG", Name: "Mug", Price: 12, Status: domain.ProductStatusDraft})
	if err != nil {
		t.Fatal(err)
	}
	body = view(erin)
	// The staff scorecard on the same page also says "0 of 3", so name the
	// tour's own count: a draft must not tick step 1.
	card := func(body string) string {
		t.Helper()
		_, rest, ok := strings.Cut(body, `aria-labelledby="first-sale"`)
		if !ok {
			t.Fatal("no first-sale card")
		}
		section, _, _ := strings.Cut(rest, "</section>")
		return section
	}
	reviewHref := fmt.Sprintf(`href="/start/review?id=%d"`, mug.ID)
	has("draft only", body, title, "First sale tour · 0 of 3", "Check your product and go online")
	has("draft only first-sale card", card(body), reviewHref, "Check your product and go online")
	lacks("draft only first-sale card", card(body), `href="/addorder"`)
	lacks("draft only", body, "Add stock for your product")
	if _, err := pool.Exec(ctx, `UPDATE products SET status = 'active' WHERE id = $1 AND workspace_id = $2`, mug.ID, erin.Workspace.ID); err != nil {
		t.Fatal(err)
	}
	stockHref := fmt.Sprintf(`href="/products/%d#stock"`, mug.ID)
	body = view(erin)
	has("unstocked product", body, title, "First sale tour · 0 of 3", "Add stock for your product", stockHref)
	if strings.Count(body, stockHref) < 2 {
		t.Errorf("unstocked product: tour and first-sale card should both link to the stock form")
	}
	// Bob's business can't see Erin's product.
	lacks("bob after erin's product", view(bob), "Add stock for your product", stockHref)
	if _, err := products.AdjustStock(ctx, erin.Workspace.ID, mug.ID, services.StockChange{Reason: domain.StockReceived, Quantity: 5}, erin.User); err != nil {
		t.Fatal(err)
	}
	body = view(erin)
	has("stocked product", body, "1 of 3", "Ring up a sale", `href="/addorder"`)
	lacks("stocked product", body, "Add stock for your product")

	// #1329: a draft with an age limit is sold in the store only, so the
	// tour doesn't send its owner to the Go online review, which would always
	// refuse it. An older draft without a limit is still offered.
	finn := newAccount(t, ctx, pool, "finn@example.com")
	finn.Role = domain.RoleOwner
	gum, err := products.CreateProduct(ctx, domain.Product{WorkspaceID: finn.Workspace.ID, SKU: "GUM", Name: "Gum", Price: 2, Status: domain.ProductStatusDraft})
	if err != nil {
		t.Fatal(err)
	}
	cigs, err := products.CreateProduct(ctx, domain.Product{WorkspaceID: finn.Workspace.ID, SKU: "CIG", Name: "Cigarettes", Price: 9.5, Status: domain.ProductStatusDraft})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE products SET min_age = 21 WHERE id = $1 AND workspace_id = $2`, cigs.ID, finn.Workspace.ID); err != nil {
		t.Fatal(err)
	}
	body = view(finn)
	has("21+ draft and a plain draft", card(body), fmt.Sprintf(`href="/start/review?id=%d"`, gum.ID))
	lacks("21+ draft and a plain draft", body, fmt.Sprintf(`href="/start/review?id=%d"`, cigs.ID))
	if _, err := pool.Exec(ctx, `UPDATE products SET min_age = 18 WHERE id = $1 AND workspace_id = $2`, gum.ID, finn.Workspace.ID); err != nil {
		t.Fatal(err)
	}
	body = view(finn)
	lacks("age-limited drafts only", body, "/start/review?id=", "Check your product and go online")
}
