package main

// Park and resume a counter sale (#443) against a real database: parking
// posts nothing, one till resumes a sale, prices and stock are checked again
// on resume, and another business can't see or touch a parked sale.

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"

	"aumkeeper/api/handlers"
	"aumkeeper/db"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

// A parked cart keeps dine-in or takeaway, and a cart without a service is
// stored as it was before the field existed (#1156).
func TestParkedCartServiceJSON(t *testing.T) {
	for _, service := range []string{domain.OrderServiceDineIn, domain.OrderServiceTakeaway, ""} {
		raw, err := json.Marshal(services.ParkedCart{WalkIn: true, Service: service})
		if err != nil {
			t.Fatal(err)
		}
		if has := strings.Contains(string(raw), `"service"`); has != (service != "") {
			t.Errorf("service %q stored as %s", service, raw)
		}
		var got services.ParkedCart
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatal(err)
		}
		if got.Service != service {
			t.Errorf("service %q came back as %q", service, got.Service)
		}
	}
	var legacy services.ParkedCart
	if err := json.Unmarshal([]byte(`{"walk_in":true,"level":"retail","lines":[{"id":1,"qty":2,"unit":450}]}`), &legacy); err != nil {
		t.Fatal(err)
	}
	if legacy.Service != "" || len(legacy.Lines) != 1 {
		t.Errorf("legacy cart = %+v", legacy)
	}
}

// A parked cart keeps a chosen order date; the default "today" is not stored,
// as in carts parked before the field existed (#1308).
func TestParkedCartDateJSON(t *testing.T) {
	for _, date := range []string{"2026-12-06", ""} {
		raw, err := json.Marshal(services.ParkedCart{WalkIn: true, Date: date})
		if err != nil {
			t.Fatal(err)
		}
		if has := strings.Contains(string(raw), `"date"`); has != (date != "") {
			t.Errorf("date %q stored as %s", date, raw)
		}
		var got services.ParkedCart
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatal(err)
		}
		if got.Date != date {
			t.Errorf("date %q came back as %q", date, got.Date)
		}
	}
}

