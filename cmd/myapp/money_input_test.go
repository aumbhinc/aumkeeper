package main

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

// A business in rupees through the real app (#1337): amounts typed with its
// own symbols and grouping are saved exactly, and dollars are refused on
// every form with nothing saved.
func TestRupeeBusinessTypesAmounts(t *testing.T) {
	ctx := context.Background()
	owner, acct, pool := signedInOwner(t, ctx, "e2e_money_input")
	ws := acct.Workspace.ID
	if _, err := pool.Exec(ctx, `UPDATE workspaces SET country = 'NP', currency = 'NPR' WHERE id = $1`, ws); err != nil {
		t.Fatal(err)
	}
	one := func(sql string, args ...any) (v string) {
		t.Helper()
		if err := pool.QueryRow(ctx, sql, args...).Scan(&v); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
		return v
	}
	refused := func(path string, form url.Values, status int) {
		t.Helper()
		rec := owner.do(http.MethodPost, path, form)
		if rec.Code != status || !strings.Contains(rec.Body.String(), "Amounts here are in Rs, not $.") {
			t.Errorf("dollars on %s: status %d, want %d and the reason", path, rec.Code, status)
		}
	}
	saved := func(path string, form url.Values) {
		t.Helper()
		if rec := owner.do(http.MethodPost, path, form); rec.Code != http.StatusSeeOther {
			t.Fatalf("rupees on %s: status %d", path, rec.Code)
		}
	}

	product := url.Values{"name": {"Generator"}, "sku": {"GEN"}, "unit": {"each"}, "status": {"active"},
		"price": {"$50"}, "cost": {"रु १००"}, "stockQuantity": {"5"}}
	refused("/addproduct", product, http.StatusUnprocessableEntity)
	if n := one(`SELECT count(*)::text FROM products WHERE workspace_id = $1`, ws); n != "0" {
		t.Fatalf("%s products after a refused price", n)
	}
	product.Set("price", "Rs 1,23,456.50")
	saved("/addproduct", product)
	id := one(`SELECT id::text FROM products WHERE workspace_id = $1`, ws)
	prices := func() string {
		t.Helper()
		return one(`SELECT price::text || ' ' || cost::text FROM products WHERE id = $1`, id)
	}
	if got := prices(); got != "123456.50 100.00" {
		t.Fatalf("saved price and cost: %s", got)
	}

	edit := url.Values{"name": {"Generator"}, "sku": {"GEN"}, "unit": {"each"}, "status": {"active"}, "price": {"$50"}, "cost": {"100"}}
	version := func() {
		t.Helper()
		var at time.Time
		if err := pool.QueryRow(ctx, `SELECT updated_at FROM products WHERE id = $1`, id).Scan(&at); err != nil {
			t.Fatal(err)
		}
		edit.Set("version", at.Format(time.RFC3339Nano))
	}
	version()
	refused("/products/"+id, edit, http.StatusUnprocessableEntity)
	refused("/products/"+id+"/tiers", url.Values{"tiers": {"2+ $40"}}, http.StatusUnprocessableEntity)
	refused("/products/"+id+"/packs", url.Values{"units": {"2"}, "packPrice": {"$90"}}, http.StatusUnprocessableEntity)
	refused("/products/"+id+"/online", url.Values{"onlinePrice": {"$50"}}, http.StatusUnprocessableEntity)
	if got := prices(); got != "123456.50 100.00" {
		t.Fatalf("price and cost after refused changes: %s", got)
	}
	edit.Set("price", "रु 1,20,000")
	saved("/products/"+id, edit)
	if got := prices(); got != "120000.00 100.00" {
		t.Fatalf("changed price: %s", got)
	}

	sale := url.Values{"token": {"rupee-sale-0001"}, "customer": {"walkin"}, "action": {"charge"},
		"product": {id}, "quantity": {"1"}, "discount": {"Rs 1,000"}, "payMethod": {"cash"}, "payAmount": {"$119,000"}, "tendered": {"1,19,000"}}
	refused("/addorder", sale, http.StatusUnprocessableEntity)
	if n := one(`SELECT count(*)::text FROM orders WHERE workspace_id = $1`, ws); n != "0" {
		t.Fatalf("%s orders after a refused payment", n)
	}
	sale.Set("payAmount", "Rs 1,19,000")
	saved("/addorder", sale)
	if got := one(`SELECT total::text FROM orders WHERE workspace_id = $1`, ws); got != "119000.00" {
		t.Errorf("order total: %s", got)
	}

	check := url.Values{"token": {"rupee-check"}, "label": {"Generator"}, "price": {"$12.50"}, "cost": {"7"}, "fixed": {"0"}, "units": {"4"}}
	refused("/pricing-checks", check, http.StatusBadRequest)
	check.Set("price", "Rs 1,250")
	saved("/pricing-checks", check)
	if got := one(`SELECT price_cents::text FROM pricing_checks WHERE workspace_id = $1`, ws); got != "125000" {
		t.Errorf("pricing check: %s", got)
	}
}
