package main

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"aumkeeper/api/handlers"
	"aumkeeper/db"
	"aumkeeper/internal/accounting"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

// #1490: once a month is closed, an order to be paid later can't be dated
// in it. It used to be accepted, and raised that month's sales when it was
// handed over.
func TestOrderCannotBeDatedInAClosedMonth(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_closed_month_order")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	repos := repository.New(pool)
	owner := newAccount(t, ctx, pool, "closed-owner@example.test")
	ws := owner.Workspace.ID
	customer, err := services.NewCustomerService(repository.NewCustomerRepository(repos)).CreateCustomer(ctx, domain.Customer{WorkspaceID: ws, Company: "Corner Cafe"})
	if err != nil {
		t.Fatal(err)
	}
	product, err := services.NewProductService(repository.NewProductRepository(repos)).CreateProduct(ctx, domain.Product{WorkspaceID: ws, SKU: "RICE", Name: "Rice", Price: 10, StockQuantity: 50})
	if err != nil {
		t.Fatal(err)
	}
	token := strings.Repeat("m", 43)
	if err := repository.NewAccountRepository(repos).CreateSession(ctx, owner.User.ID, scheduleTokenHash(token), time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	b := &browser{t: t, app: secureHandler(buildRoutes(render.NewRenderer(loadTemplates(t), false), pool), false),
		cookies: map[string]string{handlers.SessionCookie: token}}
	place := func(day time.Time, key string) (int, string) {
		t.Helper()
		rec := b.do(http.MethodPost, "/addorder", url.Values{
			"customer": {itoa(customer.ID)}, "orderDate": {day.Format(time.DateOnly)}, "token": {key},
			"product": {itoa(product.ID)}, "quantity": {"1"}})
		return rec.Code, rec.Body.String()
	}
	state := func() string {
		t.Helper()
		var orders, stock int
		if err := pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM orders WHERE workspace_id=$1), stock_quantity::int FROM products WHERE id=$2`, ws, product.ID).Scan(&orders, &stock); err != nil {
			t.Fatal(err)
		}
		return fmt.Sprintf("%d orders, %d in stock", orders, stock)
	}

	now := time.Now().UTC()
	closed := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC).AddDate(0, 0, -1)
	if code, body := place(closed, "before-close"); code != http.StatusSeeOther {
		t.Fatalf("before closing: %d %s", code, body)
	}
	if err := accounting.CloseBooks(ctx, pool, int64(ws), int64(owner.User.ID), closed); err != nil {
		t.Fatal(err)
	}
	before := state()

	for _, day := range []time.Time{closed, closed.AddDate(0, 0, -20)} {
		code, body := place(day, "late-"+day.Format(time.DateOnly))
		if code != http.StatusUnprocessableEntity || !strings.Contains(body, "Books are closed through") {
			t.Errorf("dated %s: %d, want 422 with the reason", day.Format(time.DateOnly), code)
		}
	}
	if got := state(); got != before {
		t.Errorf("a refused order left something behind: %s, was %s", got, before)
	}

	// Sending the first form again still leads to the order it placed.
	if code, _ := place(closed, "before-close"); code != http.StatusSeeOther || state() != before {
		t.Errorf("a repeated submit after closing: %d, %s", code, state())
	}
	// The first open day is fine.
	if code, body := place(closed.AddDate(0, 0, 1), "open-day"); code != http.StatusSeeOther {
		t.Errorf("first open day: %d %s", code, body)
	}
}