func TestParkedSales(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "parked_sales")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	repos := repository.New(pool)
	owner := newAccount(t, ctx, pool, "owner@parked.example")
	owner.Role = domain.RoleOwner
	other := newAccount(t, ctx, pool, "owner@elsewhere.example")
	other.Role = domain.RoleOwner
	ws := owner.Workspace.ID

	products := services.NewProductService(repository.NewProductRepository(repos))
	newProduct := func(sku, name string, price float64, stock int) domain.Product {
		t.Helper()
		p, err := products.CreateProductAs(ctx, domain.Product{WorkspaceID: ws, SKU: sku, Name: name, Unit: "each",
			Price: price, Cost: 1, StockQuantity: stock, Status: domain.ProductStatusActive}, owner.User)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	tea := newProduct("TEA", "Green tea", 4.50, 10)
	mug := newProduct("MUG", "Mug", 12.00, 3)
	svc := &services.ParkedSales{Store: repository.NewParkedSales(repos), Products: products, Limit: 5}

	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	count := func(sql string, args ...any) int {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx, sql, args...).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	stockOf := func(id int) int {
		return count(`SELECT stock_quantity FROM products WHERE id = $1`, id)
	}
	cart := func(lines ...services.ParkedLine) services.ParkedCart {
		return services.ParkedCart{WalkIn: true, Lines: lines}
	}
	park := func(label string, c services.ParkedCart) services.ParkedSummary {
		t.Helper()
		s, err := svc.Park(ctx, ws, owner.User, label, c)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	gone := func(err error) bool {
		var pe *services.ParkError
		return errors.As(err, &pe) && pe.Gone
	}

	t.Run("parking posts no sale, payment or stock movement", func(t *testing.T) {
		before := count(`SELECT COUNT(*) FROM orders WHERE workspace_id = $1`, ws)
		moves := count(`SELECT COUNT(*) FROM stock_movements WHERE workspace_id = $1`, ws)
		s := park("Blue jacket", cart(services.ParkedLine{ProductID: tea.ID, Qty: 2, Unit: 1}, services.ParkedLine{ProductID: mug.ID, Qty: 1}))
		if s.Items != 3 || s.Total != 2100 || s.Label != "Blue jacket" || s.ParkedBy == "" {
			t.Fatalf("summary = %+v", s)
		}
		if n := count(`SELECT COUNT(*) FROM orders WHERE workspace_id = $1`, ws); n != before {
			t.Fatalf("orders %d -> %d", before, n)
		}
		if n := count(`SELECT COUNT(*) FROM stock_movements WHERE workspace_id = $1`, ws); n != moves {
			t.Fatalf("stock movements %d -> %d", moves, n)
		}
		if stockOf(tea.ID) != 10 || stockOf(mug.ID) != 3 {
			t.Fatal("stock changed by parking")
		}
		list, err := svc.List(ctx, ws)
		if err != nil {
			t.Fatal(err)
		}
		if len(list) != 1 || list[0].ID != s.ID || list[0].ParkedBy != s.ParkedBy {
			t.Fatalf("list = %+v", list)
		}
		// Resuming brings the same cart back, with the server's prices (the
		// page sent a 1-cent unit; it was ignored).
		res, err := svc.Resume(ctx, ws, s.ID, owner.User, "")
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Changes) != 0 || len(res.Cart.Lines) != 2 || res.Cart.Lines[0].Unit != 450 || res.Cart.Lines[0].Qty != 2 || !res.Cart.WalkIn {
			t.Fatalf("resumed = %+v", res)
		}
		if list, _ := svc.List(ctx, ws); len(list) != 0 {
			t.Fatalf("still listed after resume: %+v", list)
		}
		if _, err := svc.Resume(ctx, ws, s.ID, owner.User, ""); !gone(err) || !strings.Contains(err.Error(), "already picked up") {
			t.Fatalf("second resume: %v", err)
		}
	})

	t.Run("dine-in or takeaway comes back with the sale", func(t *testing.T) {
		for _, service := range []string{domain.OrderServiceDineIn, domain.OrderServiceTakeaway, ""} {
			c := cart(services.ParkedLine{ProductID: tea.ID, Qty: 1})
			c.Service = service
			res, err := svc.Resume(ctx, ws, park("", c).ID, owner.User, "")
			if err != nil {
				t.Fatal(err)
			}
			if res.Cart.Service != service {
				t.Errorf("parked %q, resumed %q", service, res.Cart.Service)
			}
		}
	})

	t.Run("resume shows price, stock and catalog changes", func(t *testing.T) {
		cup := newProduct("CUP", "Paper cup", 0.25, 100)
		s := park("", cart(services.ParkedLine{ProductID: tea.ID, Qty: 4}, services.ParkedLine{ProductID: mug.ID, Qty: 2},
			services.ParkedLine{ProductID: cup.ID, Qty: 10}))
		exec(`UPDATE products SET price = 5.00 WHERE id = $1`, tea.ID)
		exec(`UPDATE products SET stock_quantity = 1 WHERE id = $1`, mug.ID)
		exec(`UPDATE products SET status = 'archived' WHERE id = $1`, cup.ID)
		res, err := svc.Resume(ctx, ws, s.ID, owner.User, "")
		if err != nil {
			t.Fatal(err)
		}
		kinds := map[string]services.ParkedChange{}
		for _, c := range res.Changes {
			kinds[c.Kind] = c
		}
		if p := kinds["price"]; p.ProductID != tea.ID || p.Was != 450 || p.Now != 500 {
			t.Fatalf("price change = %+v (all %+v)", p, res.Changes)
		}
		if st := kinds["stock"]; st.ProductID != mug.ID || !strings.Contains(st.Message, "Only 1") {
			t.Fatalf("stock change = %+v", st)
		}
		if rm := kinds["removed"]; rm.ProductID != cup.ID {
			t.Fatalf("removed = %+v", rm)
		}
		if len(res.Cart.Lines) != 2 || res.Cart.Lines[0].Unit != 500 || res.Total != 4*500+2*1200 {
			t.Fatalf("cart = %+v total %d", res.Cart, res.Total)
		}
		exec(`UPDATE products SET price = 4.50 WHERE id = $1`, tea.ID)
		exec(`UPDATE products SET stock_quantity = 3 WHERE id = $1`, mug.ID)
	})

	t.Run("another business can't see, resume or discard it", func(t *testing.T) {
		s := park("Theirs", cart(services.ParkedLine{ProductID: tea.ID, Qty: 1}))
		if list, _ := svc.List(ctx, other.Workspace.ID); len(list) != 0 {
			t.Fatalf("other business sees %+v", list)
		}
		if _, err := svc.Resume(ctx, other.Workspace.ID, s.ID, other.User, ""); !gone(err) || !strings.Contains(err.Error(), "not available") {
			t.Fatalf("other business resume: %v", err)
		}
		if err := svc.Discard(ctx, other.Workspace.ID, s.ID, other.User); !gone(err) {
			t.Fatalf("other business discard: %v", err)
		}
		// Nor park another business's product.
		if _, err := svc.Park(ctx, other.Workspace.ID, other.User, "", cart(services.ParkedLine{ProductID: tea.ID, Qty: 1})); err == nil {
			t.Fatal("parked another business's product")
		}
		if err := svc.Discard(ctx, ws, s.ID, owner.User); err != nil {
			t.Fatal(err)
		}
		if _, err := svc.Resume(ctx, ws, s.ID, owner.User, ""); !gone(err) || !strings.Contains(err.Error(), "discarded") {
			t.Fatalf("resume after discard: %v", err)
		}
	})

	t.Run("expired parked sales can't be resumed", func(t *testing.T) {
		s := park("Old", cart(services.ParkedLine{ProductID: tea.ID, Qty: 1}))
		exec(`UPDATE parked_sales SET expires_at = NOW() - INTERVAL '1 minute' WHERE id = $1`, s.ID)
		if list, _ := svc.List(ctx, ws); len(list) != 0 {
			t.Fatalf("expired sale listed: %+v", list)
		}
		if _, err := svc.Resume(ctx, ws, s.ID, owner.User, ""); !gone(err) || !strings.Contains(err.Error(), "expired") {
			t.Fatalf("resume expired: %v", err)
		}
	})

	t.Run("switching carts: only one till picks a sale up", func(t *testing.T) {
		s := park("Race", cart(services.ParkedLine{ProductID: tea.ID, Qty: 1}))
		var wg sync.WaitGroup
		errs := make([]error, 8)
		for i := range errs {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				_, errs[i] = svc.Resume(ctx, ws, s.ID, owner.User, "")
			}(i)
		}
		wg.Wait()
		won := 0
		for _, err := range errs {
			if err == nil {
				won++
			} else if !gone(err) {
				t.Fatalf("unexpected error: %v", err)
			}
		}
		if won != 1 {
			t.Fatalf("%d tills resumed the same sale", won)
		}
	})

	t.Run("bad carts and the open limit", func(t *testing.T) {
		for name, c := range map[string]services.ParkedCart{
			"empty":         cart(),
			"zero quantity": cart(services.ParkedLine{ProductID: tea.ID, Qty: 0}),
			"unknown":       cart(services.ParkedLine{ProductID: 999999, Qty: 1}),
			"bad pack":      cart(services.ParkedLine{ProductID: tea.ID, Pack: 999999, Qty: 1}),
			"bad level":     {Level: "vip", Lines: []services.ParkedLine{{ProductID: tea.ID, Qty: 1}}},
			"bad service":   {Service: "delivery", Lines: []services.ParkedLine{{ProductID: tea.ID, Qty: 1}}},
			"bad date":      {Date: "06/12/2026", Lines: []services.ParkedLine{{ProductID: tea.ID, Qty: 1}}},
		} {
			if _, err := svc.Park(ctx, ws, owner.User, "", c); err == nil {
				t.Errorf("%s: parked", name)
			}
		}
		exec(`UPDATE parked_sales SET status = 'discarded' WHERE workspace_id = $1`, ws)
		for i := 0; i < 5; i++ {
			park("", cart(services.ParkedLine{ProductID: tea.ID, Qty: 1}))
		}
		if _, err := svc.Park(ctx, ws, owner.User, "", cart(services.ParkedLine{ProductID: tea.ID, Qty: 1})); err == nil {
			t.Fatal("parked past the limit")
		}
		exec(`UPDATE parked_sales SET status = 'discarded' WHERE workspace_id = $1`, ws)
	})

	t.Run("http: park, list and resume as JSON; store sign-ins are refused", func(t *testing.T) {
		h := &handlers.ParkedSalesHandler{Sales: svc}
		mux := http.NewServeMux()
		mux.Handle("GET /addorder/parked", h)
		mux.Handle("POST /addorder/parked", h)
		mux.Handle("POST /addorder/parked/{id}/{action}", h)
		do := func(acct domain.Account, method, path, body string) (int, map[string]any) {
			t.Helper()
			req := httptest.NewRequest(method, path, strings.NewReader(body))
			if body != "" {
				req.Header.Set("Content-Type", "application/json")
			}
			rec := httptest.NewRecorder()
			asAccount(acct, mux).ServeHTTP(rec, req)
			var out map[string]any
			_ = json.Unmarshal(rec.Body.Bytes(), &out)
			return rec.Code, out
		}
		code, out := do(owner, "POST", "/addorder/parked", `{"label":"Till 2","cart":{"walk_in":true,"level":"retail","service":"takeaway","date":"2026-12-06","lines":[{"id":`+itoa(tea.ID)+`,"qty":2}]}}`)
		if code != http.StatusOK || out["sale"] == nil {
			t.Fatalf("park: %d %v", code, out)
		}
		id := int(out["sale"].(map[string]any)["id"].(float64))
		code, out = do(owner, "GET", "/addorder/parked", "")
		if code != http.StatusOK || len(out["parked"].([]any)) != 1 {
			t.Fatalf("list: %d %v", code, out)
		}
		store := owner
		store.StoreStaffID = 1
		if code, _ := do(store, "GET", "/addorder/parked", ""); code != http.StatusForbidden {
			t.Fatalf("store sign-in list: %d", code)
		}
		if code, _ := do(other, "POST", "/addorder/parked/"+itoa(id)+"/resume", `{}`); code != http.StatusConflict {
			t.Fatalf("other business resume: %d", code)
		}
		code, out = do(owner, "POST", "/addorder/parked/"+itoa(id)+"/resume", `{}`)
		if code != http.StatusOK || out["resumed"] == nil {
			t.Fatalf("resume: %d %v", code, out)
		}
		if got := out["resumed"].(map[string]any)["cart"].(map[string]any)["service"]; got != "takeaway" {
			t.Fatalf("resumed service = %v", got)
		}
		if got := out["resumed"].(map[string]any)["cart"].(map[string]any)["date"]; got != "2026-12-06" {
			t.Fatalf("resumed date = %v", got)
		}
		if got, _ := out["today"].(string); len(got) != len("2006-01-02") {
			t.Fatalf("today = %q", got)
		}
		if code, _ := do(owner, "POST", "/addorder/parked/"+itoa(id)+"/resume", `{}`); code != http.StatusConflict {
			t.Fatalf("second resume: %d", code)
		}
		if code, _ := do(owner, "POST", "/addorder/parked", `not json`); code != http.StatusBadRequest {
			t.Fatalf("bad body: %d", code)
		}
	})
}
