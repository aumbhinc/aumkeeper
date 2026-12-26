package main

import (
	"context"
	"net"
	"net/http/httptest"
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

// phoneReport is what the page looks like on a phone: whether it scrolls
// sideways, and every control an owner has to reach in the review.
type phoneReport struct {
	ClientWidth int      `json:"clientWidth"`
	ScrollWidth int      `json:"scrollWidth"`
	BodyScroll  int      `json:"bodyScroll"`
	FixLinks    int      `json:"fixLinks"`
	Buttons     int      `json:"buttons"`
	Checks      int      `json:"checks"`
	Problems    []string `json:"problems"`
}

// Measured in the page: every issue link, button and tick box of the
// review is at least 44 by 44 CSS pixels, inside the screen's width, and is
// the element that receives a tap at its centre (nothing covers it).
const phoneAudit = `(() => {
	const out = {
		clientWidth: document.documentElement.clientWidth,
		scrollWidth: document.documentElement.scrollWidth,
		bodyScroll: document.body.scrollWidth,
		fixLinks: document.querySelectorAll('ul[aria-label^="Issues for"] a').length,
		buttons: document.querySelectorAll('main button.commerce-button').length,
		checks: document.querySelectorAll('main label.commerce-check').length,
		problems: [],
	};
	const controls = document.querySelectorAll('ul[aria-label^="Issues for"] a, main button.commerce-button, main label.commerce-check');
	controls.forEach((el) => {
		el.scrollIntoView({ block: 'center', behavior: 'instant' });
		const r = el.getBoundingClientRect();
		const what = el.tagName + ' "' + (el.textContent || '').trim().slice(0, 40) + '"';
		if (r.width < 43.99 || r.height < 43.99) out.problems.push(what + ' is ' + r.width.toFixed(1) + 'x' + r.height.toFixed(1));
		if (r.left < 0 || r.right > out.clientWidth + 0.5) out.problems.push(what + ' sticks out of the screen');
		const hit = document.elementFromPoint(r.left + r.width / 2, r.top + r.height / 2);
		if (!hit || !el.contains(hit)) out.problems.push(what + ' is covered by ' + (hit ? hit.tagName + '#' + hit.id : 'nothing'));
	});
	window.scrollTo(0, 0);
	return out;
})()`

// TestCatalogReviewOnAPhone is the phone-sized check for issue 436 on the
// real page: products added by hand, imported, and already online are all
// listed on /online-store/products at 390x844 without sideways scrolling,
// and each issue's fix link and the publish controls can be reached and
// tapped at the touch size the design rules require (44px).
func TestCatalogReviewOnAPhone(t *testing.T) {
	dbURL, chrome := needBrowser(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	base := "http://" + ln.Addr().String()
	t.Setenv("BASE_URL", base)

	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_catalog_phone")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	templates := loadTemplates(t)
	t.Chdir("../..")
	app := secureHandler(buildRoutes(render.NewRenderer(templates, false), pool), true)
	s := seedCatalogSources(t, ctx, pool, app)
	srv := httptest.NewUnstartedServer(app)
	srv.Listener.Close()
	srv.Listener = ln
	srv.Start()
	defer srv.Close()

	allocCtx, cancelAlloc := chromeAllocator(ctx, chrome)
	defer cancelAlloc()
	bctx, cancel := newChrome(t, allocCtx)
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
	step := func(name string, actions ...chromedp.Action) {
		t.Helper()
		if err := chromedp.Run(bctx, actions...); err != nil {
			var where string
			_ = chromedp.Run(bctx, chromedp.Evaluate(`location.pathname + location.search + location.hash`, &where))
			t.Fatalf("%s: %v (at %s; js errors %q)", name, err, where, jsErrs)
		}
	}
	audit := func(name, path string, minLinks, minButtons, minChecks int) {
		t.Helper()
		var rep phoneReport
		step(name,
			chromedp.Navigate(base+path),
			chromedp.WaitVisible(`#review-h`, chromedp.ByQuery),
			chromedp.Evaluate(phoneAudit, &rep),
		)
		t.Logf("%s: width %d, page %d, body %d, %d fix links, %d buttons, %d tick boxes", name,
			rep.ClientWidth, rep.ScrollWidth, rep.BodyScroll, rep.FixLinks, rep.Buttons, rep.Checks)
		if rep.ClientWidth != 390 {
			t.Errorf("%s: the screen is %d wide, want 390", name, rep.ClientWidth)
		}
		if rep.ScrollWidth > rep.ClientWidth || rep.BodyScroll > rep.ClientWidth {
			t.Errorf("%s: the page scrolls sideways (page %d, body %d, screen %d)", name, rep.ScrollWidth, rep.BodyScroll, rep.ClientWidth)
		}
		if rep.FixLinks < minLinks || rep.Buttons < minButtons || rep.Checks < minChecks {
			t.Errorf("%s: %d fix links, %d buttons, %d tick boxes; want at least %d, %d, %d", name, rep.FixLinks, rep.Buttons, rep.Checks, minLinks, minButtons, minChecks)
		}
		for _, p := range rep.Problems {
			t.Errorf("%s: %s", name, p)
		}
	}

	step("phone: sign in",
		chromedp.EmulateViewport(390, 844, chromedp.EmulateMobile),
		emulation.SetEmulatedMedia().WithFeatures([]*emulation.MediaFeature{{Name: "prefers-reduced-motion", Value: "reduce"}}),
		network.SetCookie("aumkeeper_session", s.ownerToken).WithDomain("127.0.0.1").WithPath("/").WithHTTPOnly(true),
	)
	// All seven products: Sell all online, and a Save button and a Sell
	// online box on each.
	audit("phone: whole catalog", "/online-store/products", 11, 8, 7)
	// The not-yet-online review: three tick boxes, Sell the chosen ones,
	// and Sell all online, besides the three cards.
	audit("phone: not yet online", "/online-store/products?show=waiting", 4, 5, 6)

	// A fix link takes the owner to the field: the price of the imported
	// product that has none.
	poster := strconv.Itoa(s.ids["Imported poster"])
	var top float64
	step("phone: tap Set a price on the imported product",
		chromedp.Navigate(base+"/online-store/products"),
		chromedp.WaitVisible(`a[href="#price-`+poster+`"]`, chromedp.ByQuery),
		chromedp.Click(`a[href="#price-`+poster+`"]`, chromedp.ByQuery),
		chromedp.Poll(`(() => { const r = document.getElementById("price-`+poster+`").getBoundingClientRect(); return r.top >= -1 && r.bottom <= window.innerHeight; })()`, nil, chromedp.WithPollingTimeout(5*time.Second)),
		chromedp.Evaluate(`document.getElementById("price-`+poster+`").getBoundingClientRect().top`, &top),
	)
	// And one that leaves the page: the manual product's photo.
	tea := strconv.Itoa(s.ids["Manual tea"])
	step("phone: tap Add a photo on the manual product",
		chromedp.Navigate(base+"/online-store/products"),
		chromedp.WaitVisible(`a[href="/products/`+tea+`"]`, chromedp.ByQuery),
		chromedp.Click(`a[href="/products/`+tea+`"]`, chromedp.ByQuery),
	)
	// The tap navigates, so read the address until it settles, riding out
	// the navigation itself.
	var path string
	for deadline := time.Now().Add(10 * time.Second); ; {
		err := chromedp.Run(bctx, chromedp.Evaluate(`location.pathname`, &path))
		if err == nil && path == "/products/"+tea {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("Add a photo went to %q (%v), want /products/%s", path, err, tea)
		}
		time.Sleep(200 * time.Millisecond)
	}
	if len(jsErrs) > 0 {
		t.Errorf("JavaScript errors: %q", jsErrs)
	}
}
