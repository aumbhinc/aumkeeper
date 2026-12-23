package main

import (
	"context"
	"net"
	"net/http/httptest"
	"testing"
	"time"

	"aumkeeper/db"
	"aumkeeper/internal/render"

	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/chromedp"
)

// TestParkedSaleKeepsDateInBrowser checks issue 1308 on the order page: a
// chosen date comes back with its sale, and a sale left on today (as every
// cart parked before the field existed) comes back on today, not on a date
// chosen in between.
func TestParkedSaleKeepsDateInBrowser(t *testing.T) {
	dbURL, chrome := needBrowser(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	base := "http://" + ln.Addr().String()
	t.Setenv("BASE_URL", base)

	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_parked_date")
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

	run := func(what string, actions ...chromedp.Action) {
		t.Helper()
		if err := chromedp.Run(bctx, actions...); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	run("open the order page",
		chromedp.EmulateViewport(1280, 900),
		network.SetCookie("aumkeeper_session", sessions["owner"]).WithDomain("127.0.0.1").WithPath("/").WithHTTPOnly(true),
		chromedp.Navigate(base+"/addorder"),
		chromedp.WaitVisible(`.tile[data-name="Cold brew coffee"]`, chromedp.ByQuery),
	)

	wait := func(what, expr string) {
		t.Helper()
		run(what, chromedp.Poll(expr, nil, chromedp.WithPollingTimeout(10*time.Second)))
	}
	js := func(what, script string) {
		t.Helper()
		run(what, chromedp.Evaluate(script, nil))
	}
	var today string
	run("read today", chromedp.Evaluate(`document.getElementById("dateInput").value`, &today))

	const addItem = `document.querySelector('.tile[data-name="Cold brew coffee"]').click();`
	choose := func(date string) string {
		return `{ const d = document.getElementById("dateInput"); d.value = "` + date + `"; d.dispatchEvent(new Event("change")); }`
	}
	park := func(label, script string) {
		t.Helper()
		js("park "+label, addItem+script+`
			document.getElementById("parkSale").click();
			document.getElementById("parkLabel").value = "`+label+`";
			document.getElementById("parkGo").click();`)
		wait("parked "+label, `!!document.querySelector('[aria-label="Resume `+label+`"]') && !document.querySelector("#cart .line")`)
	}
	// Another date is left in the field before the parked sale is picked up.
	resume := func(label, want string) {
		t.Helper()
		js("resume "+label, choose("2026-01-02")+`
			document.querySelector('[aria-label="Resume `+label+`"]').click();`)
		wait("resumed "+label, `!!document.querySelector("#cart .line")`)
		var got string
		run("read the date", chromedp.Evaluate(`document.getElementById("dateInput").value`, &got))
		if got != want {
			t.Errorf("%s: date after resume = %q, want %q", label, got, want)
		}
		js("clear", `document.getElementById("clearSale").click(); document.getElementById("clearSale").click();`)
		run("read the date", chromedp.Evaluate(`document.getElementById("dateInput").value`, &got))
		if got != today {
			t.Errorf("%s: date after clear = %q, want %q", label, got, today)
		}
	}

	park("Back dated", choose("2026-03-04"))
	park("Left on today", "")
	resume("Back dated", "2026-03-04")
	resume("Left on today", today)
}
