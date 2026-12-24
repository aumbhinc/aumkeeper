package main

// Browser test: on a phone, the floating Aum button must never leave a
// field, total or button unreachable. Scrolled to the end of a page, nothing
// in <main> may sit under it, and a focused field it would cover moves it
// out of the way. Runs when TEST_DATABASE_URL is set and Chrome is
// installed; set AUM_SHOT_DIR to also save what the phone shows.

import (
	"context"
	"fmt"
	"net"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"aumkeeper/db"
	"aumkeeper/internal/render"

	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"
)

// aumCovers lists visible things in <main> that the Aum button overlaps.
const aumCovers = `(() => {
  const b = document.querySelector("aum-guide")?.shadowRoot?.getElementById("open");
  if (!b) return ["no Aum button"];
  const a = b.getBoundingClientRect();
  const hit = [];
  for (const el of document.querySelectorAll("main :is(a,button,input,select,textarea,label,summary,h1,h2,h3,p,dd,dt,.card,[role=status],[role=alert])")) {
    const r = el.getBoundingClientRect();
    if (!r.width || !r.height || !el.checkVisibility({ visibilityProperty: true })) continue;
    if (r.left < a.right && r.right > a.left && r.top < a.bottom && r.bottom > a.top)
      hit.push(el.tagName.toLowerCase() + (el.id ? "#" + el.id : "") + (el.className && typeof el.className === "string" ? "." + el.className.trim().split(/\s+/).join(".") : ""));
  }
  return hit;
})()`

