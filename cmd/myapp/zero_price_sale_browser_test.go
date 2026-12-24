package main

import (
	"context"
	"net"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"aumkeeper/db"
	"aumkeeper/internal/render"

	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/chromedp"
)

// #1608: charging $0.00 because an item has no price is asked about once.
// Pressing again records it, so a gift still goes through. A double tap is not
// an answer, and going back to the sale asks again (#1635).
func TestNewSaleAsksBeforeChargingZeroForAnUnpricedItem(t *testing.T) {
	dbURL, chrome := needBrowser(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	base := "http://" + ln.Addr().String()
	t.Setenv("BASE_URL", base)
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_zero_price_sale")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	owner := seedScreenshotData(t, ctx, pool)["owner"]
	if _, err := pool.Exec(ctx, `UPDATE products SET price = 0 WHERE name = 'Everything bagel'`); err != nil {
		t.Fatal(err)
	}
	orders := func() (n int) {
		t.Helper()
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM orders`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	before := orders()
	templates := loadTemplates(t)
	t.Chdir("../..")
	srv := httptest.NewUnstartedServer(secureHandler(buildRoutes(render.NewRenderer(templates, false), pool), true))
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

	press := func(id string) chromedp.Action {
		return chromedp.Evaluate(`document.getElementById("`+id+`").click()`, nil)
	}
	var asked, path string
	if err := chromedp.Run(bctx,
		network.SetCookie("aumkeeper_session", owner).WithDomain("127.0.0.1").WithPath("/").WithHTTPOnly(true),
		chromedp.Navigate(base+"/addorder"),
		chromedp.Click(`.tile[data-name="Everything bagel"]`, chromedp.ByQuery),
		press("charge"),
		chromedp.WaitVisible("#complete", chromedp.ByQuery),
		press("complete"),
		chromedp.WaitVisible("#payErr", chromedp.ByQuery),
		chromedp.Text("#payErr", &asked, chromedp.ByQuery),
		chromedp.Evaluate(`location.pathname`, &path),
	); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(asked, "Everything bagel has no price") || path != "/addorder" || orders() != before {
		t.Fatalf("first press: %q at %s with %d new orders; want a question and no sale", asked, path, orders()-before)
	}
	// Two presses in one go are a double tap, here on a freshly opened payment
	// screen. Then the sale is opened again and asked about again.
	var doubled, reopened string
	if err := chromedp.Run(bctx,
		press("backToSale"), press("charge"),
		chromedp.Evaluate(`document.getElementById("complete").click(), document.getElementById("complete").click()`, nil),
		chromedp.WaitVisible("#payErr", chromedp.ByQuery),
		chromedp.Text("#payErr", &doubled, chromedp.ByQuery),
		chromedp.Sleep(time.Second),
		press("backToSale"), press("charge"),
		chromedp.WaitNotVisible("#payErr", chromedp.ByQuery),
		press("complete"),
		chromedp.WaitVisible("#payErr", chromedp.ByQuery),
		chromedp.Text("#payErr", &reopened, chromedp.ByQuery),
		chromedp.Evaluate(`location.pathname`, &path),
	); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(doubled, "has no price") || !strings.Contains(reopened, "has no price") || path != "/addorder" || orders() != before {
		t.Fatalf("double tap: %q; opened again: %q; at %s with %d new orders; want the question both times and no sale", doubled, reopened, path, orders()-before)
	}
	if err := chromedp.Run(bctx, chromedp.Sleep(time.Second), press("complete"), chromedp.WaitNotPresent("#payErr", chromedp.ByQuery),
		chromedp.WaitReady("body", chromedp.ByQuery), chromedp.Evaluate(`location.pathname`, &path)); err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(path, "/receipt") || orders() != before+1 {
		t.Errorf("second press: at %s with %d new orders; want the receipt and one sale", path, orders()-before)
	}
}
