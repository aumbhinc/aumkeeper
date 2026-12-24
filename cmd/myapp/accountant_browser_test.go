package main

import (
	"context"
	"fmt"
	"net"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"aumkeeper/api/handlers"

	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/chromedp"
)

// The owner's invite form and everything an accountant opens fit a phone and
// a wide screen, and on a phone they can reach every page and sign out
// (#1537). Set SCREENSHOT_DIR to keep the pictures.
func TestAccountantInBrowser(t *testing.T) {
	_, chrome := needBrowser(t)
	b := newBooks(t, "e2e_acct_browser")
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	b.must(err)
	r := nprRenderer(t)
	t.Chdir("../..") // /static is served from the repository
	base := "http://" + ln.Addr().String()
	t.Setenv("BASE_URL", base)
	srv := httptest.NewUnstartedServer(secureHandler(buildRoutes(r, b.pool), true))
	srv.Listener.Close()
	srv.Listener = ln
	srv.Start()
	defer srv.Close()
	allocCtx, cancelAlloc := chromeAllocator(b.ctx, chrome)
	defer cancelAlloc()
	bctx, cancel := newChrome(t, allocCtx)
	defer cancel()
	bctx, cancelT := context.WithTimeout(bctx, 120*time.Second)
	defer cancelT()

	open := func(name, path string, width int64, who *browser) {
		t.Helper()
		var wide []string
		if err := chromedp.Run(bctx, chromedp.EmulateViewport(width, 844),
			network.SetCookie(handlers.SessionCookie, who.cookies[handlers.SessionCookie]).WithDomain("127.0.0.1").WithPath("/").WithHTTPOnly(true),
			chromedp.Navigate(base+path), chromedp.WaitVisible("h1", chromedp.ByQuery),
			chromedp.Evaluate(`(() => {
				const w = document.documentElement.clientWidth, out = [];
				if (document.documentElement.scrollWidth > w) out.push("page " + document.documentElement.scrollWidth);
				return out;
			})()`, &wide)); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if len(wide) > 0 {
			t.Errorf("%s at %dpx runs off the screen: %v", name, width, wide)
		}
		if dir := os.Getenv("SCREENSHOT_DIR"); dir != "" {
			var png []byte
			if err := chromedp.Run(bctx, chromedp.FullScreenshot(&png, 90)); err != nil {
				t.Fatal(err)
			}
			b.must(os.WriteFile(fmt.Sprintf("%s/%s-%d.png", dir, name, width), png, 0o644))
		}
	}
	for _, width := range []int64{390, 1280} {
		open("invite-form", "/team", width, b.owner)
		open("landing", "/dashboard", width, b.accountant)
		for name, path := range map[string]string{"business-settings": "/settings/business", "ledger": "/ledger", "orders": fmt.Sprintf("/orders?id=%d", b.openOrder),
			"invoices": fmt.Sprintf("/invoices?id=%d", b.invoice), "purchases": "/purchasing", "purchase": fmt.Sprintf("/purchasing/orders/%d", b.purchase),
			"cash-drawer": "/cash-drawer", "receipt": fmt.Sprintf("/orders/%d/receipt", b.order)} {
			open(name, path, width, b.accountant)
		}
	}

	// On a phone: from the landing page to a page the tab bar has no room
	// for, and out.
	var url string
	if err := chromedp.Run(bctx, chromedp.EmulateViewport(390, 844), chromedp.Navigate(base+"/dashboard"),
		chromedp.Click(`.acct-links a[href="/cash-drawer"]`, chromedp.ByQuery), chromedp.WaitVisible("#drawer-title", chromedp.ByQuery),
		chromedp.Navigate(base+"/executive"), chromedp.Click(`.acct-links button`, chromedp.ByQuery),
		chromedp.WaitVisible(`form[action="/auth/start"], input[name="email"]`, chromedp.ByQuery),
		chromedp.Navigate(base+"/executive"), chromedp.Location(&url)); err != nil {
		t.Fatal(err)
	}
	if url == base+"/executive" {
		t.Error("signing out left the reports open")
	}
}
