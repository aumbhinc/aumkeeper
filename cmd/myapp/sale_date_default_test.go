package main

import (
	"context"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"aumkeeper/internal/config"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

// An order sent with no date, as the New sale screen now sends one whose
// date was left alone, is dated on the business's own day (#1380).
func TestPayLaterOrderWithNoDateIsDatedToday(t *testing.T) {
	ctx := context.Background()
	owner, acct, pool := signedInOwner(t, ctx, "e2e_sale_date_default")
	ws := acct.Workspace.ID
	repos := repository.New(pool)
	cust, err := services.NewCustomerService(repository.NewCustomerRepository(repos)).CreateCustomer(ctx, domain.Customer{WorkspaceID: ws, FirstName: "Dana", LastName: "Ko", Email: "dana@example.test"})
	if err != nil {
		t.Fatal(err)
	}
	p, err := services.NewProductService(repository.NewProductRepository(repos)).CreateProduct(ctx, domain.Product{WorkspaceID: ws, SKU: "MUG", Name: "Mug", Price: 12, StockQuantity: 5})
	if err != nil {
		t.Fatal(err)
	}
	form := regexp.MustCompile(`name="token" id="token" value="([^"]+)"`).FindStringSubmatch(owner.page("/addorder"))
	if len(form) != 2 {
		t.Fatal("sale page did not provide a submission token")
	}
	rec := owner.do(http.MethodPost, "/addorder", url.Values{
		"token": {form[1]}, "customer": {strconv.Itoa(cust.ID)}, "action": {"save"},
		"product": {strconv.Itoa(p.ID)}, "quantity": {"1"}, "orderDate": {""},
	})
	if rec.Code != http.StatusSeeOther || !strings.HasPrefix(rec.Header().Get("Location"), "/orders") {
		t.Fatalf("save for later: status %d, redirect %q", rec.Code, rec.Header().Get("Location"))
	}
	var tz string
	var got time.Time
	if err := pool.QueryRow(ctx, `SELECT w.time_zone, o.order_date FROM orders o JOIN workspaces w ON w.id = o.workspace_id
		WHERE o.workspace_id = $1 AND o.customer_id = $2`, ws, cust.ID).Scan(&tz, &got); err != nil {
		t.Fatal(err)
	}
	loc, err := config.ParseBusinessLocation(tz)
	if err != nil {
		loc = config.Location()
	}
	if want := config.BusinessDate(time.Now(), loc).Format(time.DateOnly); got.Format(time.DateOnly) != want {
		t.Fatalf("order with no date is dated %s, want the business's today %s", got.Format(time.DateOnly), want)
	}
}
