package main

import (
	"context"
	"errors"
	"fmt"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"

	"aumkeeper/api/handlers"
	"aumkeeper/db"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/mail"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
)

// countingMail is a Mailer that concurrent requests can share.
type countingMail struct {
	mu   sync.Mutex
	sent int
}

func (m *countingMail) Send(context.Context, mail.Message) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sent++
	return nil
}

// TestGuestCheckoutReleaseGates covers the #117 release gates for live
// pickup order submission through the public routes, with orders enabled:
// cross-site requests, quotes reused across stores or tampered with,
// invalid contact details, the shared write budget, a burst of repeated
// submits, and shoppers racing for the last unit.
func TestGuestCheckoutReleaseGates(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	t.Setenv("BASE_URL", "https://app.test")
	t.Setenv("STOREFRONT_BASE_DOMAIN", "")
	t.Setenv("STOREFRONT_ORDERS_ENABLED", "true")
	t.Setenv("CHECKOUT_SIGNING_KEY", strings.Repeat("k", 32))
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_checkout_gates")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}

	products := repository.NewProductRepository(repository.New(pool))
	newStore := func(slug string) domain.Account {
		t.Helper()
		owner := newAccount(t, ctx, pool, slug+"@example.test")
		if err := repository.SaveStorefront(ctx, pool, owner.Workspace.ID, repository.Storefront{WorkspaceID: owner.Workspace.ID, Slug: slug, DisplayName: slug, PickupAddress: "12 Main St", Enabled: true}); err != nil {
			t.Fatal(err)
		}
		return owner
	}
	newProduct := func(owner domain.Account, name string, stock int) int {
		t.Helper()
		p, err := products.Create(ctx, domain.Product{WorkspaceID: owner.Workspace.ID, Name: name, SKU: strings.ToUpper(name[:3]), Price: 12, StockQuantity: stock, Status: domain.ProductStatusActive}, owner.User)
		if err != nil {
			t.Fatal(err)
		}
		if err := repository.SaveOnlinePublishing(ctx, pool, owner.Workspace.ID, p.ID, repository.OnlinePublishing{Published: true, PriceCents: 1000, Pickup: true}); err != nil {
			t.Fatal(err)
		}
		return p.ID
	}
	ownerA, ownerB := newStore("shop-a"), newStore("shop-b")
	alert := func(acct domain.Account, ws int, wantCode int, wantBody string) {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/dashboard/pickup-alert?summary=1&workspace="+strconv.Itoa(ws), nil)
		rec := httptest.NewRecorder()
		asAccount(acct, handlers.NewPickupAlertHandler(pool)).ServeHTTP(rec, req)
		if rec.Code != wantCode || strings.TrimSpace(rec.Body.String()) != wantBody || rec.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("pickup alert returned %d %q, want %d %q", rec.Code, rec.Body.String(), wantCode, wantBody)
		}
	}
	ownerA.Role, ownerB.Role = domain.RoleOwner, domain.RoleOwner
	alert(ownerA, ownerA.Workspace.ID, http.StatusOK, `{"latest":0,"open":0}`)
	alert(ownerB, ownerA.Workspace.ID, http.StatusForbidden, "Forbidden")
	member := ownerA
	member.Role = domain.RoleMember
	alert(member, ownerA.Workspace.ID, http.StatusForbidden, "Forbidden")
	coffee := newProduct(ownerA, "Coffee", 10)
	loaf := newProduct(ownerA, "Last loaf", 1)
	tea := newProduct(ownerB, "Tea", 10)

	mailer := &countingMail{}
	app := secureHandler(buildRoutesWithMailer(render.NewRenderer(loadTemplates(t), false), pool, mailer), false)
	serve := func(req *http.Request) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, req)
		return rec
	}
	quotePattern := regexp.MustCompile(`name="quote" value="([^"]+)"`)
	// quote fills a cart as visitor ip and returns its signed checkout quote.
	quote := func(ip, slug string, productID, qty int) string {
		t.Helper()
		form := url.Values{"qty_" + strconv.Itoa(productID): {strconv.Itoa(qty)}}
		req := httptest.NewRequest(http.MethodPost, "https://app.test/shop/"+slug+"/cart", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", "https://app.test")
		req.RemoteAddr = ip + ":1234"
		rec := serve(req)
		cookies := rec.Result().Cookies()
		if rec.Code != http.StatusOK || len(cookies) != 1 {
			t.Fatalf("add to cart in %s: status %d", slug, rec.Code)
		}
		req = httptest.NewRequest(http.MethodGet, "https://app.test/shop/"+slug+"/cart/checkout", nil)
		req.AddCookie(cookies[0])
		req.RemoteAddr = ip + ":1234"
		rec = serve(req)
		match := quotePattern.FindStringSubmatch(rec.Body.String())
		if rec.Code != http.StatusOK || match == nil {
			t.Fatalf("checkout in %s: status %d, no quote", slug, rec.Code)
		}
		return html.UnescapeString(match[1])
	}
	// submitFrom places an order as visitor ip; site and origin are the
	// Sec-Fetch-Site and Origin headers, each left out when empty.
	submitFrom := func(ip, slug, signed, email, site, origin string) *httptest.ResponseRecorder {
		form := url.Values{"quote": {signed}, "name": {"Ana Lee"}, "email": {email}, "phone": {"555-0100"}}
		req := httptest.NewRequest(http.MethodPost, "https://app.test/shop/"+slug+"/cart/checkout", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		if site != "" {
			req.Header.Set("Sec-Fetch-Site", site)
		}
		req.RemoteAddr = ip + ":1234"
		return serve(req)
	}
	// submit places an order from the store's own page.
	submit := func(ip, slug, signed, email, site string) *httptest.ResponseRecorder {
		return submitFrom(ip, slug, signed, email, site, "https://app.test")
	}
	count := func(query string, args ...any) int {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx, query, args...).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	orders := func(owner domain.Account) int {
		return count(`SELECT count(*) FROM orders WHERE workspace_id = $1`, owner.Workspace.ID)
	}
	stock := func(id int) int {
		return count(`SELECT stock_quantity FROM products WHERE id = $1`, id)
	}

	t.Run("cross-site submit is refused", func(t *testing.T) {
		signed := quote("192.0.2.10", "shop-a", coffee, 1)
		for _, c := range []struct{ site, origin string }{
			{"cross-site", "https://app.test"},
			{"same-site", "https://app.test"},
			{"", "https://evil.test"}, // older browser on another site
			{"", "null"},
			{"", ""}, // no browser headers at all
		} {
			if rec := submitFrom("192.0.2.10", "shop-a", signed, "ana@example.test", c.site, c.origin); rec.Code != http.StatusForbidden {
				t.Errorf("Sec-Fetch-Site %q, Origin %q: status %d, want 403", c.site, c.origin, rec.Code)
			}
		}
		if n := orders(ownerA); n != 0 {
			t.Fatalf("cross-site submits placed %d orders", n)
		}
	})

	t.Run("quote is bound to its store and signature", func(t *testing.T) {
		signed := quote("192.0.2.11", "shop-a", coffee, 1)
		if rec := submit("192.0.2.11", "shop-b", signed, "ana@example.test", "same-origin"); rec.Code != http.StatusBadRequest {
			t.Errorf("shop A's quote at shop B: status %d, want 400", rec.Code)
		}
		tampered := signed[:len(signed)-2] + "AA"
		if tampered == signed {
			tampered = signed[:len(signed)-2] + "BB"
		}
		if rec := submit("192.0.2.11", "shop-a", tampered, "ana@example.test", "same-origin"); rec.Code != http.StatusBadRequest {
			t.Errorf("tampered quote: status %d, want 400", rec.Code)
		}
		if rec := submit("192.0.2.11", "shop-a", "", "ana@example.test", "same-origin"); rec.Code != http.StatusBadRequest {
			t.Errorf("missing quote: status %d, want 400", rec.Code)
		}
		if a, b := orders(ownerA), orders(ownerB); a != 0 || b != 0 {
			t.Fatalf("invalid quotes placed orders: shop A %d, shop B %d", a, b)
		}
	})

	t.Run("invalid contact details are refused", func(t *testing.T) {
		signed := quote("192.0.2.12", "shop-a", coffee, 1)
		for _, email := range []string{"", "not-an-email", "Ana <ana@example.test>", strings.Repeat("a", 250) + "@example.test"} {
			if rec := submit("192.0.2.12", "shop-a", signed, email, "same-origin"); rec.Code != http.StatusBadRequest {
				t.Errorf("email %q: status %d, want 400", email, rec.Code)
			}
		}
		if n := orders(ownerA); n != 0 || stock(coffee) != 10 {
			t.Fatalf("invalid details placed %d orders, stock %d", n, stock(coffee))
		}
	})

	t.Run("order submission shares the write budget", func(t *testing.T) {
		const visitor = "192.0.2.13"
		signed := quote(visitor, "shop-a", coffee, 1)
		if _, err := pool.Exec(ctx, `
			INSERT INTO rate_limit_hits (key, window_start, hits)
			SELECT $1, date_trunc('minute', now()) + offset_by, 30
			FROM (VALUES (interval '0 seconds'), (interval '1 minute')) AS windows(offset_by)
			ON CONFLICT (key, window_start) DO UPDATE SET hits = 30
		`, "shop-write:"+visitor); err != nil {
			t.Fatal(err)
		}
		rec := submit(visitor, "shop-a", signed, "ana@example.test", "same-origin")
		if rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") == "" {
			t.Fatalf("exhausted visitor: status %d, want 429 with Retry-After", rec.Code)
		}
		if n := orders(ownerA); n != 0 {
			t.Fatalf("rate-limited submit placed %d orders", n)
		}
	})

	t.Run("concurrent repeated submits place one order", func(t *testing.T) {
		const visitor = "192.0.2.14"
		signed := quote(visitor, "shop-a", coffee, 2)
		const attempts = 8
		codes := make([]int, attempts)
		bodies := make([]string, attempts)
		cleared := make([]bool, attempts)
		var wg sync.WaitGroup
		for i := range attempts {
			wg.Add(1)
			go func() {
				defer wg.Done()
				rec := submit(visitor, "shop-a", signed, "replay@example.test", "same-origin")
				codes[i], bodies[i] = rec.Code, rec.Body.String()
				// Placed or repeated, the store-wide cart must be emptied,
				// or a retry after a lost response invites a second order.
				for _, c := range rec.Result().Cookies() {
					if c.Name == "aum_cart" && c.Path == "/shop/shop-a" && c.MaxAge < 0 && c.Domain == "" {
						cleared[i] = true
					}
				}
				if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
					t.Errorf("order response Cache-Control = %q, want no-store", cc)
				}
			}()
		}
		wg.Wait()
		placed := 0
		for i, code := range codes {
			switch code {
			case http.StatusCreated:
				placed++
				if !cleared[i] {
					t.Errorf("placed submit %d (201) does not delete the store-wide cart cookie", i)
				}
			case http.StatusConflict:
				// A repeat must not reveal the order's code or contents.
				if !strings.Contains(bodies[i], "already placed") || strings.Contains(bodies[i], "ORD-") || strings.Contains(bodies[i], "Coffee") {
					t.Errorf("repeat submit page leaks order details or is unclear")
				}
				if !cleared[i] {
					t.Errorf("repeat submit %d (409) does not delete the store-wide cart cookie", i)
				}
			default:
				t.Errorf("submit %d: status %d", i, code)
			}
		}
		if placed != 1 {
			t.Fatalf("placed %d orders from one quote, want 1 (codes %v)", placed, codes)
		}
		if n := orders(ownerA); n != 1 {
			t.Errorf("shop A has %d orders, want 1", n)
		}
		if got := stock(coffee); got != 8 {
			t.Errorf("coffee stock = %d, want 8 (taken once)", got)
		}
		if n := count(`SELECT count(*) FROM customers WHERE workspace_id = $1 AND lower(email) = 'replay@example.test'`, ownerA.Workspace.ID); n != 1 {
			t.Errorf("guest customers = %d, want 1", n)
		}
		if n := orders(ownerB); n != 0 || stock(tea) != 10 {
			t.Errorf("shop B changed: %d orders, tea stock %d", n, stock(tea))
		}
	})

	t.Run("shoppers racing for the last unit", func(t *testing.T) {
		const shoppers = 6
		quotes := make([]string, shoppers)
		for i := range shoppers {
			quotes[i] = quote("192.0.2."+strconv.Itoa(20+i), "shop-a", loaf, 1)
		}
		before := orders(ownerA)
		codes := make([]int, shoppers)
		bodies := make([]string, shoppers)
		var wg sync.WaitGroup
		for i := range shoppers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				rec := submit("192.0.2."+strconv.Itoa(20+i), "shop-a", quotes[i], "racer"+strconv.Itoa(i)+"@example.test", "same-origin")
				codes[i], bodies[i] = rec.Code, rec.Body.String()
			}()
		}
		wg.Wait()
		placed := 0
		for i, code := range codes {
			switch {
			case code == http.StatusCreated:
				placed++
			case code == http.StatusConflict && strings.Contains(bodies[i], "sold out"):
			default:
				t.Errorf("shopper %d: status %d", i, code)
			}
		}
		if placed != 1 {
			t.Fatalf("%d shoppers bought the last loaf, want 1 (codes %v)", placed, codes)
		}
		if got := stock(loaf); got != 0 {
			t.Errorf("loaf stock = %d, want 0", got)
		}
		if n := orders(ownerA) - before; n != 1 {
			t.Errorf("race placed %d orders, want 1", n)
		}
		if n := count(`SELECT count(*) FROM order_items WHERE product_id = $1`, loaf); n != 1 {
			t.Errorf("order lines for the last loaf = %d, want 1", n)
		}
	})

	// Safari before 16.4 and some in-app browsers send Origin but not
	// Sec-Fetch-Site. Their shoppers must still be able to order (#144).
	t.Run("older browser without Sec-Fetch-Site can order", func(t *testing.T) {
		const visitor = "192.0.2.40"
		signed := quote(visitor, "shop-b", tea, 1)
		if rec := submitFrom(visitor, "shop-b", signed, "safari@example.test", "", "https://app.test"); rec.Code != http.StatusCreated {
			t.Fatalf("order with matching Origin only: status %d, want 201", rec.Code)
		}
		if n := orders(ownerB); n != 1 || stock(tea) != 9 {
			t.Errorf("shop B: %d orders, tea stock %d; want 1 order, stock 9", n, stock(tea))
		}
	})
	alert(ownerA, ownerA.Workspace.ID, http.StatusOK, `{"latest":2,"open":2}`)
	alert(ownerB, ownerB.Workspace.ID, http.StatusOK, `{"latest":1,"open":1}`)

	// An order nobody has accepted escalates after the threshold, and
	// acknowledging it stops the escalation (#529). Checkout is unaffected.
	t.Run("unattended pickup orders escalate until acknowledged", func(t *testing.T) {
		const wait = `UPDATE orders SET created_at = NOW() - INTERVAL '1 hour' WHERE workspace_id = $1 AND channel = 'online_pickup'`
		if _, err := pool.Exec(ctx, wait, ownerA.Workspace.ID); err != nil {
			t.Fatal(err)
		}
		alert(ownerA, ownerA.Workspace.ID, http.StatusOK, `{"latest":2,"open":2,"overdue":2}`)
		// Another business's orders are not counted.
		alert(ownerB, ownerB.Workspace.ID, http.StatusOK, `{"latest":1,"open":1}`)
		if _, err := pool.Exec(ctx, `
			UPDATE pickup_workflows SET stage = 'accepted', accepted_at = NOW()
			WHERE order_id = (SELECT id FROM orders WHERE workspace_id = $1 AND channel = 'online_pickup' AND number = 1)`, ownerA.Workspace.ID); err != nil {
			t.Fatal(err)
		}
		alert(ownerA, ownerA.Workspace.ID, http.StatusOK, `{"latest":2,"open":2,"overdue":1}`)
	})

	t.Run("pickup tasks follow the committed order", func(t *testing.T) {
		repos := repository.New(pool)
		tasks := repository.NewTaskRepository(repos)
		orderRepo := repository.NewOrderRepository(repos)
		rows, err := tasks.List(ctx, ownerA.Workspace.ID, repository.TaskFilter{})
		if err != nil || len(rows) != 2 {
			t.Fatalf("want one task each for two successful orders, got %d (%v)", len(rows), err)
		}
		for _, task := range rows {
			order, err := orderRepo.Get(ctx, ownerA.Workspace.ID, task.PickupOrderID)
			if err != nil {
				t.Fatal(err)
			}
			if task.StaffID != 0 || task.Status != domain.TaskTodo || !strings.Contains(task.Notes, fmt.Sprintf("$%.2f", order.Total)) {
				t.Fatalf("invalid pickup task: %+v", task)
			}
		}

		other, err := tasks.List(ctx, ownerB.Workspace.ID, repository.TaskFilter{})
		if err != nil || len(other) != 1 || other[0].PickupOrderID == rows[0].PickupOrderID {
			t.Fatalf("unexpected tasks for the other store: %v (%v)", other, err)
		}
		task := other[0]
		var stepCount int
		var first string
		if err := pool.QueryRow(ctx, `
			SELECT COUNT(*), (array_agg(title ORDER BY id))[1]
			FROM task_issues WHERE task_id = $1
		`, task.ID).Scan(&stepCount, &first); err != nil || stepCount != 5 || first != "Pick 1 × Tea" {
			t.Fatalf("got %d steps starting with %q (%v)", stepCount, first, err)
		}
		// Online pickups are cancelled by declining them (#760).
		if err := orderRepo.SetStatus(ctx, ownerB.Workspace.ID, task.PickupOrderID, domain.OrderStatusCancelled); !errors.Is(err, repository.ErrPickupDeclineRequired) {
			t.Fatalf("cancel outside the decline contract: %v", err)
		}
		if _, err := repository.NewPickupWorkflowRepository(repos).Transition(ctx, ownerB.Workspace.ID, task.PickupOrderID, repository.PickupAction{
			Action: "decline", Version: 0, EventKey: "checkout-gates-decline-0001", Reason: "Out of tea", Actor: ownerB.User,
		}); err != nil {
			t.Fatal(err)
		}
		cancelled, err := tasks.Get(ctx, ownerB.Workspace.ID, task.ID)
		if err != nil || cancelled.Status != domain.TaskCancelled || cancelled.CancelReason != "Pickup order cancelled" {
			t.Fatalf("cancelled order left an unfinished task: %+v (%v)", cancelled, err)
		}
	})
}
