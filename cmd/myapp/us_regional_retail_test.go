package main

import (
	"context"
	"errors"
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
	"aumkeeper/internal/config"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

func TestUSRegionalRetail(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_us_retail")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	repos := repository.New(pool)
	customers := services.NewCustomerService(repository.NewCustomerRepository(repos))
	products := services.NewProductService(repository.NewProductRepository(repos))
	orders := services.NewOrderService(repository.NewOrderRepository(repos), time.UTC)
	reports := services.NewReportService(repository.NewReportRepository(repos), time.UTC)
	h := handlers.NewOrdersHandler(render.NewRenderer(loadTemplates(t), false), orders, customers, products, time.UTC)

	// Rates are arbitrary configuration fixtures, not jurisdictional rates.
	for _, tc := range []struct {
		zone, state, zip, rate string
		tax, total             float64
	}{
		{"America/New_York", "Massachusetts", "02108", "1.125", 0.45, 40.45},
		{"America/Chicago", "Texas", "78701-1234", "2.25", 0.90, 40.90},
		{"America/Denver", "Colorado", "80202", "3.375", 1.35, 41.35},
		{"America/Los_Angeles", "California", "94102-1234", "4.5", 1.80, 41.80},
		{"America/Anchorage", "Alaska", "99501", "5.625", 2.25, 42.25},
		{"Pacific/Honolulu", "Hawaii", "96813-1234", "0", 0, 40},
	} {
		t.Run(tc.zone, func(t *testing.T) {
			owner := newAccount(t, ctx, pool, tc.zip+"@example.test")
			owner.Role = domain.RoleOwner
			owner.Workspace.TimeZone = tc.zone
			ws := owner.Workspace.ID
			workspaceCtx := handlers.WithAccount(ctx, owner)
			send := func(method, path string, form url.Values) *httptest.ResponseRecorder {
				req := httptest.NewRequest(method, path, strings.NewReader(form.Encode()))
				if form != nil {
					req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
					req.Header.Set("Accept", "application/json")
				}
				rec := httptest.NewRecorder()
				asAccount(owner, h).ServeHTTP(rec, req)
				return rec
			}

			c := domain.Customer{WorkspaceID: ws, Company: "Fixture customer", State: tc.state, ZipCode: "1234"}
			var validation services.CustomerErrors
			if _, err := customers.CreateCustomer(workspaceCtx, c); !errors.As(err, &validation) || validation["zipCode"] == "" {
				t.Fatalf("invalid ZIP accepted or wrong validation: %v", err)
			}
			c.ZipCode = tc.zip
			c, err := customers.CreateCustomer(workspaceCtx, c)
			if err != nil {
				t.Fatal(err)
			}
			saved, err := customers.GetCustomer(workspaceCtx, ws, c.ID)
			if err != nil || saved.ZipCode != tc.zip {
				t.Fatalf("stored ZIP %q, want %q: %v", saved.ZipCode, tc.zip, err)
			}

			p, err := products.CreateProduct(workspaceCtx, domain.Product{WorkspaceID: ws, SKU: "REGION", Name: "Retail fixture", Price: 40, StockQuantity: 1})
			if err != nil {
				t.Fatal(err)
			}
			if rec := send(http.MethodPost, "/addorder/tax", url.Values{"rate": {tc.rate}}); rec.Code != http.StatusOK {
				t.Fatalf("set configured tax: %d %s", rec.Code, rec.Body)
			}
			loc := config.BusinessLocation(workspaceCtx, time.UTC)
			firstCollectionDay := config.BusinessDate(time.Now(), loc)
			rec := send(http.MethodPost, "/addorder", url.Values{
				"token": {"regional-retail"}, "action": {"charge"}, "customer": {itoa(c.ID)},
				"orderDate": {firstCollectionDay.Format(time.DateOnly)}, "product": {itoa(p.ID)}, "quantity": {"1"},
				"payMethod": {"cash"}, "payAmount": {fmt.Sprintf("%.2f", tc.total)},
			})
			lastCollectionDay := config.BusinessDate(time.Now(), loc)
			receiptURL := rec.Header().Get("Location")
			if rec.Code != http.StatusSeeOther || !strings.HasSuffix(receiptURL, "/receipt") {
				t.Fatalf("record sale: %d %q %s", rec.Code, receiptURL, rec.Body)
			}
			receipt := send(http.MethodGet, receiptURL, nil)
			if receipt.Code != http.StatusOK || !strings.Contains(receipt.Body.String(), fmt.Sprintf("<span>Total</span><span class=\"num\">$%.2f</span>", tc.total)) {
				t.Fatalf("receipt total $%.2f missing (status %d)", tc.total, receipt.Code)
			}
			if taxLine := strings.Contains(receipt.Body.String(), "Sales tax ("+tc.rate+"%)"); taxLine != (tc.tax > 0) {
				t.Fatalf("configured tax line for rate %s present: %v", tc.rate, taxLine)
			}

			// A charged sale carries today's business date in the workspace's
			// time zone (#546), which is what the reports below must show.
			day := firstCollectionDay
			for _, delta := range []int{-1, 0, 1} {
				date := day.AddDate(0, 0, delta)
				report, err := reports.Executive(workspaceCtx, ws, date, date)
				if err != nil {
					t.Fatal(err)
				}
				sales, tax, count := 0.0, 0.0, 0
				if delta == 0 {
					sales, tax, count = p.Price, tc.tax, 1
				}
				if report.Orders != count || report.Sales != sales || report.SalesTax != tax ||
					len(report.DailySales) != 1 || !report.DailySales[0].Day.Equal(date) || report.DailySales[0].Amount != sales {
					t.Errorf("report %s: %d orders, sales %.2f, tax %.2f, collected %.2f, daily %+v",
						date.Format(time.DateOnly), report.Orders, report.Sales, report.SalesTax, report.Collected, report.DailySales)
				}
			}
			collection, err := reports.Executive(workspaceCtx, ws, firstCollectionDay, lastCollectionDay)
			if err != nil || collection.Collected != tc.total {
				t.Fatalf("local collection %s–%s: %.2f, want %.2f: %v",
					firstCollectionDay.Format(time.DateOnly), lastCollectionDay.Format(time.DateOnly), collection.Collected, tc.total, err)
			}
		})
	}
}
