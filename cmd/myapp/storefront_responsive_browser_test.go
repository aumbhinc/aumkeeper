package main

// #897 (D01-07): the customer storefront (catalog, cart, checkout and
// order received) works at phone, tablet and desktop widths, in light and
// dark: no sideways scrolling, nothing sticking out of the page, and every
// button, field and list link at least 44px tall (docs/type-and-layout.md).
// Runs when TEST_DATABASE_URL is set and Chrome is installed.

import (
	"context"
	"fmt"
	"net"
	"net/http/httptest"
	"testing"
	"time"

	"aumkeeper/db"
	"aumkeeper/internal/render"

	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/chromedp"
)

// storeLayoutProblems lists layout problems on the current page.
const storeLayoutProblems = `(() => {
  const out = [];
  const w = document.documentElement.clientWidth;
  if (document.documentElement.scrollWidth > w + 1) out.push("page scrolls sideways: " + document.documentElement.scrollWidth + "px wide in " + w + "px");
  const name = (el) => el.tagName.toLowerCase() + (el.id ? "#" + el.id : "") + (el.innerText ? ' "' + el.innerText.trim().replace(/\s+/g, " ").slice(0, 30) + '"' : "");
  for (const el of document.querySelectorAll("main *")) {
    const r = el.getBoundingClientRect();
    // Skip what is hidden on purpose: the off-screen default submit button
    // of the cart form is aria-hidden and out of the tab order.
    if (!r.width || !r.height || !el.checkVisibility() || el.closest("[aria-hidden=true]")) continue;
    if (r.right > w + 1 || r.left < -1) { out.push(name(el) + " sticks out of the page"); continue; }
    if (el.matches("button, input:not([type=hidden]), select, textarea, .commerce-button, li > a, nav a") && r.height < 43.5) {
      out.push(name(el) + " is " + Math.round(r.height) + "px tall, under 44px");
    }
  }
  return [...new Set(out)].slice(0, 20);
})()`

func TestStorefrontResponsive(t *testing.T) {
	dbURL, chrome := needBrowser(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	base := "http://" + ln.Addr().String()
	t.Setenv("BASE_URL", base)
	t.Setenv("STOREFRONT_ORDERS_ENABLED", "true")
	t.Setenv("CHECKOUT_SIGNING_KEY", randomHex(t, 32))

	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_store_responsive")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	seedScreenshotData(t, ctx, pool)
	templates := loadTemplates(t)
	t.Chdir("../..")
	srv := httptest.NewUnstartedServer(secureHandler(buildRoutes(render.NewRenderer(templates, false), pool), true))
	srv.Listener.Close()
	srv.Listener = ln
	srv.Start()
	defer srv.Close()

	allocCtx, cancelAlloc := chromeAllocator(ctx, chrome, chromedp.Flag("hide-scrollbars", true))
	defer cancelAlloc()

	sizes := []struct {
		name   string
		w, h   int64
		mobile bool
	}{
		{"phone-360", 360, 740, true},
		{"tablet-768", 768, 1024, true},
		{"desktop-1280", 1280, 800, false},
	}
	for _, sc := range screenshotScreens(base, publicPageRoutes(t, base)) {
		if sc.Group != "store" {
			continue
		}
		for _, size := range sizes {
			for _, dark := range []bool{false, true} {
				mode := "light"
				if dark {
					mode = "dark"
				}
				// Cart and checkout steps count against the shop's write limit
				// (30 a minute per address), so the screens that need them run
				// dark at phone width only; light runs at every width.
				if dark && len(sc.Steps) > 0 && size.name != "phone-360" {
					continue
				}
				t.Run(fmt.Sprintf("%s/%s/%s", sc.Name, size.name, mode), func(t *testing.T) {
					bctx, cancel := newChrome(t, allocCtx)
					defer cancel()
					bctx, cancelT := context.WithTimeout(bctx, 90*time.Second)
					defer cancelT()
					var opts []chromedp.EmulateViewportOption
					if size.mobile {
						opts = append(opts, chromedp.EmulateMobile)
					}
					acts := []chromedp.Action{chromedp.EmulateViewport(size.w, size.h, opts...)}
					if dark {
						acts = append(acts, emulation.SetEmulatedMedia().WithFeatures([]*emulation.MediaFeature{{Name: "prefers-color-scheme", Value: "dark"}}))
					}
					acts = append(acts, chromedp.Navigate(base+sc.Path), chromedp.WaitReady("body"))
					acts = append(acts, sc.Steps...)
					var problems []string
					acts = append(acts, chromedp.WaitReady("body"), chromedp.Sleep(250*time.Millisecond), chromedp.Evaluate(storeLayoutProblems, &problems))
					if err := chromedp.Run(bctx, acts...); err != nil {
						t.Fatalf("%s: %v", sc.Path, err)
					}
					for _, p := range problems {
						t.Errorf("%s at %dpx %s: %s", sc.Name, size.w, mode, p)
					}
				})
			}
		}
	}
}
