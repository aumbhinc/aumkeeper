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

// TestParkedSaleKeepsServiceInBrowser checks issue 1156 on the order page: a
// sale parked as takeaway comes back as takeaway even though another choice
// was made in between, and a sale parked without a service (as every cart
// parked before the field existed) does not inherit that choice.
func TestParkedSaleKeepsServiceInBrowser(t *testing.T) {
	dbURL, chrome := needBrowser(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	base := "http://" + ln.Addr().String()
	t.Setenv("BASE_URL", base)

	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_parked_service")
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
	const addItem = `document.querySelector('.tile[data-name="Cold brew coffee"]').click();`
	park := func(label, service string) {
		t.Helper()
		js("park "+label, addItem+`
			document.getElementById("serviceInput").value = "`+service+`";
			document.getElementById("parkSale").click();
			document.getElementById("parkLabel").value = "`+label+`";
			document.getElementById("parkGo").click();`)
		wait("parked "+label, `!!document.querySelector('[aria-label="Resume `+label+`"]') && !document.querySelector("#cart .line")`)
	}
	// The empty sale is left on dine-in, as it is when another customer's
	// last line is taken off, and then the parked sale is picked up.
	resume := func(label, want string) {
		t.Helper()
		js("resume "+label, `
			document.getElementById("serviceInput").value = "dine_in";
			document.querySelector('[aria-label="Resume `+label+`"]').click();`)
		wait("resumed "+label, `!!document.querySelector("#cart .line")`)
		var got string
		run("read the service", chromedp.Evaluate(`document.getElementById("serviceInput").value`, &got))
		if got != want {
			t.Errorf("%s: service after resume = %q, want %q", label, got, want)
		}
		js("clear", `document.getElementById("clearSale").click(); document.getElementById("clearSale").click();`)
	}

	park("Takeaway order", "takeaway")
	park("No service", "")
	resume("Takeaway order", "takeaway")
	resume("No service", "")
}
