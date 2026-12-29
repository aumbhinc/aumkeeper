package main

import (
	"context"
	"fmt"
	"net"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"aumkeeper/db"
	"aumkeeper/internal/repository"

	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/chromedp"
)

// On a phone, an owner says tax on purchases can be claimed back, records a
// bill with its tax and sees it in the report; no page runs off the screen
// (#1538). Set SCREENSHOT_DIR to keep the pictures.
func TestPurchaseTaxInBrowser(t *testing.T) {
	dbURL, chrome := needBrowser(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	base := "http://" + ln.Addr().String()
	t.Setenv("BASE_URL", base)
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_ptax_browser")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	acct := newAccount(t, ctx, pool, "asha@ptax.test")
	if _, err := pool.Exec(ctx, `UPDATE workspaces SET country = 'NP', currency = 'NPR', sales_tax_rate = 13 WHERE id = $1`, acct.Workspace.ID); err != nil {
		t.Fatal(err)
	}
	token := strings.Repeat("n", 43)
	if err := repository.NewAccountRepository(repository.New(pool)).CreateSession(ctx, acct.User.ID, scheduleTokenHash(token), nowPlusHour()); err != nil {
		t.Fatal(err)
	}
	order, product := taxOrder(t, ctx, pool, acct, 10000)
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
	open := func(path string) chromedp.Action {
		return chromedp.Tasks{chromedp.Navigate(base + path), chromedp.WaitVisible("h1", chromedp.ByQuery)}
	}
	run("choose", chromedp.EmulateViewport(390, 844),
		network.SetCookie("aumkeeper_session", token).WithDomain("127.0.0.1").WithPath("/").WithHTTPOnly(true),
		open(settingsPath), chromedp.Click("#change > summary", chromedp.ByQuery),
		chromedp.Click(`input[name="registration"][value="registered"]`, chromedp.ByQuery),
		chromedp.Click(`input[name="purchase_tax"][value="recoverable"]`, chromedp.ByQuery))
	look("settings-form")
	run("asked", chromedp.Click(`#bsForm button[value="save"]`, chromedp.ByQuery), chromedp.WaitVisible("#ask-title", chromedp.ByQuery))
	look("settings-question")
	run("confirmed", chromedp.Click(`button[value="confirm"]`, chromedp.ByQuery), chromedp.WaitVisible(".alert-notice", chromedp.ByQuery),
		open(order))
	look("bill-form")
	run("bill", chromedp.SendKeys(`input[name="amount"]`, "1130", chromedp.ByQuery), chromedp.SendKeys(`input[name="tax"]`, "130", chromedp.ByQuery),
		chromedp.SendKeys(`input[name="invoice"]`, "PW-7", chromedp.ByQuery), chromedp.Submit(`input[name="tax"]`, chromedp.ByQuery),
		chromedp.WaitVisible(".pu-banner.ok", chromedp.ByQuery))
	look("bill-recorded")
	var section string
	run("report", open("/executive"), chromedp.Text("#tax-on-books", &section, chromedp.ByQuery))
	if !strings.Contains(section, "Rs 130.00") || !strings.Contains(section, "Not a tax return") {
		t.Errorf("report: %s", section)
	}
	look("report")
	run("receive", open("/products/"+strconv.Itoa(product)+"?receive=1"))
	look("product-receive")
	run("purchasing", open("/purchasing"), chromedp.Evaluate(`document.querySelectorAll("main details").forEach(d => d.open = true)`, nil))
	look("new-order")
}
