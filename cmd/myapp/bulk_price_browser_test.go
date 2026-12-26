package main

import (
	"context"
	"fmt"
	"net"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"aumkeeper/db"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"

	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/chromedp"
)

// On a phone, an owner raises every price by typing an amount and nothing
// else, agrees to one below cost, and undoes it. No page runs off the screen
// (#1712). Set SCREENSHOT_DIR to keep the pictures.
func TestBulkPricesInBrowser(t *testing.T) {
	dbURL, chrome := needBrowser(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	base := "http://" + ln.Addr().String()
	t.Setenv("BASE_URL", base)
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_bulk_price_browser")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	acct := newAccount(t, ctx, pool, "mira@prices.test")
	token := strings.Repeat("p", 43)
	if err := repository.NewAccountRepository(repository.New(pool)).CreateSession(ctx, acct.User.ID, scheduleTokenHash(token), nowPlusHour()); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO products (workspace_id, sku, name, category, price, cost) VALUES
		($1, 'COLA', 'Classic cola in a twenty ounce plastic bottle', 'Cold drinks and refrigerated beverages', 1.99, 1.20),
		($1, 'WATER', 'Spring water', 'Cold drinks and refrigerated beverages', 1.00, 1.50)`, acct.Workspace.ID); err != nil {
		t.Fatal(err)
	}
	r := render.NewRenderer(loadTemplates(t), false)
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
	bctx, cancelT := context.WithTimeout(bctx, 120*time.Second)
	defer cancelT()

	run := func(what string, actions ...chromedp.Action) {
		t.Helper()
		if err := chromedp.Run(bctx, actions...); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	look := func(name string) {
		t.Helper()
		var over int64
		run(name, chromedp.Evaluate(`document.documentElement.scrollWidth - document.documentElement.clientWidth`, &over))
		if over > 0 {
			t.Errorf("%s runs %dpx off the screen", name, over)
		}
		if dir := os.Getenv("SCREENSHOT_DIR"); dir != "" {
			var png []byte
			run(name, chromedp.FullScreenshot(&png, 90))
			if err := os.WriteFile(fmt.Sprintf("%s/%s-390.png", dir, name), png, 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	wantPrices := func(when, want string) {
		t.Helper()
		var got string
		if err := pool.QueryRow(ctx, `SELECT string_agg(price::text, ' ' ORDER BY sku) FROM products WHERE workspace_id = $1`, acct.Workspace.ID).Scan(&got); err != nil || got != want {
			t.Errorf("%s: prices %q, want %q (%v)", when, got, want, err)
		}
	}
	q := chromedp.ByQuery
	button := `.form-actions form[action$="%s"] button`
	run("choose", chromedp.EmulateViewport(390, 844),
		network.SetCookie("aumkeeper_session", token).WithDomain("127.0.0.1").WithPath("/").WithHTTPOnly(true),
		chromedp.Navigate(base+"/products/prices"), chromedp.WaitVisible(`input[name="amount"]`, q),
		chromedp.Click("#tick-all input", q),
		// Typing in the amount box is enough to choose "By an amount".
		chromedp.SendKeys(`input[name="amount"]`, "0.25", q))
	look("prices-choose")
	var action string
	var ticked int
	run("chosen", chromedp.Evaluate(`document.querySelector('input[name="action"]:checked').value`, &action),
		chromedp.Evaluate(`document.querySelectorAll('#records input:checked').length`, &ticked))
	if action != "amount" || ticked != 2 {
		t.Errorf("chose %q for %d products", action, ticked)
	}
	run("check", chromedp.Click(`form[action="/products/prices/check"] .form-actions button`, q), chromedp.WaitVisible(".agree", q))
	look("prices-check")
	wantPrices("checked", "1.99 1.00")
	// Without the tick for the price below cost, the browser sends nothing.
	run("not agreed", chromedp.Click(fmt.Sprintf(button, "/apply"), q), chromedp.Sleep(300*time.Millisecond))
	wantPrices("not agreed", "1.99 1.00")
	run("apply", chromedp.Click(".agree input", q), chromedp.Click(fmt.Sprintf(button, "/apply"), q),
		chromedp.WaitVisible(fmt.Sprintf(button, "/undo"), q))
	look("prices-done")
	wantPrices("applied", "2.24 1.25")
	run("undo", chromedp.Click(fmt.Sprintf(button, "/undo"), q), chromedp.WaitNotPresent(fmt.Sprintf(button, "/undo"), q), chromedp.WaitVisible("h1", q))
	wantPrices("undone", "1.99 1.00")
}
