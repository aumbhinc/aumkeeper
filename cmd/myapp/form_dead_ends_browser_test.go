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

// #1607: an owner corrects a form, saves, and presses Back. The page came
// from a form, so the browser can't show it again. That isn't lost internet,
// and the way on must not send the form a second time.
func TestBackAfterCorrectedFormIsNotOffline(t *testing.T) {
	dbURL, chrome := needBrowser(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	base := "http://" + ln.Addr().String()
	t.Setenv("BASE_URL", base)

	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_form_dead_ends")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	owner := seedScreenshotData(t, ctx, pool)["owner"]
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

	submit := chromedp.Evaluate(`document.querySelector('input[name="name"]').form.requestSubmit()`, nil)
	var controlled, invalid bool
	var saved, heading, body, link, landed string
	if err := chromedp.Run(bctx,
		network.SetCookie("aumkeeper_session", owner).WithDomain("127.0.0.1").WithPath("/").WithHTTPOnly(true),
		chromedp.EmulateViewport(390, 844, chromedp.EmulateMobile),
		chromedp.Navigate(base+"/addproduct"),
		chromedp.Evaluate(`navigator.serviceWorker.register("/sw.js").then(() => navigator.serviceWorker.ready).then(() => new Promise(r => { const f = () => navigator.serviceWorker.controller ? r(true) : setTimeout(f, 50); f(); }))`, &controlled, awaitPromise),
		// A mistake: a price that is not an amount. Browser checks are off,
		// as when the form gets past them.
		chromedp.Evaluate(`document.querySelector('input[name="name"]').form.noValidate = true`, nil),
		chromedp.SetValue(`input[name="name"]`, "Honey cake", chromedp.ByQuery),
		chromedp.SetValue(`input[name="price"]`, "abc", chromedp.ByQuery),
		submit,
		chromedp.WaitReady(`[aria-invalid="true"]`, chromedp.ByQuery),
		chromedp.Evaluate(`location.pathname === "/addproduct"`, &invalid),
		chromedp.SetValue(`input[name="price"]`, "4.50", chromedp.ByQuery),
		submit,
		chromedp.WaitNotPresent(`[aria-invalid="true"]`, chromedp.ByQuery),
		chromedp.WaitReady("body", chromedp.ByQuery),
		chromedp.Evaluate(`location.pathname`, &saved),
		chromedp.Evaluate(`history.back()`, nil),
		chromedp.Sleep(1500*time.Millisecond),
		chromedp.Text("h1", &heading, chromedp.ByQuery),
		chromedp.Text("body", &body, chromedp.ByQuery),
	); err != nil {
		t.Fatal(err)
	}
	if saved == "/addproduct" {
		t.Fatalf("the corrected product was not saved")
	}
	if strings.Contains(heading, "offline") {
		t.Errorf("Back says %q with the internet working", heading)
	}
	if strings.Contains(body, "Try again") {
		t.Error("Back offers a reload, which sends the form again")
	}
	if err := chromedp.Run(bctx,
		chromedp.AttributeValue("a.b", "href", &link, nil, chromedp.ByQuery),
		chromedp.Click("a.b", chromedp.ByQuery),
		chromedp.Sleep(time.Second),
		chromedp.Evaluate(`location.pathname`, &landed),
	); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(link, "/") || landed == "" {
		t.Errorf("the way on is %q, landing on %q", link, landed)
	}
	var n int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM products WHERE name = 'Honey cake'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Errorf("%d products were saved, want 1", n)
	}
	t.Logf("back shows %q, then %s -> %s", heading, link, landed)
}
