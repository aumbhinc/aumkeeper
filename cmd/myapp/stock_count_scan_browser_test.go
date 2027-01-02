package main

// Browser test for #1651: counting with a handheld scanner, which types a
// code and presses Enter.

import (
	"context"
	"fmt"
	"net"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"aumkeeper/db"
	"aumkeeper/internal/render"

	cdpinput "github.com/chromedp/cdproto/input"
	"github.com/chromedp/cdproto/network"
	cdpruntime "github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"
)

func TestStockCountScanInBrowser(t *testing.T) {
	dbURL, chrome := needBrowser(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	base := "http://" + ln.Addr().String()
	t.Setenv("BASE_URL", base)

	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_stock_scan_browser")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	sessions := seedScreenshotData(t, ctx, pool)
	var ws int
	if err := pool.QueryRow(ctx, `SELECT m.workspace_id FROM workspace_members m JOIN users u ON u.id = m.user_id
		WHERE u.email = 'owner@corner-shop.example'`).Scan(&ws); err != nil {
		t.Fatal(err)
	}
	const scans = 100
	code := func(i int) string { return fmt.Sprintf("8900000%05d", i) }
	ids := make([]int, scans)
	for i := range ids {
		if err := pool.QueryRow(ctx, `INSERT INTO products (workspace_id, sku, name, stock_quantity) VALUES ($1, $2, $3, 10) RETURNING id`,
			ws, fmt.Sprintf("SCAN-%03d", i), fmt.Sprintf("Shelf item %03d", i)).Scan(&ids[i]); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `INSERT INTO product_codes (workspace_id, product_id, kind, code) VALUES ($1, $2, 'barcode', $3)`,
			ws, ids[i], code(i)); err != nil {
			t.Fatal(err)
		}
	}
	var packID int
	if err := pool.QueryRow(ctx, `INSERT INTO product_packs (workspace_id, product_id, name, units, price) VALUES ($1, $2, 'Case of 24', 24, 20) RETURNING id`,
		ws, ids[0]).Scan(&packID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO product_codes (workspace_id, product_id, pack_id, kind, code) VALUES ($1, $2, $3, 'barcode', 'CASE-24')`,
		ws, ids[0], packID); err != nil {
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
	bctx, cancelT := context.WithTimeout(bctx, 4*time.Minute)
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

	run := func(actions ...chromedp.Action) {
		t.Helper()
		if err := chromedp.Run(bctx, actions...); err != nil {
			t.Fatal(err)
		}
	}
	wait := func(expr string) {
		t.Helper()
		if err := waitTrue(bctx, expr, 10*time.Second); err != nil {
			var status string
			_ = chromedp.Run(bctx, chromedp.Evaluate(`document.getElementById("scan-status")?.textContent || location.href`, &status))
			t.Fatalf("%v (page says %q)", err, status)
		}
	}
	input := func(i int) string { return "count-" + strconv.Itoa(ids[i]) }
	focused := func(id string) { t.Helper(); wait(`document.activeElement.id === "` + id + `"`) }
	value := func(i int, want string) {
		t.Helper()
		wait(`document.getElementById("` + input(i) + `").value === "` + want + `"`)
	}
	says := func(text string) {
		t.Helper()
		wait(`document.getElementById("scan-status").textContent.includes(` + strconv.Quote(text) + `)`)
	}
	// A scanner, or a person, typing wherever the cursor is, then Enter.
	enter := func(s string) { t.Helper(); run(chromedp.KeyEvent(s + kb.Enter)) }

	run(chromedp.EmulateViewport(390, 844, chromedp.EmulateMobile),
		network.SetCookie("aumkeeper_session", sessions["owner"]).WithDomain("127.0.0.1").WithPath("/").WithHTTPOnly(true),
		chromedp.Navigate(base+"/products/counts"))
	focused("scan-box")

	start := time.Now()
	for i := range scans {
		enter(code(i))
		focused(input(i))
		enter(strconv.Itoa(i%9 + 1))
		focused("scan-box")
	}
	t.Logf("%d scans with typed quantities: %s of machine time (not a person's)", scans, time.Since(start).Round(time.Millisecond))
	value(0, "1")
	value(99, "1")
	value(98, "9")

	enter("000000000000")
	says("No product has the code 000000000000")
	wait(`document.activeElement.name === "name"`) // it asks what the code is
	run(chromedp.Click("#learn-skip", chromedp.ByQuery))
	focused("scan-box")

	// A new barcode is named once and counted, then known.
	enter("012345678905")
	wait(`document.activeElement.name === "name"`)
	run(chromedp.SendKeys(`#learn input[name="name"]`, "Learned item", chromedp.ByQuery),
		chromedp.Click(`#learn button[type="submit"]`, chromedp.ByQuery))
	wait(`document.getElementById("learn").hidden && document.activeElement.name.startsWith("count-")`)
	enter("6")
	focused("scan-box")
	enter("012345678905")
	says("Learned item. Type the number on the shelf.")
	wait(`document.activeElement.value === "6"`)
	enter("")
	focused("scan-box")
	enter("CASE-24")
	says("Case of 24: 24 units")
	// The cursor goes to the product's box for that pack (#458).
	wait(`document.activeElement.dataset.units === "24" && document.activeElement.closest("li").contains(document.getElementById("` + input(0) + `"))`)
	run(chromedp.KeyEvent("2"))
	value(0, "49") // and the 1 typed before
	run(chromedp.KeyEvent(kb.Backspace))
	value(0, "1")
	// Scanning again before typing a number looks the code up; the barcode
	// is never taken as the count.
	enter(code(1))
	focused(input(1))
	value(0, "1")
	value(1, "2")
	// The end of a scan's Enter can reach a count box after the cursor moved
	// there. It must not send the half-done count for review.
	run(cdpinput.DispatchKeyEvent(cdpinput.KeyChar).WithKey("Enter").WithCode("Enter").
		WithText("\r").WithUnmodifiedText("\r").WithNativeVirtualKeyCode(13).WithWindowsVirtualKeyCode(13),
		chromedp.Sleep(500*time.Millisecond))
	focused(input(1))
	value(1, "2")
	run(chromedp.Focus("#scan-box", chromedp.ByQuery))

	// Scanning each item adds one; a pack adds its units.
	run(chromedp.Click("#scan-adds", chromedp.ByQuery))
	enter(code(2)) // already 3
	value(2, "4")
	enter(code(2))
	value(2, "5")
	enter("CASE-24")
	value(0, "25")
	focused("scan-box")

	// A reload keeps the numbers, and the point the count started from, so
	// a sale made meanwhile is still asked about.
	var since string
	run(chromedp.Value(`input[name="since"]`, &since, chromedp.ByQuery))
	if _, err := pool.Exec(ctx, `INSERT INTO stock_movements (workspace_id, product_id, change, balance, reason, note) VALUES ($1, $2, -1, 9, 'sale', 'test')`,
		ws, ids[5]); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE products SET stock_quantity = 9 WHERE id = $1`, ids[5]); err != nil {
		t.Fatal(err)
	}
	seen := fmt.Sprintf(`document.querySelector('input[name="seen-%d"]').value`, ids[5])
	var before string
	run(chromedp.Evaluate(seen, &before))
	run(chromedp.Reload())
	focused("scan-box")
	wait(seen + ` === "` + before + `"`)
	value(0, "25")
	value(2, "5")
	value(99, "1")
	wait(`document.querySelector('input[name="since"]').value === "` + since + `"`)
	wait(`document.getElementById("scan-restored").textContent.startsWith("101 numbers")`)

	run(chromedp.Click(`form.sc-card button[type="submit"]`, chromedp.ByQuery),
		chromedp.WaitVisible(`button[value="post"]`, chromedp.ByQuery))
	var review string
	run(chromedp.Text("main", &review, chromedp.ByQuery))
	if !strings.Contains(review, "Stock changed for 1 product after you counted") {
		t.Fatalf("the sale made while counting should be asked about:\n%.600s", review)
	}
	run(chromedp.Click(`input[value="keep"]`, chromedp.ByQuery),
		chromedp.Click(`button[value="post"]`, chromedp.ByQuery),
		chromedp.WaitVisible(`.sc-banner.ok`, chromedp.ByQuery))
	// Posted: nothing is kept for next time.
	wait(`Object.keys(localStorage).every(k => !/^aumkeeper\.count\.\d+$/.test(k))`)
	run(chromedp.Navigate(base + "/products/counts"))
	focused("scan-box")
	value(0, "")

	if len(jsErrs) > 0 {
		t.Fatalf("script errors: %v", jsErrs)
	}
}
