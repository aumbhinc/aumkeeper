package main

import (
	"context"
	"net"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"aumkeeper/db"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"

	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/chromedp"
)

// The New sale page's own totals follow the business's setting (#1339): VAT
// inside the price leaves the total at the shelf price, and the server
// charges the same. The settings page's "Use 13%" fills the box and saves nothing.
func TestNewSaleTotalsWithVATInsideInBrowser(t *testing.T) {
	dbURL, chrome := needBrowser(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	base := "http://" + ln.Addr().String()
	t.Setenv("BASE_URL", base)
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_tax_browser")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	owner := newAccount(t, ctx, pool, "vat@browser.test")
	ws := owner.Workspace.ID
	if _, err := pool.Exec(ctx, `UPDATE workspaces SET country = 'NP', currency = 'NPR' WHERE id = $1`, ws); err != nil {
		t.Fatal(err)
	}
	token := strings.Repeat("v", 43)
	repos := repository.New(pool)
	if err := repository.NewAccountRepository(repos).CreateSession(ctx, owner.User.ID, scheduleTokenHash(token), time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := services.NewProductService(repository.NewProductRepository(repos)).CreateProduct(ctx, domain.Product{WorkspaceID: ws, SKU: "SHAWL", Name: "Shawl", Price: 199.99, StockQuantity: 9}); err != nil {
		t.Fatal(err)
	}
	r := nprRenderer(t)
	t.Chdir("../..")
	srv := httptest.NewUnstartedServer(secureHandler(buildRoutes(r, pool), true))
	srv.Listener.Close()
	srv.Listener = ln
	srv.Start()
	defer srv.Close()
	allocCtx, cancelAlloc := chromeAllocator(ctx, chrome)
	defer cancelAlloc()
	bctx, cancel := newChrome(t, allocCtx)
	defer cancel()
	bctx, cancelT := context.WithTimeout(bctx, 90*time.Second)
	defer cancelT()
	shot := func(name string) chromedp.Action {
		return chromedp.ActionFunc(func(ctx context.Context) error {
			dir := os.Getenv("SCREENSHOT_DIR")
			if dir == "" {
				return nil
			}
			var png []byte
			if err := chromedp.FullScreenshot(&png, 90).Do(ctx); err != nil {
				return err
			}
			return os.WriteFile(dir+"/"+name, png, 0o644)
		})
	}

	var typed string
	if err := chromedp.Run(bctx,
		chromedp.EmulateViewport(1280, 900),
		network.SetCookie("aumkeeper_session", token).WithDomain("127.0.0.1").WithPath("/").WithHTTPOnly(true),
		chromedp.Navigate(base+"/settings/business"),
		chromedp.Click("#change > summary", chromedp.ByQuery),
		chromedp.Click("#useSuggested", chromedp.ByQuery),
		chromedp.Value("#taxRate", &typed, chromedp.ByQuery),
		shot("tax-settings.png"),
	); err != nil {
		t.Fatal(err)
	}
	if got := taxOf(t, pool, ws); typed != "13" || got != "||0.000" {
		t.Fatalf("after tapping Use 13%%: box %q, saved %q", typed, got)
	}

	for _, tc := range []struct {
		inclusive          bool
		label, tax, total  string
		charged, chargeTax float64
	}{
		{true, "Includes VAT (13%)", "Rs 23.01", "Rs 199.99", 199.99, 23.01},
		{false, "VAT (13%)", "Rs 26.00", "Rs 225.99", 225.99, 26},
	} {
		finance := repository.NewFinanceRepository(repos)
		set, err := finance.Get(ctx, ws)
		if err != nil {
			t.Fatal(err)
		}
		set.Rate, set.Inclusive = 13, tc.inclusive
		if err := finance.Save(ctx, ws, owner.User.ID, set); err != nil {
			t.Fatal(err)
		}
		var label, tax, total string
		if err := chromedp.Run(bctx,
			chromedp.Navigate(base+"/addorder"),
			chromedp.Click(`.tile[data-name="Shawl"]`, chromedp.ByQuery),
			chromedp.WaitVisible("#sTotal", chromedp.ByQuery),
			chromedp.TextContent("#lTaxSum", &label, chromedp.ByQuery),
			chromedp.TextContent("#sTaxSum", &tax, chromedp.ByQuery),
			chromedp.TextContent("#sTotal", &total, chromedp.ByQuery),
			shot("new-sale-"+tc.total+".png"),
			chromedp.Click("#charge", chromedp.ByQuery),
			chromedp.Click("#quick button", chromedp.ByQuery),
			chromedp.Click("#complete", chromedp.ByQuery),
			chromedp.WaitVisible(".paper", chromedp.ByQuery),
			shot("receipt-"+tc.total+".png"),
		); err != nil {
			t.Fatal(err)
		}
		// The page's symbols are #1334's second part; compare the amounts.
		number := func(s string) string { return strings.TrimLeft(s, "$Rs ") }
		if label != tc.label || number(tax) != number(tc.tax) || number(total) != number(tc.total) {
			t.Errorf("inclusive %v: page shows %q %s, total %s, want %+v", tc.inclusive, label, tax, total, tc)
		}
		var charged, chargedTax float64
		if err := pool.QueryRow(ctx, `SELECT total::float8, tax::float8 FROM orders WHERE workspace_id = $1 ORDER BY id DESC LIMIT 1`, ws).Scan(&charged, &chargedTax); err != nil {
			t.Fatal(err)
		}
		if charged != tc.charged || chargedTax != tc.chargeTax {
			t.Errorf("inclusive %v: charged %v with tax %v, want %+v", tc.inclusive, charged, chargedTax, tc)
		}
	}
}