func TestAumButtonLeavesPagesUsableOnPhones(t *testing.T) {
	dbURL, chrome := needBrowser(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	base := "http://" + ln.Addr().String()
	t.Setenv("BASE_URL", base)

	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_aum_fab")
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
	shots := os.Getenv("AUM_SHOT_DIR")

	run := func(t *testing.T, as, path string, dark bool, steps ...chromedp.Action) {
		t.Helper()
		bctx, cancel := newChrome(t, allocCtx)
		defer cancel()
		bctx, cancelT := context.WithTimeout(bctx, 45*time.Second)
		defer cancelT()
		// A background tab gets no focus events; emulate a focused page.
		all := []chromedp.Action{chromedp.EmulateViewport(390, 844, chromedp.EmulateMobile), emulation.SetFocusEmulationEnabled(true)}
		if dark {
			all = append(all, emulation.SetEmulatedMedia().WithFeatures([]*emulation.MediaFeature{{Name: "prefers-color-scheme", Value: "dark"}}))
		}
		all = append(all,
			network.SetCookie("aumkeeper_session", sessions[as]).WithDomain("127.0.0.1").WithPath("/").WithHTTPOnly(true),
			chromedp.Navigate(base+path),
			chromedp.WaitReady("body"),
			chromedp.Poll(`!!document.querySelector("aum-guide")?.shadowRoot?.getElementById("open")`, nil),
		)
		all = append(all, steps...)
		if shots != "" {
			var png []byte
			all = append(all, chromedp.CaptureScreenshot(&png), chromedp.ActionFunc(func(context.Context) error {
				return os.WriteFile(filepath.Join(shots, strings.ReplaceAll(t.Name(), "/", "_")+".png"), png, 0o644)
			}))
		}
		if err := chromedp.Run(bctx, all...); err != nil {
			t.Fatal(err)
		}
	}
	noneCovered := func(t *testing.T, when string) chromedp.Action {
		return chromedp.ActionFunc(func(ctx context.Context) error {
			var hit []string
			if err := chromedp.Evaluate(aumCovers, &hit).Do(ctx); err != nil {
				return err
			}
			if len(hit) > 0 {
				t.Errorf("%s: Aum covers %v", when, hit)
			}
			return nil
		})
	}
	toEnd := chromedp.ActionFunc(func(ctx context.Context) error {
		if err := chromedp.Evaluate(`window.scrollTo(0, document.documentElement.scrollHeight); true`, nil).Do(ctx); err != nil {
			return err
		}
		return chromedp.Sleep(300 * time.Millisecond).Do(ctx)
	})

	pages := []struct{ as, path string }{
		{"empty", "/addproduct?next=order"},
		{"owner", "/addproduct?next=order"},
		{"owner", "/addorder"},
		{"empty", "/addorder"},
		{"owner", "/products"},
		{"owner", "/dashboard"},
	}
	for _, dark := range []bool{false, true} {
		for _, p := range pages {
			name := fmt.Sprintf("%s%s", p.as, strings.NewReplacer("/", "-", "?", "-", "=", "-").Replace(p.path))
			if dark {
				name += "-dark"
			}
			t.Run("end/"+name, func(t *testing.T) {
				run(t, p.as, p.path, dark, toEnd, noneCovered(t, "scrolled to the end of "+p.path))
			})
		}
	}

	// A field sitting under the button moves the button away once focused.
	// The button's home spot: a tucked button (#1263), or one still sliding,
	// is measured as if it weren't, so "under the button" means where it normally floats.
	overlaps := `(sel) => {
	  const o = document.querySelector("aum-guide").shadowRoot.getElementById("open"), b = o.getBoundingClientRect();
	  const dx = new DOMMatrixReadOnly(getComputedStyle(o).transform).m41 || 0;
	  const a = { left: b.left - dx, right: b.right - dx, top: b.top, bottom: b.bottom };
	  const r = document.querySelector(sel).getBoundingClientRect();
	  return r.left < a.right && r.right > a.left && r.top < a.bottom && r.bottom > a.top;
	}`
	// A text field Aum can draft into, and the Save button reached with Tab,
	// which Aum used to ignore.
	for _, tc := range []struct{ name, sel, focus string }{
		{"field", "#reorderLevel", `document.getElementById("reorderLevel").focus({preventScroll: true})`},
		{"save-button", ".entry-summary .btn-primary", `document.querySelector(".entry-summary a.btn").focus({preventScroll: true})`},
	} {
		t.Run("focus/"+tc.name, func(t *testing.T) {
			var before, after bool
			steps := []chromedp.Action{
				chromedp.Evaluate(`(() => {
				  document.querySelector(".more-details").open = true;
				  const a = document.querySelector("aum-guide").shadowRoot.getElementById("open").getBoundingClientRect();
				  const f = document.querySelector("`+tc.sel+`");
				  window.scrollBy(0, f.getBoundingClientRect().top - a.top - 10);
				  return true;
				})()`, nil),
				chromedp.Sleep(200 * time.Millisecond),
				chromedp.Evaluate(`(`+overlaps+`)("`+tc.sel+`")`, &before),
				chromedp.Evaluate(tc.focus+`; true`, nil),
			}
			if tc.name == "save-button" {
				// From Cancel, Tab moves to Save, as a keyboard user would.
				steps = append(steps, chromedp.KeyEvent(kb.Tab))
			}
			steps = append(steps, chromedp.Sleep(200*time.Millisecond), chromedp.Evaluate(`(`+overlaps+`)("`+tc.sel+`")`, &after))
			run(t, "empty", "/addproduct?next=order", false, steps...)
			if !before {
				t.Fatal("setup: the control should start under the Aum button")
			}
			if after {
				t.Error("Aum still covers the focused control")
			}
		})
	}

	// #1263 (#1198 audit, obstacle 2): on a store, the button never sits on
	// an Add or + button. Scrolled through the whole catalog, the topmost
	// element at the centre of every visible stepper button is that button.
	t.Run("store/add-buttons-reachable", func(t *testing.T) {
		var covered []string
		var positions int
		run(t, "owner", "/shop/corner-shop", false, chromedp.ActionFunc(func(ctx context.Context) error {
			var height int
			if err := chromedp.Evaluate(`document.documentElement.scrollHeight`, &height).Do(ctx); err != nil {
				return err
			}
			for y := 0; y <= height; y += 40 {
				var hit []string
				if err := chromedp.Evaluate(fmt.Sprintf(`window.scrollTo(0, %d); true`, y), nil).Do(ctx); err != nil {
					return err
				}
				if err := chromedp.Sleep(80 * time.Millisecond).Do(ctx); err != nil {
					return err
				}
				if err := chromedp.Evaluate(`[...document.querySelectorAll(".commerce-stepper button, #add-to-cart")].filter((b) => {
				  const r = b.getBoundingClientRect(), x = (r.left + r.right) / 2, y = (r.top + r.bottom) / 2;
				  return r.width && y >= 0 && y < innerHeight && document.elementFromPoint(x, y) !== b;
				}).map((b) => b.getAttribute("aria-label") || b.textContent)`, &hit).Do(ctx); err != nil {
					return err
				}
				positions++
				for _, h := range hit {
					covered = append(covered, fmt.Sprintf("%s at scroll %d", h, y))
				}
			}
			return nil
		}))
		if positions == 0 {
			t.Fatal("setup: the store page was not scrolled")
		}
		if len(covered) > 0 {
			t.Errorf("Aum covers store buttons: %v", covered)
		}
	})

	// #1447: taking a payment. The cart slides in, and the payment step
	// replaces it, with no scroll to make the button look again. Both ends
	// and the middle of every button in the sale must reach that button, and
	// nothing may run past the edge of the screen.
	for _, width := range []int64{320, 360, 390, 430} {
		t.Run(fmt.Sprintf("sale/payment-reachable-%d", width), func(t *testing.T) {
			reachable := func(step, button string) chromedp.Action {
				return chromedp.ActionFunc(func(ctx context.Context) error {
					var bad []string
					if err := chromedp.Evaluate(`(() => {
					  const shown = [...document.querySelectorAll(".ticket :is(button,select,input)")].filter((b) => {
					    const r = b.getBoundingClientRect();
					    return r.width > 24 && r.height > 24 && b.checkVisibility({ visibilityProperty: true });
					  });
					  const name = (b) => b.id || b.getAttribute("aria-label") || b.textContent.trim();
					  const out = shown.filter((b) => b.getBoundingClientRect().right > innerWidth).map((b) => name(b) + " runs off the screen");
					  if (!shown.some((b) => b.matches("`+button+`"))) out.push("`+button+` is not shown");
					  for (const b of shown.filter((b) => b.matches("#charge,#saveLater,#complete,#payLater"))) {
					    const r = b.getBoundingClientRect();
					    for (const x of [r.left + 16, (r.left + r.right) / 2, r.right - 24]) {
					      const top = document.elementFromPoint(x, (r.top + r.bottom) / 2);
					      if (!b.contains(top)) out.push(name(b) + " is covered by " + (top ? top.tagName.toLowerCase() : "nothing"));
					    }
					  }
					  return out;
					})()`, &bad).Do(ctx); err != nil {
						return err
					}
					if len(bad) > 0 {
						t.Errorf("%s: %s", step, strings.Join(bad, "; "))
					}
					return nil
				})
			}
			run(t, "owner", "/addorder", false,
				chromedp.EmulateViewport(width, 740, chromedp.EmulateMobile),
				chromedp.Evaluate(`document.querySelector(".tile:not(.out)").click(); document.getElementById("barInfo").click(); true`, nil),
				chromedp.Sleep(700*time.Millisecond),
				reachable("cart", "#charge"),
				chromedp.Evaluate(`document.getElementById("charge").click(); true`, nil),
				chromedp.Sleep(500*time.Millisecond),
				reachable("payment", "#otherMethod"),
			)
		})
	}
}
