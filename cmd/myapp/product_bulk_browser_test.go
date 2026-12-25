package main

import (
	"context"
	"net"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/cdproto/network"
	cdpruntime "github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/chromedp"
)

// On a phone: ticking rows, "all in this list", the check page and the change,
// for a catalog sent whole and a paged one, without breaking the product
// sheet a row opens (#1699).
func TestBulkProductsInBrowser(t *testing.T) {
	dbURL, chrome := needBrowser(t)
	ctx := context.Background()
	for _, size := range []struct {
		schema string
		n      int
	}{{"e2e_bulk_small", 60}, {"e2e_bulk_large", 500}} {
		t.Run(size.schema, func(t *testing.T) {
			ln, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			base := "http://" + ln.Addr().String()
			t.Setenv("BASE_URL", base)
			s := newLargeCatalog(t, ctx, dbURL, size.schema, size.n)
			t.Chdir("../..")
			srv := httptest.NewUnstartedServer(s.app)
			srv.Listener.Close()
			srv.Listener = ln
			srv.Start()
			t.Cleanup(srv.Close)
			allocCtx, cancelAlloc := chromeAllocator(ctx, chrome)
			t.Cleanup(cancelAlloc)
			bctx, cancel := newChrome(t, allocCtx)
			t.Cleanup(cancel)
			bctx, cancelT := context.WithTimeout(bctx, 90*time.Second)
			t.Cleanup(cancelT)
			chromedp.ListenTarget(bctx, func(ev any) {
				if e, ok := ev.(*cdpruntime.EventExceptionThrown); ok {
					t.Errorf("script error: %s", e.ExceptionDetails.Error())
				}
			})
			run := func(what string, actions ...chromedp.Action) {
				t.Helper()
				if err := chromedp.Run(bctx, actions...); err != nil {
					t.Fatalf("%s: %v", what, err)
				}
			}
			wait := func(what, expr string) {
				t.Helper()
				for end := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
					var ok bool
					err := chromedp.Run(bctx, chromedp.Evaluate("!!("+expr+")", &ok))
					if ok {
						return
					}
					if time.Now().After(end) {
						var page string
						_ = chromedp.Run(bctx, chromedp.Evaluate(`location.href + " " + document.body.innerText.slice(0, 600)`, &page))
						t.Fatalf("%s: still not true (%v) %s", what, err, page)
					}
				}
			}
			click := func(sel string) {
				t.Helper()
				// To the middle first, clear of the bars fixed along the edges.
				run(sel, chromedp.WaitVisible(sel, chromedp.ByQuery),
					chromedp.Evaluate(`document.querySelector('`+sel+`').scrollIntoView({block: "center", behavior: "instant"})`, nil),
					chromedp.Click(sel, chromedp.ByQuery))
			}
			says := func(id, text string) string {
				return `document.getElementById("` + id + `") && document.getElementById("` + id + `").textContent === "` + text + `"`
			}
			run("sign in", chromedp.EmulateViewport(360, 740, chromedp.EmulateMobile, chromedp.EmulateTouch),
				emulation.SetFocusEmulationEnabled(true),
				network.SetCookie("aumkeeper_session", s.owner.token).WithDomain("127.0.0.1").WithPath("/").WithHTTPOnly(true))
			run("products", chromedp.Navigate(base+"/products"), chromedp.WaitVisible(`#select-on`, chromedp.ByQuery))

			if dir := os.Getenv("SHOTS"); dir != "" {
				var page []byte
				run("shot", chromedp.CaptureScreenshot(&page))
				_ = os.WriteFile(dir+"/"+size.schema+"-first.png", page, 0o600)
			}

			// A row still opens its sheet until choosing starts.
			click(`#list .item`)
			wait("the sheet", `document.getElementById("sheet").open`)
			run("slid up", chromedp.Sleep(500*time.Millisecond))
			click(`#s-close`)
			wait("the sheet closed", `!document.getElementById("sheet").open`)
			click(`#select-on`)
			click(`#list .item`)
			wait("one ticked", says("select-count", "1 chosen"))
			var layout struct {
				Page, Low float64
				Sheet     bool
			}
			run("layout", chromedp.Evaluate(`({Page: document.documentElement.scrollWidth, Sheet: document.getElementById("sheet").open,
				Low: Math.min(...[...document.querySelectorAll("#select-bar button, #list .item")].filter(b => !b.hidden).map(b => b.offsetHeight))})`, &layout))
			if layout.Sheet || layout.Page > 360 || layout.Low < 44 {
				t.Errorf("choosing at 360 px: sheet open %v, page %v wide, smallest target %v", layout.Sheet, layout.Page, layout.Low)
			}

			// A search is a new list: nothing stays ticked, and "all" counts it.
			run("search", chromedp.SendKeys(`#q`, "zinnia", chromedp.ByQuery))
			wait("the ticks dropped", says("select-count", "0 chosen"))
			wait("the count", says("select-all", "Select all 1 in this list"))
			click(`#select-all`)
			wait("all chosen", says("select-count", "1 chosen"))
			var shot []byte
			run("shot", chromedp.CaptureScreenshot(&shot))
			if dir := os.Getenv("SHOTS"); dir != "" {
				_ = os.WriteFile(dir+"/"+size.schema+".png", shot, 0o600)
			}
			click(`[data-bulk="category"]`)
			wait("which category", `document.getElementById("bulk-new")`)
			run("name it", chromedp.SendKeys(`#bulk-new`, "Seed packets", chromedp.ByQuery))
			click(`.bulk .btn-primary`)
			wait("the check page", `document.getElementById("bulk-apply") && document.body.innerText.includes("1 from Garden to Seed packets")`)
			if dir := os.Getenv("SHOTS"); dir != "" {
				var page []byte
				run("shot", chromedp.CaptureScreenshot(&page))
				_ = os.WriteFile(dir+"/"+size.schema+"-check.png", page, 0o600)
			}
			click(`#bulk-apply button`)
			wait("done", `document.getElementById("toast").textContent.includes("1 product was put")`)
			wait("the search is kept", `document.getElementById("q").value === "zinnia" && !document.getElementById("select-on").hidden`)
			var category string
			if err := s.pool.QueryRow(ctx, `SELECT category FROM products WHERE id = $1`, s.zinnia).Scan(&category); err != nil || category != "Seed packets" {
				t.Fatalf("category %q (%v)", category, err)
			}

			// Ticked rows, then Cancel: back to the list, nothing changed.
			click(`#select-on`)
			wait("the row", `document.querySelector('#list .item[data-id="`+itoa(s.zinnia)+`"]:not([hidden])')`)
			click(`#list .item[data-id="` + itoa(s.zinnia) + `"]`)
			wait("ticked", says("select-count", "1 chosen"))
			click(`[data-bulk="offline"]`)
			wait("nothing to do", `document.body.innerText.includes("there is nothing to take offline")`)
			click(`.bulk .actions a`)
			wait("back", `location.pathname === "/products" && document.getElementById("q").value === "zinnia"`)
		})
	}
}
