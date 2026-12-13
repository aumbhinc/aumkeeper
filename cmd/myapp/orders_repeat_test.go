package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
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

// Repeat order (#439): an earlier order fills the sale form with its items
// at today's prices, leaves out what is no longer sold, notes short stock,
// and never crosses workspaces.
func TestRepeatOrderPrefillsTheSale(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_repeat_order")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	repos := repository.New(pool)
	products := services.NewProductService(repository.NewProductRepository(repos))
	customers := services.NewCustomerService(repository.NewCustomerRepository(repos))
	orders := services.NewOrderService(repository.NewOrderRepository(repos), nil)
	r := render.NewRenderer(loadTemplates(t), false)
	owner := newAccount(t, ctx, pool, "repeat-owner@example.com")
	owner.Role = domain.RoleOwner
	ws := owner.Workspace.ID
	other := newAccount(t, ctx, pool, "repeat-other@example.com")

	mk := func(sku, name, status string, stock int) domain.Product {
		t.Helper()
		p, err := products.CreateProductAs(ctx, domain.Product{WorkspaceID: ws, SKU: sku, Name: name, Unit: "each", Status: status, Price: 3, Cost: 1, StockQuantity: stock}, domain.User{})
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	rice := mk("RP-RICE", "Rice", domain.ProductStatusActive, 10)
	tea := mk("RP-TEA", "Tea", domain.ProductStatusActive, 5)
	old := mk("RP-OLD", "Old soda", domain.ProductStatusActive, 5)
	carl, err := customers.CreateCustomer(ctx, domain.Customer{WorkspaceID: ws, FirstName: "Carl", LastName: "Ng", Status: domain.CustomerActive})
	if err != nil {
		t.Fatal(err)
	}
	order, err := orders.CreateOrder(ctx, domain.Order{WorkspaceID: ws, CustomerID: carl.ID, Items: []domain.OrderItem{
		{ProductID: rice.ID, Quantity: 2}, {ProductID: tea.ID, Quantity: 3}, {ProductID: old.ID, Quantity: 1},
	}})
	if err != nil {
		t.Fatal(err)
	}
	// After the order: the soda is discontinued and stock for the tea runs low.
	if _, err := pool.Exec(ctx, `UPDATE products SET status = 'discontinued' WHERE id = $1`, old.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE products SET stock_quantity = 1 WHERE id = $1`, tea.ID); err != nil {
		t.Fatal(err)
	}

	h := handlers.NewOrdersHandler(r, orders, customers, products, time.UTC)
	mux := http.NewServeMux()
	mux.Handle("/addorder", asAccount(owner, h))
	get := func(target string) string {
		t.Helper()
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, target, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s: %d", target, rec.Code)
		}
		return rec.Body.String()
	}

	body := get("/addorder?repeat=" + strconv.Itoa(order.ID))
	if !strings.Contains(body, "Repeated ORD-") {
		t.Fatal("repeat should say which order it came from")
	}
	if !strings.Contains(body, "Old soda is no longer sold") {
		t.Error("a discontinued item should be left out with a note")
	}
	if !strings.Contains(body, "Only 1 of Tea in stock") {
		t.Error("short stock should be noted before confirming")
	}
	// The item is on the form as a line: a selected product with its quantity.
	if !strings.Contains(body, `<option value="`+strconv.Itoa(rice.ID)+`" data-price="3" selected>`) || !strings.Contains(body, `name="quantity" inputmode="numeric" value="2"`) {
		t.Error("the repeated item should be on the sale form as a line with its quantity")
	}

	if body := get("/addorder?repeat=999999"); !strings.Contains(body, "could not be found") {
		t.Error("an unknown order should say so")
	}
	otherMux := http.NewServeMux()
	otherMux.Handle("/addorder", asAccount(other, h))
	rec := httptest.NewRecorder()
	otherMux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/addorder?repeat="+strconv.Itoa(order.ID), nil))
	if b := rec.Body.String(); strings.Contains(b, "Repeated ORD-") || strings.Contains(b, `<option value="`+strconv.Itoa(rice.ID)+`" data-price="3" selected>`) {
		t.Error("another workspace must not see or repeat this order")
	}
}
