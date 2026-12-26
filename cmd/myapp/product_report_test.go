package main

import (
	"context"
	"encoding/csv"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"aumkeeper/db"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"

	"aumkeeper/api/handlers"
)

// The products report page and CSV (#1653): owners and admins only, one
// business only, unknown cost never shown as zero, 100 products a page.
func TestProductReportPage(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_product_report")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	owner := newAccount(t, ctx, pool, "owner@example.com")
	owner.Role = domain.RoleOwner
	other := newAccount(t, ctx, pool, "other@example.com")
	other.Role = domain.RoleOwner
	ws := owner.Workspace.ID

	// 101 products with a cost of $1 sold once for $3, plus one with no cost
	// and a name a spreadsheet would read as a formula.
	for _, q := range []string{
		`INSERT INTO customers (workspace_id, first_name, last_name) VALUES ($1, 'Ada', 'Buyer')`,
		`INSERT INTO products (workspace_id, sku, name, price) SELECT $1, 'P' || n, 'Plain ' || n, 3 FROM generate_series(1, 101) n`,
		`INSERT INTO products (workspace_id, sku, name, price) VALUES ($1, 'NC', '=Mystery', 500)`,
		`INSERT INTO orders (workspace_id, customer_id, number, order_date, subtotal, total, status)
			SELECT $1, id, 1, '2026-11-03', 803, 803, 'fulfilled' FROM customers WHERE workspace_id = $1`,
		`INSERT INTO order_items (order_id, product_id, sku, name, quantity, unit_price, line_total, unit_cost_snapshot)
			SELECT o.id, p.id, p.sku, p.name, 1, p.price, p.price, CASE WHEN p.sku <> 'NC' THEN 1 END
			FROM orders o JOIN products p ON p.workspace_id = o.workspace_id WHERE o.workspace_id = $1`,
	} {
		if _, err := pool.Exec(ctx, q, ws); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}

	reports := services.NewReportService(repository.NewReportRepository(repository.New(pool)), time.UTC)
	page := handlers.NewExecutiveHandler(render.NewRenderer(loadTemplates(t), false), reports)
	get := func(acct domain.Account, query string) (int, string) {
		t.Helper()
		rec := httptest.NewRecorder()
		asAccount(acct, http.HandlerFunc(page.Products)).ServeHTTP(rec,
			httptest.NewRequest(http.MethodGet, "/executive/products?"+query, nil))
		return rec.Code, rec.Body.String()
	}
	const period = "from=2026-11-01&to=2026-11-30"

	code, body := get(owner, period)
	if code != http.StatusOK {
		t.Fatalf("owner: %d", code)
	}
	for _, want := range []string{
		"=Mystery", "cost missing", `id="missing-costs"`, "1 product has no recorded cost on 1 sale",
		"Sales value without a cost: $500.00", "Page 1 of 2", "Total, all 102 products", "$803.00",
		"its cost still counts against that product here",
		"format=csv", "sort=margin",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("page missing %q", want)
		}
	}
	if strings.Contains(body, "$0.00") {
		t.Error("an unknown cost is shown as zero")
	}
	if n := strings.Count(body, `<th scope="row">`); n != 101 { // 100 products and the total
		t.Errorf("rows on page 1: %d", n)
	}
	if _, body := get(owner, period+"&page=2"); strings.Count(body, `<th scope="row">`) != 3 {
		t.Error("page 2 should hold the last two products and the total")
	}
	if _, body := get(owner, period+"&sort=profit"); strings.Contains(body, "=Mystery</a>") {
		t.Error("a product with unknown profit should sort last")
	}
	if _, body := get(owner, period+"&channel=online_pickup"); !strings.Contains(body, "No sales in this period") {
		t.Error("online only should be empty")
	}
	if _, body := get(owner, "from=2026-01-01&to=2026-01-31"); !strings.Contains(body, "No sales in this period") {
		t.Error("empty state")
	}
	if code, _ := get(owner, "from=2026-11-30&to=2026-11-01"); code != http.StatusBadRequest {
		t.Errorf("backwards range: %d", code)
	}

	// The download holds every product and the same figures.
	code, body = get(owner, period+"&format=csv")
	if code != http.StatusOK {
		t.Fatalf("csv: %d", code)
	}
	r := csv.NewReader(strings.NewReader(body))
	r.FieldsPerRecord = -1
	rows, err := r.ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 104 { // header, 102 products, total
		t.Fatalf("csv rows: %d", len(rows))
	}
	join := func(r []string) string { return strings.Join(r, "|") }
	if got := join(rows[1]); got != "'=Mystery|NC|1|500.00||||cost missing|USD" {
		t.Errorf("unknown cost row: %s", got)
	}
	if got := join(rows[2]); got != "Plain 1|P1|1|3.00|1.00|2.00|67||USD" {
		t.Errorf("known cost row: %s", got)
	}
	if got := join(rows[103]); got != "Total||102|803.00||||cost missing|USD" {
		t.Errorf("total row: %s", got)
	}

	if rows[0][8] != "Currency" || strings.HasPrefix(rows[0][0], "\ufeff") {
		t.Errorf("csv header: %q", rows[0])
	}

	// An old sale with no lines is not counted as a product.
	if _, err := pool.Exec(ctx, `INSERT INTO orders (workspace_id, customer_id, number, order_date, subtotal, total, status)
		SELECT $1, id, 2, '2026-10-05', 7, 7, 'fulfilled' FROM customers WHERE workspace_id = $1`, ws); err != nil {
		t.Fatal(err)
	}
	_, body = get(owner, "from=2026-10-01&to=2026-10-31")
	for _, want := range []string{"Sales with no products listed", "1 sale with no products listed has no recorded cost", `<th scope="row">Total</th>`} {
		if !strings.Contains(body, want) {
			t.Errorf("sale with no lines: missing %q", want)
		}
	}
	if _, body = get(owner, "from=2026-10-01&to=2026-11-30"); !strings.Contains(body, "Total, all 102 products") ||
		!strings.Contains(body, "1 product, plus sales with no products listed, have no recorded cost on 2 sales") {
		t.Error("the row with no products is counted as a product")
	}

	// Another business sees none of it, whatever it asks for.
	for _, query := range []string{period, period + "&format=csv"} {
		if _, body := get(other, query); strings.Contains(body, "Mystery") || strings.Contains(body, "Plain ") {
			t.Errorf("another business sees the products: %s", query)
		}
	}
	// Members, cashiers included, get the executive report's refusal.
	member := owner
	member.Role = domain.RoleMember
	for _, query := range []string{period, period + "&format=csv"} {
		if code, body := get(member, query); code != http.StatusForbidden || strings.Contains(body, "Mystery") ||
			!strings.Contains(body, "Only an owner or administrator can see reports.") {
			t.Errorf("member %s: %d %s", query, code, body)
		}
	}
}
