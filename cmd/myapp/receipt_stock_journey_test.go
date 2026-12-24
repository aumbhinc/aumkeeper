package main

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"aumkeeper/db"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"

	"github.com/jackc/pgx/v5/pgxpool"
)

// signedInOwner migrates a fresh schema and returns a browser signed in as
// the owner of a new workspace, with the whole app behind it.
func signedInOwner(t *testing.T, ctx context.Context, schema string) (*browser, domain.Account, *pgxpool.Pool) {
	t.Helper()
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	pool := isolatedPool(t, ctx, dbURL, schema)
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	owner := newAccount(t, ctx, pool, schema+"@example.test")
	token := strings.Repeat("j", 40) + "101"
	accounts := repository.NewAccountRepository(repository.New(pool))
	if err := accounts.CreateSession(ctx, owner.User.ID, scheduleTokenHash(token), time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	app := secureHandler(buildRoutes(render.NewRenderer(loadTemplates(t), false), pool), false)
	return &browser{t: t, app: app, cookies: map[string]string{"aumkeeper_session": token}}, owner, pool
}

// counterSale rings up one unit of the product for a walk-in, paid in cash
// at the shop's default (untaxed) price, and returns the receipt path.
func counterSale(t *testing.T, b *browser, productID int, price float64) string {
	t.Helper()
	form := regexp.MustCompile(`name="token" id="token" value="([^"]+)"`).FindStringSubmatch(b.page("/addorder"))
	if len(form) != 2 {
		t.Fatal("sale page did not provide a submission token")
	}
	amount := fmt.Sprintf("%.2f", price)
	rec := b.do(http.MethodPost, "/addorder", url.Values{
		"token": {form[1]}, "customer": {"walkin"}, "action": {"charge"},
		"product": {strconv.Itoa(productID)}, "quantity": {"1"}, "payMethod": {"cash"},
		"payAmount": {amount}, "tendered": {amount},
	})
	path := rec.Header().Get("Location")
	if rec.Code != http.StatusSeeOther || !strings.HasPrefix(path, "/orders/") {
		t.Fatalf("complete sale: status %d, redirect %q, want 303 to /orders/", rec.Code, path)
	}
	return path
}

// A workspace that already sells (#398): no first-sale card on the
// dashboard, a counter sale lands on a receipt without the first-sale
// note, stock drops, and the receipt links to the updated stock.
func TestPopulatedWorkspaceCounterSale(t *testing.T) {
	ctx := context.Background()
	owner, acct, pool := signedInOwner(t, ctx, "e2e_populated_sale")
	ws := acct.Workspace.ID
	repos := repository.New(pool)
	customers := services.NewCustomerService(repository.NewCustomerRepository(repos))
	products := services.NewProductService(repository.NewProductRepository(repos))
	orders := services.NewOrderService(repository.NewOrderRepository(repos), nil)

	carl, err := customers.CreateCustomer(ctx, domain.Customer{WorkspaceID: ws, FirstName: "Carl", LastName: "Client", Email: "carl@example.test"})
	if err != nil {
		t.Fatal(err)
	}
	rice, err := products.CreateProduct(ctx, domain.Product{WorkspaceID: ws, SKU: "RICE", Name: "Rice", Price: 10, StockQuantity: 20})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := products.CreateProduct(ctx, domain.Product{WorkspaceID: ws, SKU: "BEAN", Name: "Beans", Price: 4, StockQuantity: 9}); err != nil {
		t.Fatal(err)
	}
	if _, err := orders.CreateOrder(ctx, domain.Order{WorkspaceID: ws, CustomerID: carl.ID,
		Items: []domain.OrderItem{{ProductID: rice.ID, Quantity: 2}}}); err != nil {
		t.Fatal(err)
	}
	stockOf := func() int {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx, `SELECT stock_quantity FROM products WHERE id = $1`, rice.ID).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	before := stockOf()

	dashboard := owner.page("/dashboard")
	for _, bad := range []string{`aria-labelledby="first-sale"`, "Add your first product", "Record your first sale"} {
		if strings.Contains(dashboard, bad) {
			t.Fatalf("a workspace with products and orders still shows the first-sale card (%q)", bad)
		}
	}

	receiptPath := counterSale(t, owner, rice.ID, 10)
	receipt := owner.page(receiptPath)
	for _, want := range []string{"Sale complete", "Rice", "$10.00"} {
		if !strings.Contains(receipt, want) {
			t.Errorf("receipt missing %q", want)
		}
	}
	if strings.Contains(receipt, "Your first sale is recorded") {
		t.Fatal("a later sale's receipt shows the first-sale note")
	}
	if after := stockOf(); after != before-1 {
		t.Fatalf("stock after the sale = %d, want %d", after, before-1)
	}

	// The receipt's stock link opens the product page with the new count.
	link := regexp.MustCompile(`class="secondary stock-go" href="([^"]+)"`).FindStringSubmatch(receipt)
	if len(link) != 2 || link[1] != "/products/"+strconv.Itoa(rice.ID)+"#stock" {
		t.Fatalf("receipt stock link = %v, want /products/%d#stock", link, rice.ID)
	}
	path, _, _ := strings.Cut(link[1], "#")
	want := fmt.Sprintf(`<small>On hand</small><b class="num">%d</b>`, before-1)
	if !strings.Contains(owner.page(path), want) {
		t.Fatalf("the linked product page does not show %d on hand", before-1)
	}
}

// First-sale completion is measured by the activation table on /admin
// (#398): a workspace that added a product counts under "Added a product",
// and once it takes its first order it also counts under "Took an order".
func TestFirstSaleCountsInActivationFunnel(t *testing.T) {
	ctx := context.Background()
	owner, acct, pool := signedInOwner(t, ctx, "e2e_activation_sale")
	products := services.NewProductService(repository.NewProductRepository(repository.New(pool)))
	admin := repository.NewAdminRepository(repository.New(pool))
	funnel := func() (signedUp int, reached [domain.ActivationStepCount]int) {
		t.Helper()
		cohorts, err := admin.Activation(ctx, time.Now().Add(-24*time.Hour), "UTC")
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range cohorts {
			signedUp += c.SignedUp
			for i, n := range c.Reached {
				reached[i] += n
			}
		}
		return signedUp, reached
	}

	if signedUp, reached := funnel(); signedUp != 1 || reached[domain.StepProduct] != 0 || reached[domain.StepOrder] != 0 {
		t.Fatalf("new workspace: signed up %d, reached %v; want 1 and no product or order", signedUp, reached)
	}
	tea, err := products.CreateProduct(ctx, domain.Product{WorkspaceID: acct.Workspace.ID, SKU: "TEA", Name: "Tea", Price: 10, StockQuantity: 5})
	if err != nil {
		t.Fatal(err)
	}
	if _, reached := funnel(); reached[domain.StepProduct] != 1 || reached[domain.StepOrder] != 0 {
		t.Fatalf("after adding a product: reached %v; want %s but not %s", reached, domain.ActivationLabels[domain.StepProduct], domain.ActivationLabels[domain.StepOrder])
	}
	counterSale(t, owner, tea.ID, 10)
	if signedUp, reached := funnel(); signedUp != 1 || reached[domain.StepProduct] != 1 || reached[domain.StepOrder] != 1 {
		t.Fatalf("after the first sale: signed up %d, reached %v; want %s and %s both 1", signedUp, reached, domain.ActivationLabels[domain.StepProduct], domain.ActivationLabels[domain.StepOrder])
	}
}
