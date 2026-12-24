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
	"github.com/chromedp/chromedp/kb"
)

// TestRefundReviewComesFirstInBrowser (#1450): on a phone, a refund under
// review is the first thing on the page and Enter can't leave it. Nothing
// is recorded until Record refund; then the page says so first, and so does
// a refusal. The page used to come back at "Sale complete" with New sale
// focused and the Record refund step out of sight.
func TestRefundReviewComesFirstInBrowser(t *testing.T) {
	dbURL, chrome := needBrowser(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	base := "http://" + ln.Addr().String()
	t.Setenv("BASE_URL", base)
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_refund_review")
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

	allocCtx, cancelAlloc := chromeAllocator(ctx, chrome)
	defer cancelAlloc()
	bctx, cancel := newChrome(t, allocCtx)
	defer cancel()
	bctx, cancelT := context.WithTimeout(bctx, 90*time.Second)
	defer cancelT()
	do := func(name string, actions ...chromedp.Action) {
		t.Helper()
		if err := chromedp.Run(bctx, actions...); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
	reversals := func() (n int) {
		t.Helper()
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM sale_reversals`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	// firstOnScreen checks what a person sees without scrolling: el is
	// whole on the screen, has the focus, and nothing says the sale is done.
	firstOnScreen := func(step, el string) {
		t.Helper()
		var problems []string
		do(step, chromedp.Evaluate(`(() => {
		  const e = document.querySelector("`+el+`"), out = [];
		  if (!e) return ["`+el+` is missing"];
		  const r = e.getBoundingClientRect();
		  if (r.top < 0 || r.bottom > innerHeight) out.push("not whole on the screen: " + r.top + " to " + r.bottom + " of " + innerHeight);
		  if (document.activeElement !== e) out.push("focus is on " + document.activeElement.tagName + "#" + document.activeElement.id);
		  for (const s of [".done", ".change", ".first-sale"]) if (document.querySelector(s)?.checkVisibility()) out.push(s + " still shows");
		  return out;
		})()`, &problems))
		if len(problems) > 0 {
			t.Errorf("%s: %s", step, strings.Join(problems, "; "))
		}
	}
	var path string
	at := chromedp.Evaluate(`location.pathname + location.search`, &path)

	do("sell one for cash",
		chromedp.EmulateViewport(390, 844, chromedp.EmulateMobile),
		network.SetCookie("aumkeeper_session", sessions["owner"]).WithDomain("127.0.0.1").WithPath("/").WithHTTPOnly(true),
		chromedp.Navigate(base+"/addorder"),
		chromedp.WaitVisible(".tile:not(.out)", chromedp.ByQuery),
		chromedp.Evaluate(`document.querySelector(".tile:not(.out)").click(); document.getElementById("barCharge").click(); true`, nil),
		chromedp.WaitVisible("#tenderAmt", chromedp.ByQuery),
		chromedp.Evaluate(`[...document.querySelectorAll("button")].find((b) => b.textContent.trim().startsWith("Exact")).click(); true`, nil),
		chromedp.WaitEnabled("#complete", chromedp.ByQuery),
		chromedp.Evaluate(`document.getElementById("complete").click(); true`, nil),
		chromedp.WaitVisible("details.reverse", chromedp.ByQuery),
		at,
	)
	receipt, _, _ := strings.Cut(path, "?")
	review := func(quantity string) {
		t.Helper()
		do("ask for a refund of "+quantity,
			chromedp.Navigate(base+receipt),
			chromedp.Evaluate(`(() => {
			  const f = document.querySelector("details.reverse form");
			  document.querySelector("details.reverse").open = true;
			  f.querySelector("input[type=number]").value = "`+quantity+`";
			  f.reason.value = "Changed mind";
			  f.querySelector("button[value=refund]").click();
			  return true;
			})()`, nil),
			chromedp.WaitReady("#reversal-review, #reversal-note", chromedp.ByQuery),
			chromedp.Sleep(300*time.Millisecond),
		)
	}

	review("0")
	firstOnScreen("refused", "#reversal-note")

	review("1")
	firstOnScreen("review", "#reversal-review")
	do("press Enter", chromedp.KeyEvent(kb.Enter), chromedp.Sleep(500*time.Millisecond), at)
	if path != receipt {
		t.Fatalf("Enter left the refund under review for %s", path)
	}
	if n := reversals(); n != 0 {
		t.Fatalf("%d refunds recorded before Record refund", n)
	}

	// A key pressed in Aum's box is Aum's: it is not swallowed on the way in,
	// and does not leave the review either.
	var reached bool
	do("Enter in Aum",
		chromedp.WaitReady("aum-guide", chromedp.ByQuery),
		chromedp.Evaluate(`(() => {
		  const q = document.querySelector("aum-guide").shadowRoot.getElementById("q");
		  let got = false;
		  q.addEventListener("keydown", (e) => { got = true; e.preventDefault(); });
		  q.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true, composed: true, cancelable: true }));
		  return got;
		})()`, &reached),
		chromedp.Sleep(300*time.Millisecond), at)
	if !reached || path != receipt {
		t.Errorf("Enter in Aum: reached its box %v, page %s", reached, path)
	}
	do("record it",
		chromedp.Evaluate(`document.querySelector("#reversal-review input[type=checkbox]").checked = true; document.querySelector("#reversal-review button").click(); true`, nil),
		chromedp.WaitReady("#reversal-note[role=status]", chromedp.ByQuery),
		chromedp.Sleep(300*time.Millisecond),
	)
	firstOnScreen("recorded", "#reversal-note")
	if n := reversals(); n != 1 {
		t.Fatalf("%d refunds recorded, want 1", n)
	}
	do("start the next sale", chromedp.KeyEvent(kb.Enter), chromedp.WaitVisible("#prodSearch", chromedp.ByQuery), at)
	if path != "/addorder" {
		t.Errorf("after a recorded refund, Enter went to %s, want /addorder", path)
	}
}
