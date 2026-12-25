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
	"aumkeeper/internal/config"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"

	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/chromedp"
)

// On a phone, an owner pays two bills at once and records a credit with the
// page's own forms, and no page runs off the screen (#1732). Set
// SCREENSHOT_DIR to keep the pictures.
func TestPayablesInBrowser(t *testing.T) {
	dbURL, chrome := needBrowser(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	base := "http://" + ln.Addr().String()
	t.Setenv("BASE_URL", base)
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_payables_browser")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	acct := newAccount(t, ctx, pool, "mira@payables.test")
	token := strings.Repeat("v", 43)
	if err := repository.NewAccountRepository(repository.New(pool)).CreateSession(ctx, acct.User.ID, scheduleTokenHash(token), nowPlusHour()); err != nil {
		t.Fatal(err)
	}
	s, err := repository.CreateSupplier(ctx, pool, acct.Workspace.ID, repository.SupplierInput{Name: "Hill Beverage and Snack Distributors"}, acct.User)
	if err != nil {
		t.Fatal(err)
	}
	today := config.BusinessDate(time.Now(), config.Location())
	first := supplierBill(t, ctx, pool, acct, s.ID, 100000, "HB-2026-000123", today.AddDate(0, 0, -45))
	second := supplierBill(t, ctx, pool, acct, s.ID, 20000, "HB-2026-000124", today.AddDate(0, 0, -5))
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
	q := chromedp.ByQuery
	tick := func(id int64) chromedp.Action {
		return chromedp.Click(fmt.Sprintf(`input[name="bill"][type="checkbox"][value="%d"]`, id), q)
	}
	amount := fmt.Sprintf(`input[name="amount-%d"]`, first)
	run("pay", chromedp.EmulateViewport(390, 844),
		network.SetCookie("aumkeeper_session", token).WithDomain("127.0.0.1").WithPath("/").WithHTTPOnly(true),
		chromedp.Navigate(base+"/purchasing/payables"), chromedp.WaitVisible("h1", q), tick(first), tick(second),
		chromedp.SetValue(amount, "600.00", q),
		chromedp.Evaluate(`document.querySelector('select[name="account"]').selectedIndex = 2`, nil))
	look("payables")
	var notice, total string
	run("paid", chromedp.Click(".py-pay button", q), chromedp.WaitVisible(".py-banner.ok", q), chromedp.Text(".py-total", &total, q))
	if total != "$400.00" {
		t.Errorf("after paying: %s", total)
	}
	run("credit", chromedp.Click(".py-credit summary", q), chromedp.WaitVisible(`.py-credit input[name="amount"]`, q),
		chromedp.SendKeys(`.py-credit input[name="amount"]`, "50", q), chromedp.SendKeys(`.py-credit input[name="number"]`, "CN-1", q),
		chromedp.SetValue(`.py-credit select`, "allowance", q))
	look("payables-credit")
	// The payment's notice goes first, so the one waited for is the credit's.
	run("credited", chromedp.Evaluate(`document.querySelector(".py-banner.ok").remove()`, nil),
		chromedp.Click(".py-credit button", q), chromedp.WaitVisible(".py-banner.ok", q),
		chromedp.Text(".py-banner.ok", &notice, q), chromedp.Text(".py-total", &total, q))
	if total != "$350.00" || !strings.Contains(notice, "Credit recorded") {
		t.Errorf("after the credit: %s, %s", notice, total)
	}
	run("statement", chromedp.Navigate(fmt.Sprintf("%s/purchasing/suppliers/%d/statement", base, s.ID)), chromedp.WaitVisible("h1", q))
	look("supplier-statement")
}
