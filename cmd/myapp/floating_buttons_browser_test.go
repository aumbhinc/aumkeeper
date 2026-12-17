package main

// Browser test for the shared floating-button stack (#892, tokens.css):
// on every page in the screenshot suite, public, workspace and storefront
// (cart and checkout included, #897), at three phone widths:
//
//   - no two floating controls (Aum, Send feedback, a page's own add
//     button) overlap each other or a bottom bar (data-fab-bar);
//   - scrolled to the end, nothing in <main> sits under a floating control;
//   - at 390px, tabbing through the first 40 controls never leaves the focused control
//     under a floating control.
//
// 390px runs in light, dark, and light with a 34px bottom safe-area inset
// (an iPhone home bar), set through --fab-safe; 360px and 430px run in
// light. Runs when TEST_DATABASE_URL is set and Chrome is installed.

import (
	"context"
	"fmt"
	"net"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"aumkeeper/db"
	"aumkeeper/internal/render"

	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"
)

// fabSetup defines window.__fab: the visible floating controls and bars,
// and an overlap helper. Hidden (scrolled-away) controls are skipped.
const fabSetup = `(() => {
  const shown = (el) => {
    const r = el.getBoundingClientRect();
    if (!r.width || !r.height || r.bottom <= 0 || r.top >= innerHeight || r.right <= 0 || r.left >= innerWidth) return null;
    if (!el.checkVisibility({ visibilityProperty: true, opacityProperty: true })) return null;
    if (getComputedStyle(el).pointerEvents === "none") return null;
    return r;
  };
  const hit = (a, b) => a.left < b.right && a.right > b.left && a.top < b.bottom && a.bottom > b.top;
  const name = (el) => el.tagName.toLowerCase() + (el.id ? "#" + el.id : "") +
    (typeof el.className === "string" && el.className.trim() ? "." + el.className.trim().split(/\s+/).join(".") : "") +
    (el.innerText ? ' "' + el.innerText.trim().replace(/\s+/g, " ").slice(0, 30) + '"' : "");
  const floats = () => {
    const out = [];
    const aum = document.querySelector("aum-guide")?.shadowRoot?.getElementById("open");
    if (aum) { const r = shown(aum); if (r) out.push({ name: "Aum", el: aum, r }); }
    for (const el of document.querySelectorAll("[data-fab]")) { const r = shown(el); if (r) out.push({ name: el.dataset.fab, el, r }); }
    return out;
  };
  const bars = () => [...document.querySelectorAll("[data-fab-bar]")].map((el) => ({ el, r: shown(el) })).filter((b) => b.r);
  window.__fab = { shown, hit, name, floats, bars };
  return true;
})()`

// fabEachOther lists floating controls that overlap each other or a bar.
const fabEachOther = `(() => {
  const f = __fab.floats(), out = [];
  for (let i = 0; i < f.length; i++) {
    for (let j = i + 1; j < f.length; j++) if (__fab.hit(f[i].r, f[j].r)) out.push(f[i].name + " overlaps " + f[j].name);
    for (const b of __fab.bars()) if (__fab.hit(f[i].r, b.r)) out.push(f[i].name + " overlaps the bar " + __fab.name(b.el));
  }
  return out;
})()`

// fabCoveredMain lists visible things in <main> under a floating control.
const fabCoveredMain = `(() => {
  const f = __fab.floats(), out = [];
  for (const el of document.querySelectorAll("main :is(a,button,input,select,textarea,label,summary,h1,h2,h3,p,dd,dt,.card,[role=status],[role=alert])")) {
    const r = __fab.shown(el);
    if (!r) continue;
    for (const c of f) if (!c.el.contains(el) && __fab.hit(r, c.r)) out.push(__fab.name(el) + " under " + c.name);
  }
  return out;
})()`

