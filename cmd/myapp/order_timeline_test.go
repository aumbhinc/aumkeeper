package main

import (
	"context"
	"html"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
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

// End-to-end: an owner finds a sale by receipt number and reads its history.
// Another business gets nothing back.
func TestOrderTimelineFlow(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_order_timeline")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	repos := repository.New(pool)
	owner := newAccount(t, ctx, pool, "owner-timeline@example.com")
	owner.Role = domain.RoleOwner
	stranger := newAccount(t, ctx, pool, "stranger-timeline@example.com")
	stranger.Role = domain.RoleOwner

	product, err := repository.NewProductRepository(repos).Create(ctx, domain.Product{
		WorkspaceID: owner.Workspace.ID, SKU: "TL-E2E", Name: "Lentils", Unit: "each", Price: 3,
		Cost: 1, StockQuantity: 10, Status: domain.ProductStatusActive,
	}, owner.User)
	if err != nil {
		t.Fatal(err)
	}
	day := time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC)
	sale, err := repository.NewOrderRepository(repos).CreateSale(ctx, domain.Order{
		WorkspaceID: owner.Workspace.ID, WalkIn: true, OrderDate: day, CreatedBy: owner.User, Status: domain.OrderStatusOpen,
		Items: []domain.OrderItem{{ProductID: product.ID, Quantity: 2}},
	}, []domain.InvoicePayment{{Amount: 6, Method: domain.PayCard}}, owner.User.ID, day)
	if err != nil {
		t.Fatal(err)
	}

	r := render.NewRenderer(loadTemplates(t), false)
	mux := http.NewServeMux()
	timeline := services.NewOrderTimelineService(repository.NewOrderRepository(repos), repository.NewOrderTimelineRepository(repos))
	h := handlers.NewOrderTimelineHandler(r, timeline, nil)
	mux.Handle("GET /orders/find", h)
	mux.Handle("GET /orders/{id}/timeline", h)

	page := func(acct domain.Account, target string) (int, string) {
		t.Helper()
		rec := httptest.NewRecorder()
		asAccount(acct, mux).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, target, nil))
		return rec.Code, html.UnescapeString(rec.Body.String())
	}

	// The lookup form shows with no search.
	if code, body := page(owner, "/orders/find"); code != http.StatusOK || !strings.Contains(body, `name="q"`) || strings.Contains(body, "No orders match") {
		t.Fatalf("empty lookup: %d", code)
	}
	// Find the sale by receipt number, and link to its history.
	code, body := page(owner, "/orders/find?q=ORD-0001")
	link := regexp.MustCompile(`href="/orders/(\d+)/timeline"`).FindStringSubmatch(body)
	if code != http.StatusOK || link == nil || !strings.Contains(body, "ORD-0001") {
		t.Fatalf("find by receipt: %d %s", code, body)
	}
	if want := "/orders/" + strconv.Itoa(sale.ID) + "/timeline"; link[0] != `href="`+want+`"` {
		t.Fatalf("link %s, want %s", link[0], want)
	}
	// The history reads in words: the sale, the payment, the stock it took.
	code, body = page(owner, "/orders/"+strconv.Itoa(sale.ID)+"/timeline")
	if code != http.StatusOK || !strings.Contains(body, "Sale placed") || !strings.Contains(body, "Payment received") ||
		!strings.Contains(body, "Lentils -2") || !strings.Contains(body, "Card") {
		t.Fatalf("timeline: %d %s", code, body)
	}
	// Searching by name, with a filter that excludes the sale, finds nothing.
	if _, body := page(owner, "/orders/find?q=walk&status=cancelled"); !strings.Contains(body, "No orders match") {
		t.Fatal("status filter did not narrow the search")
	}
	// Another business cannot find or read it.
	if _, body := page(stranger, "/orders/find?q=ORD-0001"); strings.Contains(body, "/timeline") {
		t.Fatal("another business sees the order")
	}
	if code, body := page(stranger, "/orders/"+strconv.Itoa(sale.ID)+"/timeline"); code != http.StatusNotFound || !strings.Contains(body, "not found") {
		t.Fatalf("stranger timeline: %d", code)
	}
}
