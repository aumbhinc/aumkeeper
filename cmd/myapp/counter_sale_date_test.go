package main

import (
	"context"
	"fmt"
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

// #546: a charge dated other than today (a page left open past midnight, or
// a typed date) charges nothing, comes back dated today with a message, and
// the second press charges.
func TestCounterChargeResetsStaleDate(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_sale_date")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	repos := repository.New(pool)
	customers := services.NewCustomerService(repository.NewCustomerRepository(repos))
	products := services.NewProductService(repository.NewProductRepository(repos))
	orders := services.NewOrderService(repository.NewOrderRepository(repos), time.UTC)
	h := handlers.NewOrdersHandler(render.NewRenderer(loadTemplates(t), false), orders, customers, products, time.UTC)
	owner := newAccount(t, ctx, pool, "saledate@example.test")
	ws := owner.Workspace.ID
	p, err := products.CreateProduct(ctx, domain.Product{WorkspaceID: ws, SKU: "DATE", Name: "Date fixture", Price: 10, StockQuantity: 5})
	if err != nil {
		t.Fatal(err)
	}
	count := func() int {
		var n int
		if err := pool.QueryRow(ctx, "SELECT COUNT(*) FROM orders WHERE workspace_id = $1", ws).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	charge := func(date string) *httptest.ResponseRecorder {
		form := url.Values{"token": {"stale-date"}, "action": {"charge"}, "customer": {"walkin"}, "orderDate": {date},
			"product": {itoa(p.ID)}, "quantity": {"1"}, "payMethod": {"cash"}, "payAmount": {"10.00"}}
		req := httptest.NewRequest(http.MethodPost, "/addorder", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		asAccount(owner, h).ServeHTTP(rec, req)
		return rec
	}

	now := time.Now().UTC()
	today := now.Format(time.DateOnly)
	for _, stale := range []string{now.AddDate(0, 0, -1).Format(time.DateOnly), now.AddDate(0, 0, 1).Format(time.DateOnly)} {
		rec := charge(stale)
		body := rec.Body.String()
		if rec.Code != http.StatusUnprocessableEntity || count() != 0 {
			t.Fatalf("%s: status %d, orders %d; want refused with nothing saved", stale, rec.Code, count())
		}
		if !strings.Contains(body, fmt.Sprintf(`id="orderDate" name="orderDate" value="%s"`, today)) ||
			!strings.Contains(body, fmt.Sprintf(`data-today="%s"`, today)) ||
			!strings.Contains(body, "The date was reset to today (") {
			t.Fatalf("%s: form must be dated %s with the reset message", stale, today)
		}
	}
	rec := charge(today)
	if rec.Code != http.StatusSeeOther || count() != 1 {
		t.Fatalf("second press: status %d, orders %d; want charged once", rec.Code, count())
	}
}
