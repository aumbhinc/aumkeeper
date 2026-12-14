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
)

// TestCounterSaleCommonPathInBrowser checks issue 610 in a real browser: on
// a phone, a walk-in sale of three items paid in cash takes no more than six
// taps, with discounts, tax and notes folded away until asked for. The sale
// is then checked in the database: one order, three lines, paid in cash, and
// stock down by one each. Last, on a computer, opening the options shows the
// discount controls.
func TestCounterSaleCommonPathInBrowser(t *testing.T) {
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
	pool := isolatedPool(t, ctx, dbURL, "e2e_counter_sale")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	sessions := seedScreenshotData(t, ctx, pool)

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
	bctx, cancelT := context.WithTimeout(bctx, 90*time.Second)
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

	// A phone, with motion reduced so the sale sheet doesn't slide while
	// the test taps it.
	if err := chromedp.Run(bctx,
		chromedp.EmulateViewport(390, 844, chromedp.EmulateMobile),
		emulation.SetEmulatedMedia().WithFeatures([]*emulation.MediaFeature{{Name: "prefers-reduced-motion", Value: "reduce"}}),
		network.SetCookie("aumkeeper_session", sessions["owner"]).WithDomain("127.0.0.1").WithPath("/").WithHTTPOnly(true),
		chromedp.Navigate(base+"/addorder"),
		chromedp.WaitVisible(`.tile[data-name="Cold brew coffee"]`, chromedp.ByQuery),
	); err != nil {
		t.Fatal(err)
	}

	type tap struct{ what, sel string }
	items := []tap{
		{"Cold brew coffee", `.tile[data-name="Cold brew coffee"]`},
		{"Everything bagel", `.tile[data-name="Everything bagel"]`},
		{"Local honey 12 oz", `.tile[data-name="Local honey 12 oz"]`},
	}
	payment := []tap{
		{"Charge", `#barCharge`},
		{"Exact cash", `#quick button`},
		{"Complete sale", `#complete`},
	}
	if n := len(items) + len(payment); n > 6 {
		t.Fatalf("the common counter sale takes %d taps; issue 610 allows 6", n)
	}
	for _, s := range items {
		if err := chromedp.Run(bctx, chromedp.Click(s.sel, chromedp.ByQuery)); err != nil {
			t.Fatalf("tap %s: %v", s.what, err)
		}
	}

	// Nothing advanced is on show: the options are closed, no line offers a
	// discount, the customer stays a walk-in and the totals are one Total.
	var folded struct {
		Count        string `json:"count"`
		OptionsOpen  bool   `json:"optionsOpen"`
		LineDiscount int    `json:"lineDiscount"`
		PickerOpen   bool   `json:"pickerOpen"`
		SubtotalRow  bool   `json:"subtotalRow"`
		Customer     string `json:"customer"`
	}
	if err := chromedp.Run(bctx, chromedp.Evaluate(`({
		count: document.getElementById("barCount").textContent,
		optionsOpen: document.getElementById("more").open,
		lineDiscount: document.querySelectorAll("#cart .disc-btn").length,
		pickerOpen: !document.getElementById("custPick").hidden,
		subtotalRow: !document.getElementById("rSub").hidden,
		customer: document.getElementById("custName").textContent,
	})`, &folded)); err != nil {
		t.Fatal(err)
	}
	if folded.Count != "3 items in cart" || folded.OptionsOpen || folded.LineDiscount != 0 || folded.PickerOpen ||
		folded.SubtotalRow || folded.Customer != "Walk-in customer" {
		t.Fatalf("after three products the sale shows %+v; want 3 items, a walk-in and nothing advanced", folded)
	}

	for i, s := range payment {
		steps := []chromedp.Action{chromedp.WaitVisible(s.sel, chromedp.ByQuery)}
		if s.sel == "#complete" {
			steps = append(steps, chromedp.Poll(`document.getElementById("complete").getAttribute("aria-disabled") === "false"`, nil, chromedp.WithPollingTimeout(5*time.Second)))
		}
		steps = append(steps, chromedp.Click(s.sel, chromedp.ByQuery))
		if err := chromedp.Run(bctx, steps...); err != nil {
			var where string
			_ = chromedp.Run(bctx, chromedp.Evaluate(`location.pathname + " view=" + document.getElementById("ticket").dataset.view + " sheet=" + document.body.classList.contains("sheet")`, &where))
			t.Fatalf("tap %d (%s): %v (%s; js errors %q)", len(items)+i+1, s.what, err, where, jsErrs)
		}
	}
	// Complete sale submits the form, so the page navigates: read the
	// address until it is the receipt, riding out the navigation itself.
	var path string
	for deadline := time.Now().Add(15 * time.Second); ; {
		err := chromedp.Run(bctx, chromedp.Evaluate(`location.pathname`, &path))
		if err == nil && regexp.MustCompile(`/receipt$`).MatchString(path) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the sale did not reach its receipt: at %q, %v (js errors %q)", path, err, jsErrs)
		}
		time.Sleep(200 * time.Millisecond)
	}
	m := regexp.MustCompile(`^/orders/(\d+)/receipt$`).FindStringSubmatch(path)
	if m == nil {
		t.Fatalf("landed on %q, want /orders/{id}/receipt", path)
	}
	orderID, _ := strconv.Atoi(m[1])

	var total, cash string
	var lines, payments int
	if err := pool.QueryRow(ctx, `
		SELECT o.total::text,
			(SELECT COUNT(*) FROM order_items WHERE order_id = o.id),
			(SELECT COUNT(*) FROM invoice_payments p JOIN invoices i ON i.id = p.invoice_id WHERE i.order_id = o.id),
			(SELECT COALESCE(SUM(p.amount), 0)::text FROM invoice_payments p JOIN invoices i ON i.id = p.invoice_id
			 WHERE i.order_id = o.id AND p.method = 'cash')
		FROM orders o WHERE o.id = $1`, orderID).Scan(&total, &lines, &payments, &cash); err != nil {
		t.Fatal(err)
	}
	if total != "18.25" || lines != 3 || payments != 1 || cash != "18.25" {
		t.Fatalf("order %d: total %s, %d lines, %d payments, cash %s; want 18.25, 3 lines, one cash payment of 18.25", orderID, total, lines, payments, cash)
	}
	for name, want := range map[string]int{"Cold brew coffee": 23, "Everything bagel": 2, "Local honey 12 oz": 11} {
		var stock int
		if err := pool.QueryRow(ctx, `SELECT stock_quantity FROM products
			WHERE workspace_id = (SELECT workspace_id FROM orders WHERE id = $1) AND name = $2`, orderID, name).Scan(&stock); err != nil {
			t.Fatal(err)
		}
		if stock != want {
			t.Errorf("%s: %d in stock after the sale, want %d", name, stock, want)
		}
	}

	// On a computer the sale panel is always in view. The options open on
	// request and then offer the order discount and a discount on each line.
	var before int
	var revealed struct {
		After       int  `json:"after"`
		OrderDisc   bool `json:"orderDisc"`
		TaxRow      bool `json:"taxRow"`
		NoteVisible bool `json:"noteVisible"`
	}
	if err := chromedp.Run(bctx,
		chromedp.EmulateViewport(1280, 900),
		chromedp.Navigate(base+"/addorder"),
		chromedp.WaitVisible(`.tile[data-name="Cold brew coffee"]`, chromedp.ByQuery),
		chromedp.Click(`.tile[data-name="Cold brew coffee"]`, chromedp.ByQuery),
		chromedp.WaitVisible(`#more summary`, chromedp.ByQuery),
		chromedp.Evaluate(`document.querySelectorAll("#cart .disc-btn").length`, &before),
		chromedp.Click(`#more summary`, chromedp.ByQuery),
		chromedp.WaitVisible(`#cart .disc-btn`, chromedp.ByQuery),
		chromedp.Evaluate(`({
			after: document.querySelectorAll("#cart .disc-btn").length,
			orderDisc: document.getElementById("editOrderDisc").getClientRects().length > 0,
			taxRow: document.getElementById("rTax").getClientRects().length > 0,
			noteVisible: document.getElementById("noteInput").getClientRects().length > 0,
		})`, &revealed),
	); err != nil {
		t.Fatalf("opening the options: %v (js errors %q)", err, jsErrs)
	}
	if before != 0 || revealed.After != 1 || !revealed.OrderDisc || !revealed.TaxRow || !revealed.NoteVisible {
		t.Fatalf("line discounts before opening %d; after opening the options: %+v; want a line discount, the order discount, tax and the note", before, revealed)
	}
	if len(jsErrs) > 0 {
		t.Fatalf("JavaScript errors: %q", jsErrs)
	}
}