// fabCoveredFocus names the focused control if a floating control covers it.
const fabCoveredFocus = `(() => {
  const el = document.activeElement;
  if (!el || el === document.body || el.tagName === "AUM-GUIDE" || el.closest("[data-fab],[data-fab-bar]")) return "";
  const r = __fab.shown(el);
  if (!r) return "";
  for (const c of __fab.floats()) if (__fab.hit(r, c.r)) return __fab.name(el) + " under " + c.name;
  return "";
})()`

func TestFloatingButtonsOnPhones(t *testing.T) {
	dbURL, chrome := needBrowser(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	base := "http://" + ln.Addr().String()
	t.Setenv("BASE_URL", base)

	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_floating_buttons")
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

	allocCtx, cancelAlloc := chromeAllocator(ctx, chrome, chromedp.Flag("hide-scrollbars", true))
	defer cancelAlloc()

	type variant struct {
		name     string
		w, h     int64
		dark     bool
		safe     string // --fab-safe override, "" for none
		keyboard bool
	}
	variants := []variant{
		{"390-light", 390, 844, false, "", true},
		{"390-dark", 390, 844, true, "", false},
		{"390-safe-area", 390, 844, false, "34px", false},
		{"360-light", 360, 740, false, "", false},
		{"430-light", 430, 932, false, "", false},
	}
	screens := screenshotScreens(base, publicPageRoutes(t, base))

	// Four workers, each with its own Chrome, share the cases. Within a
	// worker cases run one after another in a fresh tab, with the cookies
	// cleared first, so sign-ins never leak between cases; across workers
	// they run at the same time. t.Run may be called from several goroutines.
	type job struct {
		v  variant
		sc screen
	}
	jobs := make(chan job)
	var wg sync.WaitGroup
	for w := 0; w < 4; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			browser, cancelBrowser := newChrome(t, allocCtx)
			defer cancelBrowser()
			for j := range jobs {
				v, sc := j.v, j.sc
				t.Run(v.name+"/"+sc.Name, func(t *testing.T) {
					// Storefront screens place cart and checkout steps; like the
					// screenshot suite they get a fresh Chrome of their own.
					store := sc.Group == "store"
					var bctx context.Context
					var cancel context.CancelFunc
					if store {
						bctx, cancel = newChrome(t, allocCtx)
					} else {
						bctx, cancel = chromedp.NewContext(browser)
					}
					defer cancel()
					bctx, cancelT := context.WithTimeout(bctx, 60*time.Second)
					defer cancelT()

					acts := []chromedp.Action{
						network.ClearBrowserCookies(),
						chromedp.EmulateViewport(v.w, v.h, chromedp.EmulateMobile),
					}
					if v.keyboard && !store {
						// A background tab gets no focus events.
						acts = append(acts, emulation.SetFocusEmulationEnabled(true))
					}
					if v.dark {
						acts = append(acts, emulation.SetEmulatedMedia().WithFeatures([]*emulation.MediaFeature{{Name: "prefers-color-scheme", Value: "dark"}}))
					}
					if sc.As != "" {
						acts = append(acts, network.SetCookie("aumkeeper_session", sessions[sc.As]).WithDomain("127.0.0.1").WithPath("/").WithHTTPOnly(true))
					}
					acts = append(acts, chromedp.Navigate(base+sc.Path), chromedp.WaitReady("body"))
					// Stage marks for the storefront screens, whose steps have been
					// slow to diagnose in CI.
					began := time.Now()
					mark := func(stage string) chromedp.Action {
						return chromedp.ActionFunc(func(context.Context) error {
							if store {
								t.Logf("%s: %s after %v", sc.Name, stage, time.Since(began).Round(time.Millisecond))
							}
							return nil
						})
					}
					acts = append(acts, mark("loaded"))
					if store && len(sc.Steps) > 0 {
						// The suite's chromedp.Submit steps hang in this test, so
						// the storefront flow is driven with requestSubmit here.
						acts = append(acts, storeFlow(base, sc.Name)...)
					} else {
						acts = append(acts, sc.Steps...)
					}
					acts = append(acts,
						mark("steps done"),
						chromedp.WaitReady("body"),
						mark("ready"),
						chromedp.Poll(`!!document.querySelector("aum-guide")?.shadowRoot?.getElementById("open")`, nil, chromedp.WithPollingTimeout(15*time.Second)),
					)
					acts = append(acts, mark("Aum found"))
					if v.safe != "" {
						acts = append(acts, chromedp.Evaluate(fmt.Sprintf(`document.body.style.setProperty("--fab-safe", %q); true`, v.safe), nil))
					}
					acts = append(acts,
						chromedp.Sleep(300*time.Millisecond),
						chromedp.Evaluate(fabSetup, nil),
						chromedp.ActionFunc(func(ctx context.Context) error {
							var hits []string
							if err := chromedp.Evaluate(fabEachOther, &hits).Do(ctx); err != nil {
								return err
							}
							for _, h := range hits {
								t.Errorf("%s: %s", sc.Path, h)
							}
							return nil
						}),
						chromedp.Evaluate(`window.scrollTo({ top: document.documentElement.scrollHeight, behavior: "instant" }); true`, nil),
						chromedp.Sleep(350*time.Millisecond),
						chromedp.ActionFunc(func(ctx context.Context) error {
							var hits []string
							if err := chromedp.Evaluate(fabCoveredMain, &hits).Do(ctx); err != nil {
								return err
							}
							for _, h := range hits {
								t.Errorf("%s scrolled to the end: %s", sc.Path, h)
							}
							return nil
						}),
					)
					if v.keyboard && !store {
						acts = append(acts,
							chromedp.Evaluate(`window.scrollTo({ top: 0, behavior: "instant" }); document.activeElement?.blur(); true`, nil),
							chromedp.ActionFunc(func(ctx context.Context) error {
								seen := map[string]bool{}
								for i := 0; i < 40; i++ {
									if err := chromedp.KeyEvent(kb.Tab).Do(ctx); err != nil {
										return err
									}
									if err := chromedp.Sleep(40 * time.Millisecond).Do(ctx); err != nil {
										return err
									}
									var hit string
									if err := chromedp.Evaluate(fabCoveredFocus, &hit).Do(ctx); err != nil {
										return err
									}
									if hit != "" && !seen[hit] {
										seen[hit] = true
										t.Errorf("%s with keyboard focus: %s", sc.Path, hit)
									}
								}
								return nil
							}),
						)
					}
					if err := chromedp.Run(bctx, acts...); err != nil {
						t.Fatalf("%s: %v", sc.Path, err)
					}
				})
			}
		}()
	}
	for _, v := range variants {
		for _, sc := range screens {
			jobs <- job{v, sc}
		}
	}
	close(jobs)
	wg.Wait()
}

// storeFlow puts one item in the cart and, for the later screens, goes on
// to checkout and places a pickup order, using the page's own forms.
func storeFlow(base, name string) []chromedp.Action {
	send := func(js string) []chromedp.Action {
		return []chromedp.Action{
			chromedp.Evaluate(js, nil),
			chromedp.Sleep(1500 * time.Millisecond),
			chromedp.WaitReady("body"),
		}
	}
	acts := send(`(() => {
	  const f = document.querySelector("form.commerce-stack");
	  f.querySelector("input[data-cents]").value = "1";
	  f.requestSubmit();
	  return true;
	})()`)
	if name == "store-cart" {
		return acts
	}
	acts = append(acts, chromedp.Navigate(base+"/shop/corner-shop/cart/checkout"), chromedp.WaitReady("body"))
	if name == "store-checkout" {
		return acts
	}
	return append(acts, send(`(() => {
	  const f = document.querySelector("form[method=post]");
	  f.querySelector("input[name=name]").value = "Pat Example";
	  f.querySelector("input[name=email]").value = "pat@example.test";
	  f.querySelector("input[name=phone]").value = "555-0100";
	  f.requestSubmit();
	  return true;
	})()`)...)
}
