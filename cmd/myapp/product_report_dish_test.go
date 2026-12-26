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

	"aumkeeper/api/handlers"
	"aumkeeper/db"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

// A dish's cost on the products report is the owner's estimate, so its
// profit and margin are flagged incomplete on the page and in the CSV, and a
// dish with no estimate has no margin (#1158; founder decision, 25 Dec 2026).
func TestProductReportDishMargins(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_product_report_dish")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	owner := newAccount(t, ctx, pool, "owner@dish-report.test")
	owner.Role = domain.RoleOwner
	ws := owner.Workspace.ID

	// November: a dish with an estimate, a dish without one and a soda.
	// December: the dish with its estimate and the soda only.
	for _, q := range []string{
		`INSERT INTO customers (workspace_id, first_name, last_name) VALUES ($1, 'Ada', 'Buyer')`,
		`INSERT INTO products (workspace_id, sku, name, price, cost, track_stock) VALUES
			($1, 'FC', 'Fried chicken', 9, 3, false), ($1, 'CU', 'Curry', 10, 0, false), ($1, 'SO', 'Soda', 2, 1, true)`,
		`INSERT INTO orders (workspace_id, customer_id, number, order_date, subtotal, total, status)
			SELECT $1, id, 1, '2026-11-03', 30, 30, 'fulfilled' FROM customers WHERE workspace_id = $1`,
		`INSERT INTO order_items (order_id, product_id, sku, name, quantity, unit_price, line_total, unit_cost_snapshot, stock_tracked)
			SELECT o.id, p.id, p.sku, p.name, CASE p.sku WHEN 'FC' THEN 2 ELSE 1 END, p.price,
			       p.price * CASE p.sku WHEN 'FC' THEN 2 ELSE 1 END, NULLIF(p.cost, 0), p.track_stock
			FROM orders o JOIN products p ON p.workspace_id = o.workspace_id WHERE o.workspace_id = $1`,
		`INSERT INTO orders (workspace_id, customer_id, number, order_date, subtotal, total, status)
			SELECT $1, id, 2, '2026-12-03', 11, 11, 'fulfilled' FROM customers WHERE workspace_id = $1`,
		`INSERT INTO order_items (order_id, product_id, sku, name, quantity, unit_price, line_total, unit_cost_snapshot, stock_tracked)
			SELECT o.id, p.id, p.sku, p.name, 1, p.price, p.price, p.cost, p.track_stock
			FROM orders o JOIN products p ON p.workspace_id = o.workspace_id
			WHERE o.workspace_id = $1 AND o.number = 2 AND p.sku <> 'CU'`,
	} {
		if _, err := pool.Exec(ctx, q, ws); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}

	reports := services.NewReportService(repository.NewReportRepository(repository.New(pool)), time.UTC)
	page := handlers.NewExecutiveHandler(render.NewRenderer(loadTemplates(t), false), reports)
	get := func(query string) string {
		t.Helper()
		rec := httptest.NewRecorder()
		asAccount(owner, http.HandlerFunc(page.Products)).ServeHTTP(rec,
			httptest.NewRequest(http.MethodGet, "/executive/products?"+query, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: %d", query, rec.Code)
		}
		return rec.Body.String()
	}
	rows := func(query string) []string {
		t.Helper()
		r := csv.NewReader(strings.NewReader(get(query + "&format=csv")))
		r.FieldsPerRecord = -1
		all, err := r.ReadAll()
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, row := range all {
			out = append(out, strings.Join(row, "|"))
		}
		return out
	}

	const nov, dec = "from=2026-11-01&to=2026-11-30", "from=2026-12-01&to=2026-12-31"
	body := get(nov)
	for _, want := range []string{
		"$6.00<span class=\"est\">your estimate</span>", "$12.00<span class=\"est\">incomplete</span>",
		"67%<span class=\"est\">incomplete</span>", ">no estimate</a>", `id="dish-estimates"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("November page lacks %q", want)
		}
	}
	if strings.Count(body, `class="est"`) != 3 {
		t.Errorf("only the estimated dish's three figures are flagged: %d", strings.Count(body, `class="est"`))
	}
	got := rows(nov)
	for i, want := range []string{
		1: "Fried chicken|FC|2|18.00|6.00|12.00|67|made to order: cost is your estimate, margin incomplete|USD",
		2: "Curry|CU|1|10.00||||made to order: no cost estimate, margin missing|USD",
		3: "Soda|SO|1|2.00|1.00|1.00|50||USD",
		4: "Total||4|30.00||||cost missing; includes dishes|USD",
	} {
		if want != "" && (len(got) <= i || got[i] != want) {
			t.Errorf("November CSV row %d: %q, want %q", i, got, want)
		}
	}

	// With every cost known the total has one, flagged as resting on estimates.
	body = get(dec)
	for _, want := range []string{"$4.00<span class=\"est\">with estimates</span>", `id="dish-estimates"`} {
		if !strings.Contains(body, want) {
			t.Errorf("December page lacks %q", want)
		}
	}
	if got := rows(dec); len(got) != 4 || got[3] != "Total||2|11.00|4.00|7.00|64|includes your cost estimates for dishes, margin incomplete|USD" {
		t.Errorf("December CSV: %q", got)
	}

	// A business with no dishes sees none of it.
	if _, err := pool.Exec(ctx, `UPDATE order_items SET stock_tracked = true`); err != nil {
		t.Fatal(err)
	}
	if body := get(dec); strings.Contains(body, `class="est"`) || strings.Contains(body, "dish-estimates") {
		t.Error("a report with no dishes flags estimates")
	}
}
