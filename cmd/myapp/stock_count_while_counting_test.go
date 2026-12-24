package main

import (
	"context"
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
)

// A sale made while someone is walking the shelves must not be put back
// into stock by the count they save afterwards (#1478).
func TestStockCountSaleWhileCounting(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_stock_count_while_counting")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	repos := repository.New(pool)
	orders := repository.NewOrderRepository(repos)
	owner := newAccount(t, ctx, pool, "counting-owner@example.test")
	ws := owner.Workspace.ID
	var apples int
	if err := pool.QueryRow(ctx, `INSERT INTO products (workspace_id, sku, name, price, stock_quantity) VALUES ($1, 'APP', 'Apples', 1, 10) RETURNING id`,
		ws).Scan(&apples); err != nil {
		t.Fatal(err)
	}
	token := strings.Repeat("w", 43)
	if err := repository.NewAccountRepository(repos).CreateSession(ctx, owner.User.ID, scheduleTokenHash(token), time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	b := &browser{t: t, app: secureHandler(buildRoutes(render.NewRenderer(loadTemplates(t), false), pool), false),
		cookies: map[string]string{"aumkeeper_session": token}}
	sell := func(n int) {
		t.Helper()
		if _, err := orders.Create(ctx, domain.Order{WorkspaceID: ws, WalkIn: true, Status: domain.OrderStatusOpen, OrderDate: time.Now(),
			Items: []domain.OrderItem{{ProductID: apples, Quantity: n}}}); err != nil {
			t.Fatal(err)
		}
	}
	stock := func() int {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx, `SELECT stock_quantity FROM products WHERE id = $1`, apples).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	hidden := regexp.MustCompile(`type="hidden" name="(\w+)" value="([^"]*)"`)
	open := func(page string) url.Values {
		form := url.Values{}
		for _, m := range hidden.FindAllStringSubmatch(page, -1) {
			form.Set(m[1], m[2])
		}
		return form
	}
	field := "count-" + strconv.Itoa(apples)

	form := open(b.page("/products/counts"))
	sell(2) // while counting

	// A typo first: the form shown again still knows when it was opened.
	form.Set(field, "-1")
	rec := b.do(http.MethodPost, "/products/counts", form)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("negative count: %d", rec.Code)
	}
	form = open(rec.Body.String())
	form.Set(field, "10")
	rec = b.do(http.MethodPost, "/products/counts", form)
	review := rec.Header().Get("Location")
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("save count: %d", rec.Code)
	}
	page := b.page(review)
	if !strings.Contains(page, "Stock changed by −2 since you counted") || !strings.Contains(page, "stock becomes 8") {
		t.Fatalf("the sale made while counting is not shown:\n%s", page)
	}
	if rec := b.do(http.MethodPost, review, url.Values{"action": {"post"}}); rec.Code != http.StatusConflict {
		t.Fatalf("posting without a choice: %d", rec.Code)
	}
	b.do(http.MethodPost, review, url.Values{"action": {"post"}, "apply-" + strconv.Itoa(apples): {"keep"}})
	if got := stock(); got != 8 {
		t.Fatalf("stock %d after counting 10 and selling 2 meanwhile, want 8", got)
	}

	// Nothing sold meanwhile: no question, and the count applies as before.
	form = open(b.page("/products/counts"))
	form.Set(field, "7")
	review = b.do(http.MethodPost, "/products/counts", form).Header().Get("Location")
	if page := b.page(review); strings.Contains(page, "since you counted") {
		t.Fatal("a quiet count asked for a choice")
	}
	b.do(http.MethodPost, review, url.Values{"action": {"post"}})
	if got := stock(); got != 7 {
		t.Fatalf("stock %d, want 7", got)
	}
}
