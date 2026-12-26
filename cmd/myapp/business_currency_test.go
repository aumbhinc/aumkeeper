package main

import (
	"context"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"aumkeeper/api"
	"aumkeeper/db"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"

	"github.com/jackc/pgx/v5/pgxpool"
)

// currencyOwner is signedInOwner for a business in the given country and
// currency, with the per-currency templates main.go installs (#1334).
func currencyOwner(t *testing.T, ctx context.Context, schema, country, code string) (*browser, domain.Account, *pgxpool.Pool) {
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
	// Set before the business holds any amount; after that it is locked.
	if _, err := pool.Exec(ctx, `UPDATE workspaces SET country = $1, currency = $2 WHERE id = $3`, country, code, owner.Workspace.ID); err != nil {
		t.Fatal(err)
	}
	token := strings.Repeat("c", 40) + "334"
	accounts := repository.NewAccountRepository(repository.New(pool))
	if err := accounts.CreateSession(ctx, owner.User.ID, scheduleTokenHash(token), time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	tmpl := loadTemplates(t)
	byCurrency, err := api.CurrencyTemplates(tmpl)
	if err != nil {
		t.Fatal(err)
	}
	r := render.NewRenderer(tmpl, false)
	for c, set := range byCurrency {
		r.AddCurrency(c, set)
	}
	app := secureHandler(buildRoutes(r, pool), false)
	return &browser{t: t, app: app, cookies: map[string]string{"aumkeeper_session": token}}, owner, pool
}

// seedMoney gives a business a product, a customer, a paid counter sale
// and an unpaid order with its invoice, so the money pages have amounts.
// It returns the paths of the product, the receipt and the unpaid order.
func seedMoney(t *testing.T, ctx context.Context, b *browser, ws int, pool *pgxpool.Pool) (product, receipt, unpaid string) {
	t.Helper()
	repos := repository.New(pool)
	customers := services.NewCustomerService(repository.NewCustomerRepository(repos))
	products := services.NewProductService(repository.NewProductRepository(repos))
	orders := services.NewOrderService(repository.NewOrderRepository(repos), nil)
	cust, err := customers.CreateCustomer(ctx, domain.Customer{WorkspaceID: ws, FirstName: "Sita", LastName: "Rai", Email: "sita@example.test"})
	if err != nil {
		t.Fatal(err)
	}
	tea, err := products.CreateProduct(ctx, domain.Product{WorkspaceID: ws, SKU: "TEA", Name: "Ilam tea", Price: 1234.5, Cost: 800, StockQuantity: 40})
	if err != nil {
		t.Fatal(err)
	}
	o, err := orders.CreateOrder(ctx, domain.Order{WorkspaceID: ws, CustomerID: cust.ID, Items: []domain.OrderItem{{ProductID: tea.ID, Quantity: 2}}})
	if err != nil {
		t.Fatal(err)
	}
	return "/products/" + strconv.Itoa(tea.ID), counterSale(t, b, tea.ID, 1234.5), "/orders/" + strconv.Itoa(o.ID) + "/receipt"
}

// moneyPages are the signed-in pages that show a business's amounts.
func moneyPages(product, receipt, unpaid string) []string {
	timeline := strings.TrimSuffix(unpaid, "/receipt") + "/timeline"
	return []string{"/dashboard", "/addorder", "/orders", receipt, unpaid, timeline, "/products", product,
		"/addproduct", "/invoices", "/customers", "/ledger", "/executive", "/targets", "/purchasing",
		"/cash-drawer", "/payroll", "/pricing-checks"}
}

var (
	scriptOrStyle = regexp.MustCompile(`(?is)<(script|style)\b.*?</(script|style)>`)
	dollarAmount  = regexp.MustCompile(`\$\s?[0-9]|\(\$`)
)

// productFragments are the pieces of a page the product list and the sale
// page fetch when they search or show more of a large catalog (#1581).
var productFragments = []string{"/products/rows?q=tea", "/addorder/products?q=tea"}

// A business that keeps its books in Nepalese rupees sees rupees on every
// money page: the template helpers, the symbol before money fields and the
// amounts written on the server (#1334). Scripts are #1334's second part.
func TestPagesShowTheBusinessCurrency(t *testing.T) {
	ctx := context.Background()
	b, acct, pool := currencyOwner(t, ctx, "e2e_currency_npr", "NP", "NPR")
	product, receipt, unpaid := seedMoney(t, ctx, b, acct.Workspace.ID, pool)
	for _, path := range moneyPages(product, receipt, unpaid) {
		rec := b.do(http.MethodGet, path, nil)
		if rec.Code != http.StatusOK {
			t.Errorf("%s: status %d", path, rec.Code)
			continue
		}
		page := scriptOrStyle.ReplaceAllString(rec.Body.String(), "")
		if m := dollarAmount.FindStringIndex(page); m != nil {
			from := max(m[0]-80, 0)
			t.Errorf("%s shows a dollar amount: …%s…", path, page[from:min(m[1]+40, len(page))])
		}
		if !strings.Contains(rec.Body.String(), `data-currency="NPR"`) {
			t.Errorf("%s does not tell its scripts the currency", path)
		}
	}
	for path, want := range map[string]string{
		receipt: "Rs 1,234.50", product: "Rs 1,234.50", unpaid: "Rs 2,469.00",
		"/addproduct": "Selling price (Rs)", "/invoices": "Rs 1,234.50",
	} {
		if page := b.page(path); !strings.Contains(page, want) {
			t.Errorf("%s missing %q", path, want)
		}
	}
	// A fragment has no <html> element to mark, so it is checked apart.
	for _, path := range productFragments {
		body := b.page(path)
		if !strings.Contains(body, "Rs 1,234.50") || dollarAmount.MatchString(body) {
			t.Errorf("%s does not show the price in rupees: %s", path, body)
		}
	}
}

// The same pages for a US business still show dollars and say nothing
// about a currency to their scripts.
func TestPagesStayInDollarsForUSBusinesses(t *testing.T) {
	ctx := context.Background()
	b, acct, pool := currencyOwner(t, ctx, "e2e_currency_usd", "US", "USD")
	product, receipt, unpaid := seedMoney(t, ctx, b, acct.Workspace.ID, pool)
	for _, path := range moneyPages(product, receipt, unpaid) {
		rec := b.do(http.MethodGet, path, nil)
		if rec.Code != http.StatusOK {
			t.Errorf("%s: status %d", path, rec.Code)
			continue
		}
		if body := rec.Body.String(); strings.Contains(body, "data-currency") || strings.Contains(body, "Rs ") {
			t.Errorf("%s mentions another currency", path)
		}
	}
	for path, want := range map[string]string{receipt: "$1,234.50", product: "$1,234.50", "/addproduct": "Selling price ($)"} {
		if page := b.page(path); !strings.Contains(page, want) {
			t.Errorf("%s missing %q", path, want)
		}
	}
	for _, path := range productFragments {
		body := b.page(path)
		if !strings.Contains(body, "$1,234.50") || strings.Contains(body, "Rs ") {
			t.Errorf("%s does not show the price in dollars: %s", path, body)
		}
	}
}
