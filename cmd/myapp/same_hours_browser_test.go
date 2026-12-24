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

// TestSamePickupHoursEveryDayInBrowser (#1463): one day's hours go to every
// day with one tap, a day can still be cleared, and nothing is stored until
// the owner saves.
func TestSamePickupHoursEveryDayInBrowser(t *testing.T) {
	dbURL, chrome := needBrowser(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	base := "http://" + ln.Addr().String()
	t.Setenv("BASE_URL", base)
	t.Setenv("STOREFRONT_ORDERS_ENABLED", "true")
	t.Setenv("CHECKOUT_SIGNING_KEY", "kkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkk")
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_same_hours")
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
	bctx, cancelT := context.WithTimeout(bctx, 60*time.Second)
	defer cancelT()
	do := func(name string, actions ...chromedp.Action) {
		t.Helper()
		if err := chromedp.Run(bctx, actions...); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
	// set types into a time box; hours reads the whole form, Sunday first.
	set := func(name, value string) chromedp.Action {
		return chromedp.Evaluate(`(() => { const i = document.querySelector("[name=`+name+`]"); i.value = "`+value+`"; i.dispatchEvent(new Event("input", { bubbles: true })); return true; })()`, nil)
	}
	hours := func(into *string) chromedp.Action {
		return chromedp.Evaluate(`[0,1,2,3,4,5,6].map((d) => document.querySelector("[name=opens-" + d + "]").value + "-" + document.querySelector("[name=closes-" + d + "]").value).join(" ")`, into)
	}
	open := chromedp.Navigate(base + "/online-store")
	form := chromedp.WaitReady("#same-hours", chromedp.ByQuery)
	var before, filled, unsaved, saved, after, label string
	var offered bool
	do("start with no hours",
		chromedp.EmulateViewport(390, 844, chromedp.EmulateMobile),
		network.SetCookie("aumkeeper_session", sessions["owner"]).WithDomain("127.0.0.1").WithPath("/").WithHTTPOnly(true),
		open, form,
		chromedp.Evaluate(`document.querySelectorAll("input[type=time]").forEach((i) => { i.value = ""; i.dispatchEvent(new Event("input", { bubbles: true })); }); !document.getElementById("same-hours").hidden`, &offered),
		hours(&before),
	)
	if offered {
		t.Error("offered with no hours filled in")
	}
	do("fill in Monday and use it every day",
		set("opens-1", "06:00"), set("closes-1", "21:00"),
		chromedp.WaitVisible("#same-hours", chromedp.ByQuery),
		chromedp.Evaluate(`document.getElementById("same-hours").textContent + " under " + document.getElementById("same-hours-row").previousElementSibling.querySelector("legend").textContent`, &label),
		chromedp.Click("#same-hours", chromedp.ByQuery),
		hours(&filled),
	)
	if want := "Use Monday’s hours every day under Monday"; label != want {
		t.Errorf("button: %q, want %q", label, want)
	}
	if want := "06:00-21:00 06:00-21:00 06:00-21:00 06:00-21:00 06:00-21:00 06:00-21:00 06:00-21:00"; filled != want {
		t.Errorf("filled in: %q, want %q", filled, want)
	}
	do("leave without saving", open, form, hours(&unsaved))
	if unsaved == filled {
		t.Error("hours were stored before Save pickup hours")
	}
	do("again, closed on Sunday, and save",
		set("opens-1", "06:00"), set("closes-1", "21:00"),
		chromedp.Evaluate(`document.querySelectorAll("input[type=time]").forEach((i) => { if (!/-1$/.test(i.name)) i.value = ""; }); document.querySelector("[name=opens-1]").dispatchEvent(new Event("input", { bubbles: true })); true`, nil),
		chromedp.Click("#same-hours", chromedp.ByQuery),
		set("opens-0", ""), set("closes-0", ""), hours(&saved),
		chromedp.Evaluate(`document.getElementById("same-hours").form.querySelector(".commerce-actions .commerce-button:not([type])").click(); true`, nil),
		chromedp.Sleep(800*time.Millisecond), open, form, hours(&after),
	)
	if want := "- 06:00-21:00 06:00-21:00 06:00-21:00 06:00-21:00 06:00-21:00 06:00-21:00"; saved != want || after != want {
		t.Errorf("before saving %q, after %q, want %q", saved, after, want)
	}
}
