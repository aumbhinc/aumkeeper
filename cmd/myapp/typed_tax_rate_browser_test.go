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

// #1672: a sales tax rate typed on New sale but not saved was dropped, and the
// sale went out with $0.00 tax. Charging now waits for it, both Set rate
// buttons keep it, and it reaches the sale.
func TestTypedTaxRateIsNotDroppedFromTheSale(t *testing.T) {
	dbURL, chrome := needBrowser(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	base := "http://" + ln.Addr().String()
	t.Setenv("BASE_URL", base)
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_typed_tax_rate")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	owner := seedScreenshotData(t, ctx, pool)["owner"]
	if _, err := pool.Exec(ctx, `UPDATE workspaces SET sales_tax_rate = 0`); err != nil {
		t.Fatal(err)
	}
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
	var view, message, kept string
	if err := chromedp.Run(bctx,
		network.SetCookie("aumkeeper_session", owner).WithDomain("127.0.0.1").WithPath("/").WithHTTPOnly(true),
		chromedp.Navigate(base+"/addorder"),
		chromedp.Click(`.tile[data-name="Everything bagel"]`, chromedp.ByQuery),
		press("setTaxNow"),
		chromedp.WaitVisible("#taxRateInput", chromedp.ByQuery),
		chromedp.SendKeys("#taxRateInput", "8.25", chromedp.ByQuery),
		press("charge"),
		chromedp.Evaluate(`document.getElementById("ticket").dataset.view`, &view),
		chromedp.Text("#taxMsg", &message, chromedp.ByQuery),
		press("setTaxNow"),
		chromedp.Value("#taxRateInput", &kept, chromedp.ByQuery),
	); err != nil {
		t.Fatal(err)
	}
	if view != "sale" || !strings.Contains(message, "Save this rate first") || kept != "8.25" {
		t.Fatalf("charging with an unsaved rate: view %q, message %q, box %q; want to stay on the sale, say why and keep 8.25", view, message, kept)
	}

	// The other button used to close the box and forget the rate.
	var path string
	if err := chromedp.Run(bctx,
		press("editTax"),
		chromedp.WaitNotVisible("#taxEdit", chromedp.ByQuery),
		press("charge"),
		chromedp.WaitVisible("#complete", chromedp.ByQuery),
		chromedp.Click("#quick button", chromedp.ByQuery),
		press("complete"),
		chromedp.WaitNotPresent("#orderForm", chromedp.ByQuery),
		chromedp.WaitReady("body", chromedp.ByQuery),
		chromedp.Evaluate(`location.pathname`, &path),
	); err != nil {
		t.Fatal(err)
	}
	var saved, rate, tax float64
	if err := pool.QueryRow(ctx, `SELECT w.sales_tax_rate::float8, o.tax_rate::float8, o.tax::float8
		FROM orders o JOIN workspaces w ON w.id = o.workspace_id ORDER BY o.id DESC LIMIT 1`).Scan(&saved, &rate, &tax); err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(path, "/receipt") || saved != 8.25 || rate != 8.25 || tax <= 0 {
		t.Errorf("after saving: at %s, business rate %v, sale rate %v, sale tax %v; want the receipt, 8.25, 8.25 and some tax", path, saved, rate, tax)
	}
}
