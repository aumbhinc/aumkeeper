package main

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"

	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/chromedp"
)

// Until someone says what tax the business charges, the payment screen asks,
// and the sale can still be completed (#1618). "None" is an answer, kept once.
func TestNewSaleAsksAboutTaxUntilAnswered(t *testing.T) {
	ctx := context.Background()
	b, acct, pool := currencyOwner(t, ctx, "e2e_ask_tax", "US", "USD")
	ws := acct.Workspace.ID
	// Without a product the page offers to add one instead of the register.
	if _, err := services.NewProductService(repository.NewProductRepository(repository.New(pool))).CreateProduct(ctx, domain.Product{WorkspaceID: ws, SKU: "PIE", Name: "Pie", Price: 100, StockQuantity: 9}); err != nil {
		t.Fatal(err)
	}
	asked := func() bool { return strings.Contains(b.page("/addorder"), `id="taxAsk"`) }
	records := func() (n int) {
		t.Helper()
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM business_finance_changes WHERE workspace_id = $1 AND field = 'tax_rate'`, ws).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if !asked() || records() != 0 {
		t.Fatal("a business that never chose a rate isn't asked, or looking at the page recorded an answer")
	}
	for range 2 { // a double tap
		if rec := b.do(http.MethodPost, "/addorder/tax", url.Values{"rate": {"0"}}); rec.Code != http.StatusSeeOther {
			t.Fatalf("saying none: %d", rec.Code)
		}
	}
	if asked() {
		t.Error("still asked after answering that none is charged")
	}
	if n := records(); n != 1 {
		t.Errorf("%d records of the answer, want 1", n)
	}
	if got := taxOf(t, pool, ws); got != "||0.000" {
		t.Errorf("the answer changed the settings: %q", got)
	}
	if page := b.page("/settings/business"); !strings.Contains(page, "Said no sales tax is charged") {
		t.Error("the history doesn't show the answer")
	}
	// Setting a rate and later none is a choice too: not asked again.
	for _, rate := range []string{"8.25", "0"} {
		b.do(http.MethodPost, "/addorder/tax", url.Values{"rate": {rate}})
		if asked() {
			t.Errorf("asked again after choosing %s%%", rate)
		}
	}
}

// On a phone the question is on the payment screen itself. An empty box is
// no answer, and a rate changes the amount due of the sale in progress.
func TestPaymentScreenAsksAboutTaxOnPhone(t *testing.T) {
	_, chrome := needBrowser(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	base := "http://" + ln.Addr().String()
	t.Setenv("BASE_URL", base)
	ctx := context.Background()
	_, owner, pool := currencyOwner(t, ctx, "e2e_ask_tax_phone", "US", "USD")
	ws := owner.Workspace.ID
	repos := repository.New(pool)
	token := strings.Repeat("q", 43)
	if err := repository.NewAccountRepository(repos).CreateSession(ctx, owner.User.ID, scheduleTokenHash(token), time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := services.NewProductService(repository.NewProductRepository(repos)).CreateProduct(ctx, domain.Product{WorkspaceID: ws, SKU: "PIE", Name: "Pie", Price: 100, StockQuantity: 9}); err != nil {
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
	bctx, cancelT := context.WithTimeout(bctx, 60*time.Second)
	defer cancelT()

	var before, empty, after string
	var wide bool
	if err := chromedp.Run(bctx,
		chromedp.EmulateViewport(360, 740, chromedp.EmulateMobile),
		// Motion reduced, so the sheet isn't still sliding when it is tapped.
		emulation.SetEmulatedMedia().WithFeatures([]*emulation.MediaFeature{{Name: "prefers-reduced-motion", Value: "reduce"}}),
		network.SetCookie("aumkeeper_session", token).WithDomain("127.0.0.1").WithPath("/").WithHTTPOnly(true),
		chromedp.Navigate(base+"/addorder"),
		chromedp.Click(`.tile[data-name="Pie"]`, chromedp.ByQuery),
		chromedp.Click("#barCharge", chromedp.ByQuery),
		chromedp.WaitVisible("#taxAsk", chromedp.ByQuery),
		chromedp.Text("#dueAmt", &before, chromedp.ByQuery),
		chromedp.Evaluate(`document.documentElement.scrollWidth > innerWidth`, &wide),
		chromedp.Click("#taxAskSave", chromedp.ByQuery),
		chromedp.Text("#taxAskMsg", &empty, chromedp.ByQuery),
		chromedp.SendKeys("#taxAskRate", "8.25", chromedp.ByQuery),
		chromedp.Click("#taxAskSave", chromedp.ByQuery),
		chromedp.Poll(`document.getElementById("taxAsk").hidden`, nil, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Text("#dueAmt", &after, chromedp.ByQuery),
		chromedp.Click("#quick button", chromedp.ByQuery),
		chromedp.Poll(`document.getElementById("complete").getAttribute("aria-disabled") === "false"`, nil, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Click("#complete", chromedp.ByQuery),
		chromedp.WaitVisible(".paper", chromedp.ByQuery),
	); err != nil {
		t.Fatal(err)
	}
	if before != "$100.00" || !strings.Contains(empty, "Enter your rate") || after != "$108.25" || wide {
		t.Errorf("due %q, empty box %q, due with tax %q, wider than the phone %v", before, empty, after, wide)
	}
	var tax string
	if err := pool.QueryRow(ctx, `SELECT tax::text FROM orders WHERE workspace_id = $1`, ws).Scan(&tax); err != nil || tax != "8.25" {
		t.Errorf("sale recorded with tax %q (%v), want 8.25", tax, err)
	}
}
