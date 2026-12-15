package main

import (
	"context"
	"net"
	"net/http/httptest"
	"os"
	"regexp"
	"strconv"
	"testing"
	"time"

	"aumkeeper/db"
	"aumkeeper/internal/render"

	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/cdproto/network"
	cdpruntime "github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"
)

// TestFirstSaleJourneyInBrowser is the repeatable check for issues 398 and
// 537, in a real browser. A new business with nothing in it starts on a
// phone: the dashboard offers one first-sale action, the short product form
// returns to the sale with the new product ready, and the owner is then
// interrupted. They pick up again on a computer and finish the sale with the
// keyboard alone. The receipt confirms the first sale, stock went down, the
// dashboard has moved on, and the database holds exactly one business,
// product and sale. (Signing up by email is covered without a browser in
// TestNewOwnerFirstCashSale.) Each step's time is logged as evidence.
func TestFirstSaleJourneyInBrowser(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	chrome := chromePath()
	if dbURL == "" || chrome == "" {
		t.Skip("needs TEST_DATABASE_URL and Chrome")
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	base := "http://" + ln.Addr().String()
	t.Setenv("BASE_URL", base)

	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_first_sale_journey")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	// "empty" is a business just set up, with no products or sales.
	sessions := seedScreenshotData(t, ctx, pool)
	var ws int
	if err := pool.QueryRow(ctx, `SELECT m.workspace_id FROM workspace_members m JOIN users u ON u.id = m.user_id
		WHERE u.email = 'owner@new-business.example'`).Scan(&ws); err != nil {
		t.Fatal(err)
	}
	count := func(sql string) int {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx, sql, ws).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	templates := loadTemplates(t)
	t.Chdir("../..")
	srv := httptest.NewUnstartedServer(secureHandler(buildRoutes(render.NewRenderer(templates, false), pool), true))
	srv.Listener.Close()
	srv.Listener = ln
	srv.Start()
	defer srv.Close()

	opts := append(chromedp.DefaultExecAllocatorOptions[:], chromedp.ExecPath(chrome))
	allocCtx, cancelAlloc := chromedp.NewExecAllocator(ctx, opts...)
	defer cancelAlloc()
	bctx, cancel := chromedp.NewContext(allocCtx)
	defer cancel()
	bctx, cancelT := context.WithTimeout(bctx, 120*time.Second)
	defer cancelT()
	var jsErrs []string
	chromedp.ListenTarget(bctx, func(ev any) {
		if e, ok := ev.(*cdpruntime.EventExceptionThrown); ok {
			msg := e.ExceptionDetails.Text
			if e.ExceptionDetails.Exception != nil {
				msg += " " + e.ExceptionDetails.Exception.Description
			}
			jsErrs = append(jsErrs, msg)
		}
	})
	started := time.Now()
	step := func(name string, actions ...chromedp.Action) {
		t.Helper()
		if err := chromedp.Run(bctx, actions...); err != nil {
			var where string
			_ = chromedp.Run(bctx, chromedp.Evaluate(`location.pathname + location.search + " focus=" + (document.activeElement ? document.activeElement.tagName + "#" + document.activeElement.id : "")`, &where))
			t.Fatalf("%s: %v (at %s; js errors %q)", name, err, where, jsErrs)
		}
		t.Logf("%-44s done at %s", name, time.Since(started).Round(time.Millisecond))
	}
	text := func(sel string) string {
		t.Helper()
		var s string
		step("read "+sel, chromedp.Text(sel, &s, chromedp.ByQuery))
		return s
	}
	attr := func(sel, name string) string {
		t.Helper()
		var s string
		var ok bool
		step("read "+sel+" "+name, chromedp.AttributeValue(sel, name, &s, &ok, chromedp.ByQuery))
		return s
	}
	firstSale := `section.first-sale a.btn.primary`

	// On a phone: the empty dashboard leads with one first-sale action.
	step("phone: open the empty dashboard",
		chromedp.EmulateViewport(390, 844, chromedp.EmulateMobile),
		emulation.SetEmulatedMedia().WithFeatures([]*emulation.MediaFeature{{Name: "prefers-reduced-motion", Value: "reduce"}}),
		network.SetCookie("aumkeeper_session", sessions["empty"]).WithDomain("127.0.0.1").WithPath("/").WithHTTPOnly(true),
		chromedp.Navigate(base+"/dashboard"),
		chromedp.WaitVisible(firstSale, chromedp.ByQuery),
	)
	if href, label := attr(firstSale, "href"), text(firstSale); href != "/addproduct?next=order" || label != "Add your first product" {
		t.Fatalf("empty dashboard first-sale action: %q -> %q, want Add your first product -> /addproduct?next=order", label, href)
	}
	step("phone: tap Add your first product",
		chromedp.Click(firstSale, chromedp.ByQuery),
		chromedp.WaitVisible(`#name`, chromedp.ByQuery),
	)
	step("phone: fill name, price, cost and stock",
		chromedp.SendKeys(`#name`, "Breakfast Tea", chromedp.ByQuery),
		chromedp.SendKeys(`#price`, "10.00", chromedp.ByQuery),
		chromedp.SendKeys(`#cost`, "4.00", chromedp.ByQuery),
		chromedp.SendKeys(`#stockQuantity`, "5", chromedp.ByQuery),
	)
	step("phone: save and return to the sale",
		chromedp.Click(`form[action="/addproduct?next=order"] button[type=submit].btn-primary`, chromedp.ByQuery),
		chromedp.WaitVisible(`#newProductNotice`, chromedp.ByQuery),
	)
	var ready struct {
		Path    string `json:"path"`
		Focused string `json:"focused"`
		Tiles   int    `json:"tiles"`
	}
	step("phone: the new product is ready to add", chromedp.Evaluate(`({
		path: location.pathname,
		focused: document.activeElement && document.activeElement.dataset ? document.activeElement.dataset.name || "" : "",
		tiles: document.querySelectorAll(".tile").length,
	})`, &ready))
	if ready.Path != "/addorder" || ready.Focused != "Breakfast Tea" || ready.Tiles != 1 {
		t.Fatalf("after saving the product: %+v; want the sale with Breakfast Tea focused", ready)
	}

	// Interrupted after saving the product: the dashboard now sends the
	// owner straight to the sale.
	step("phone: interrupted, back to the dashboard",
		chromedp.Navigate(base+"/dashboard"),
		chromedp.WaitVisible(firstSale, chromedp.ByQuery),
	)
	if href, label := attr(firstSale, "href"), text(firstSale); href != "/addorder" || label != "Make your first sale" {
		t.Fatalf("dashboard after the first product: %q -> %q, want Make your first sale -> /addorder", label, href)
	}
	if n := count(`SELECT count(*) FROM orders WHERE workspace_id = $1`); n != 0 {
		t.Fatalf("%d orders before the sale, want 0", n)
	}

	// Resumed on a computer, with the keyboard alone.
	step("desktop: resume from the dashboard",
		chromedp.EmulateViewport(1280, 900),
		chromedp.Navigate(base+"/dashboard"),
		chromedp.WaitVisible(firstSale, chromedp.ByQuery),
		chromedp.Focus(firstSale, chromedp.ByQuery),
		chromedp.KeyEvent(kb.Enter),
		chromedp.WaitVisible(`#prodSearch`, chromedp.ByQuery),
		chromedp.Poll(`document.activeElement && document.activeElement.id === "prodSearch"`, nil, chromedp.WithPollingTimeout(5*time.Second)),
	)
	step("keyboard: type the product name and Enter",
		chromedp.KeyEvent("Breakfast Tea"),
		chromedp.KeyEvent(kb.Enter),
		chromedp.Poll(`document.querySelectorAll("#cart .line").length === 1`, nil, chromedp.WithPollingTimeout(5*time.Second)),
	)
	// tabTo presses Tab until the element is focused, as a keyboard user
	// would, and returns how many presses it took.
	tabTo := func(what, js string) int {
		t.Helper()
		for n := 0; n < 25; n++ {
			var on bool
			if err := chromedp.Run(bctx, chromedp.Evaluate(js, &on)); err != nil {
				t.Fatal(err)
			}
			if on {
				t.Logf("keyboard: %d Tab presses to %s", n, what)
				return n
			}
			if err := chromedp.Run(bctx, chromedp.KeyEvent(kb.Tab)); err != nil {
				t.Fatal(err)
			}
		}
		t.Fatalf("Tab never reached %s", what)
		return 0
	}
	tabTo("Charge", `document.activeElement === document.getElementById("charge")`)
	step("keyboard: Enter on Charge",
		chromedp.KeyEvent(kb.Enter),
		chromedp.Poll(`document.getElementById("ticket").dataset.view === "pay"`, nil, chromedp.WithPollingTimeout(5*time.Second)),
	)
	// Tab to the exact cash amount.
	tabTo("the exact cash amount", `document.activeElement === document.querySelector("#quick button")`)
	step("keyboard: Enter takes the exact cash",
		chromedp.KeyEvent(kb.Enter),
		chromedp.Poll(`document.activeElement && document.activeElement.id === "complete" && document.activeElement.getAttribute("aria-disabled") === "false"`, nil, chromedp.WithPollingTimeout(5*time.Second)),
	)
	// Complete sale submits the form, so the page navigates: read the
	// address until it is the receipt, riding out the navigation itself.
	var receiptPath string
	step("keyboard: Enter completes the sale", chromedp.KeyEvent(kb.Enter))
	for deadline := time.Now().Add(15 * time.Second); ; {
		err := chromedp.Run(bctx, chromedp.Evaluate(`location.pathname`, &receiptPath))
		if err == nil && regexp.MustCompile(`/receipt$`).MatchString(receiptPath) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the sale did not reach its receipt: at %q, %v (js errors %q)", receiptPath, err, jsErrs)
		}
		time.Sleep(200 * time.Millisecond)
	}
	step("receipt: first-sale note shown", chromedp.WaitVisible(`#first-sale-title`, chromedp.ByQuery))
	m := regexp.MustCompile(`^/orders/(\d+)/receipt$`).FindStringSubmatch(receiptPath)
	if m == nil {
		t.Fatalf("landed on %q, want a receipt", receiptPath)
	}
	orderID, _ := strconv.Atoi(m[1])
	if s := text(`section.first-sale p`); s == "" || !regexp.MustCompile(`It counts in today's sales`).MatchString(s) {
		t.Fatalf("first-sale note on the receipt: %q", s)
	}

	// The dashboard has moved on from the first-sale card.
	var firstSaleCardGone bool
	step("desktop: the dashboard after the first sale",
		chromedp.Navigate(base+"/dashboard"),
		chromedp.WaitReady(`main`, chromedp.ByQuery),
		chromedp.Evaluate(`!document.querySelector("section.first-sale")`, &firstSaleCardGone),
	)
	if !firstSaleCardGone {
		t.Fatal("the dashboard still offers the first sale after it was made")
	}

	// One business, one product, one sale, paid in full, stock down by one.
	var total, paid string
	var stock, lines int
	if err := pool.QueryRow(ctx, `
		SELECT o.total::text,
			(SELECT COALESCE(SUM(p.amount), 0)::text FROM invoice_payments p JOIN invoices i ON i.id = p.invoice_id WHERE i.order_id = o.id),
			(SELECT stock_quantity FROM products WHERE workspace_id = o.workspace_id AND name = 'Breakfast Tea'),
			(SELECT count(*) FROM order_items WHERE order_id = o.id)
		FROM orders o WHERE o.id = $1 AND o.workspace_id = $2`, orderID, ws).Scan(&total, &paid, &stock, &lines); err != nil {
		t.Fatal(err)
	}
	if total != paid || stock != 4 || lines != 1 {
		t.Fatalf("order %d: total %s, paid %s, %d lines, stock %d; want paid in full, 1 line, stock 4", orderID, total, paid, lines, stock)
	}
	if b, p, o := count(`SELECT count(*) FROM workspace_members WHERE user_id IN (SELECT user_id FROM workspace_members WHERE workspace_id = $1)`),
		count(`SELECT count(*) FROM products WHERE workspace_id = $1`),
		count(`SELECT count(*) FROM orders WHERE workspace_id = $1`); b != 1 || p != 1 || o != 1 {
		t.Fatalf("%d businesses, %d products, %d sales; want exactly one of each", b, p, o)
	}
	if len(jsErrs) > 0 {
		t.Fatalf("JavaScript errors: %q", jsErrs)
	}
	t.Logf("first product to first receipt in the browser: %s, total %s", time.Since(started).Round(time.Millisecond), total)
}
