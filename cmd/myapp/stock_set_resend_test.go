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

// "Counted the shelf" and "Correction" set a total, so the same form
// arriving again after a sale must not put the sold units back (#1518).
func TestStockSetTotalResentAfterSale(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_stock_set_resend")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	repos := repository.New(pool)
	orders := repository.NewOrderRepository(repos)
	owner := newAccount(t, ctx, pool, "resend-owner@example.test")
	ws := owner.Workspace.ID
	p, err := repository.NewProductRepository(repos).Create(ctx, domain.Product{WorkspaceID: ws, SKU: "APP", Name: "Apples",
		Unit: "each", Price: 1, StockQuantity: 12, Status: domain.ProductStatusActive}, owner.User)
	if err != nil {
		t.Fatal(err)
	}
	token := strings.Repeat("r", 43)
	if err := repository.NewAccountRepository(repos).CreateSession(ctx, owner.User.ID, scheduleTokenHash(token), time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	b := &browser{t: t, app: secureHandler(buildRoutes(render.NewRenderer(loadTemplates(t), false), pool), false),
		cookies: map[string]string{"aumkeeper_session": token}}
	page := "/products/" + strconv.Itoa(p.ID)
	stockForm := regexp.MustCompile(`(?s)id="stockForm".*?</form>`)
	hidden := regexp.MustCompile(`type="hidden" name="(\w+)" value="([^"]*)"`)
	// filled is the stock form as the product page shows it now.
	filled := func(reason string, n int) url.Values {
		t.Helper()
		form := url.Values{"reason": {reason}, "quantity": {strconv.Itoa(n)}, "note": {"shelf"}}
		for _, m := range hidden.FindAllStringSubmatch(stockForm.FindString(b.page(page)), -1) {
			form.Set(m[1], m[2])
		}
		return form
	}
	send := func(form url.Values) (int, string) {
		rec := b.do(http.MethodPost, page+"/stock", form)
		return rec.Code, rec.Body.String()
	}
	sell := func(n int) {
		t.Helper()
		if _, err := orders.Create(ctx, domain.Order{WorkspaceID: ws, WalkIn: true, Status: domain.OrderStatusOpen, OrderDate: time.Now(),
			Items: []domain.OrderItem{{ProductID: p.ID, Quantity: n}}}); err != nil {
			t.Fatal(err)
		}
	}
	stock := func() int {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx, `SELECT stock_quantity FROM products WHERE id = $1`, p.ID).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	for _, reason := range []string{domain.StockCounted, domain.StockCorrection} {
		target := stock() - 2
		form := filled(reason, target)
		if code, _ := send(form); code != http.StatusSeeOther {
			t.Fatalf("%s: %d", reason, code)
		}
		// A double tap is the same save, not an error.
		if code, _ := send(form); code != http.StatusSeeOther || stock() != target {
			t.Fatalf("%s repeated: %d, stock %d", reason, code, stock())
		}
		sell(3)
		send(form)
		if got := stock(); got != target-3 {
			t.Fatalf("%s resent after a sale: stock %d, want %d", reason, got, target-3)
		}
	}

	// A count that matched saves no movement; resent after a sale it must
	// still not put the units back.
	before := stock()
	form := filled(domain.StockCounted, before)
	if code, _ := send(form); code != http.StatusSeeOther {
		t.Fatalf("matching count: %d", code)
	}
	sell(1)
	code, body := send(form)
	if code != http.StatusConflict || !strings.Contains(body, "Stock is "+strconv.Itoa(before-1)+" now") || stock() != before-1 {
		t.Fatalf("matching count resent after a sale: %d, stock %d", code, stock())
	}
	// Entering it again on a fresh page works.
	if code, _ := send(filled(domain.StockCounted, 1)); code != http.StatusSeeOther || stock() != 1 {
		t.Fatalf("fresh count: %d, stock %d", code, stock())
	}
}
