package main

import (
	"context"
	"net/http/httptest"
	"testing"
	"time"

	"aumkeeper/internal/render"
	"github.com/chromedp/chromedp"
)

// #1186: a prospective owner opening the public link on a narrow phone
// must be able to try the demo with no account and no business database.
func TestConnectToSampleReceiptOnPhone(t *testing.T) {
	_, chrome := needBrowser(t)
	templates := loadTemplates(t)
	t.Chdir("../..")
	srv := httptest.NewServer(secureHandler(buildRoutes(render.NewRenderer(templates, false), nil), true))
	defer srv.Close()
	alloc, stop := chromeAllocator(t.Context(), chrome)
	defer stop()
	tab, closeTab := newChrome(t, alloc)
	defer closeTab()
	ctx, cancel := context.WithTimeout(tab, 60*time.Second)
	defer cancel()
	var paid, stock string
	const fits = `window.innerWidth === 360 && document.documentElement.scrollWidth <= 360`
	var hubFits, receiptFits bool
	if err := chromedp.Run(ctx,
		chromedp.EmulateViewport(360, 800, chromedp.EmulateMobile, chromedp.EmulateTouch),
		chromedp.Navigate(srv.URL+"/connect"),
		chromedp.WaitVisible(`main a[href="/demo"]`, chromedp.ByQuery),
		chromedp.Evaluate(fits, &hubFits),
		chromedp.Click(`main a[href="/demo"]`, chromedp.ByQuery),
		chromedp.WaitVisible("#sample-sale-submit", chromedp.ByQuery),
		chromedp.Click("#sample-sale-submit", chromedp.ByQuery),
		chromedp.WaitVisible("#sample-sale-receipt", chromedp.ByQuery),
		chromedp.Text("#sample-sale-paid", &paid, chromedp.ByQuery),
		chromedp.Text("#sample-sale-stock", &stock, chromedp.ByQuery),
		chromedp.Evaluate(fits, &receiptFits),
	); err != nil {
		t.Fatal(err)
	}
	if paid != "$7.00" || stock != "10" || !hubFits || !receiptFits {
		t.Fatalf("sample receipt paid %q, stock %q, hub fits %t, receipt fits %t", paid, stock, hubFits, receiptFits)
	}
}
