package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"aumkeeper/api/handlers"

	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/chromedp"
)

// On a phone, an owner chooses a supplier's file (#1760) and records it. Set
// SCREENSHOT_DIR to keep pictures.
func TestPurchaseFromAFileInBrowser(t *testing.T) {
	_, chrome := needBrowser(t)
	s := newFileShop(t, "e2e_file_browser")
	srv := httptest.NewUnstartedServer(nil)
	t.Setenv("BASE_URL", "http://"+srv.Listener.Addr().String())
	t.Chdir("../..")
	srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { s.app.ServeHTTP(w, r) })
	srv.Start()
	defer srv.Close()
	file := filepath.Join(t.TempDir(), "invoice.csv")
	rows := invoice40()
	if err := os.WriteFile(file, csvOf(append(rows[:5:5], rows[10], rows[41])), 0o600); err != nil {
		t.Fatal(err)
	}
	allocCtx, cancelAlloc := chromeAllocator(context.Background(), chrome)
	defer cancelAlloc()
	bctx, cancel := newChrome(t, allocCtx)
	defer cancel()
	bctx, cancelT := context.WithTimeout(bctx, 90*time.Second)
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
	silent := filepath.Join(t.TempDir(), "silent.csv")
	if err := os.WriteFile(silent, []byte("UPC,Description,Qty,Pack,Price,Ext\n049000000003,SNK03 1OZ,2,12,25.00,50.00\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	run("open", chromedp.EmulateViewport(390, 844),
		network.SetCookie(handlers.SessionCookie, s.owner.cookies[handlers.SessionCookie]).WithDomain("127.0.0.1").WithPath("/").WithHTTPOnly(true),
		chromedp.Navigate(srv.URL+handlers.PurchaseBuyPath), chromedp.WaitVisible("#pb-file", chromedp.ByQuery))
	look("file-offer")
	var read, sum, units, size, cost string
	run("choose the file", chromedp.SetUploadFiles("#pb-file", []string{file}, chromedp.ByQuery), chromedp.Click("#pb-file-send", chromedp.ByQuery),
		chromedp.WaitVisible("#pb-file-read", chromedp.ByQuery), chromedp.Text("#pb-file-read", &read, chromedp.ByQuery), chromedp.Text("#pb-sum", &sum, chromedp.ByQuery),
		chromedp.Value(`.pb-row [name="units"]`, &units, chromedp.ByQuery), chromedp.Value(`.pb-row [name="caseUnits"]`, &size, chromedp.ByQuery), chromedp.Value(`.pb-row [name="cost"]`, &cost, chromedp.ByQuery))
	if units != "2" || size != "12" || cost != "25.00" || !strings.Contains(read, "2 of 4 lines") || !strings.Contains(read, "$100.00") || !strings.Contains(sum, "$100.00") {
		t.Errorf("%q cases of %q at %q; %q; beside the total %q", units, size, cost, read, sum)
	}
	look("file-read")
	run("check", chromedp.SendKeys(`input[name="supplierName"]`, "Corner Wholesale", chromedp.ByQuery), chromedp.SendKeys(`input[name="total"]`, "100", chromedp.ByQuery),
		chromedp.SetValue(`select[name="pay"]`, "owed", chromedp.ByQuery), chromedp.Click("#pb-check", chromedp.ByQuery), chromedp.WaitVisible("#pb-record", chromedp.ByQuery))
	look("file-check")
	run("confirm", chromedp.Click(`button[value="confirm"]`, chromedp.ByQuery), chromedp.WaitVisible(".pu-banner.ok", chromedp.ByQuery))
	if n := s.count(`SELECT sum(stock_quantity - 10)::int FROM products WHERE workspace_id = $1`, s.ws); n != 48 {
		t.Errorf("%d units arrived, want 48", n)
	}

	// A file that doesn't say what it counts: the owner chooses, and sends it again.
	run("a silent file", chromedp.Navigate(srv.URL+handlers.PurchaseBuyPath), chromedp.WaitVisible("#pb-file", chromedp.ByQuery),
		chromedp.SetUploadFiles("#pb-file", []string{silent}, chromedp.ByQuery), chromedp.Click("#pb-file-send", chromedp.ByQuery), chromedp.WaitVisible("#pb-undecided", chromedp.ByQuery))
	look("file-undecided")
	run("as cases", chromedp.SetValue("#pb-counts", "cases", chromedp.ByQuery), chromedp.SetUploadFiles("#pb-file", []string{silent}, chromedp.ByQuery), chromedp.Click("#pb-file-send", chromedp.ByQuery),
		chromedp.WaitNotPresent("#pb-undecided", chromedp.ByQuery), chromedp.WaitVisible("#pb-file-read", chromedp.ByQuery), chromedp.Text("#pb-file-read", &read, chromedp.ByQuery),
		chromedp.Value(`.pb-row [name="units"]`, &units, chromedp.ByQuery), chromedp.Value(`.pb-row [name="caseUnits"]`, &size, chromedp.ByQuery))
	if units != "2" || size != "12" || !strings.Contains(read, "You said the quantity counts cases.") {
		t.Errorf("as cases: %q of %q; %q", units, size, read)
	}
	look("file-as-cases")
}
