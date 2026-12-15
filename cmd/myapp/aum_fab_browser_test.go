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
	dbURL := os.Getenv("TEST_DATABASE_URL")
	chrome := chromePath()
	if dbURL == "" || chrome == "" {
		t.Skip("needs TEST_DATABASE_URL and Chrome")
	}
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

	opts := append(chromedp.DefaultExecAllocatorOptions[:], chromedp.ExecPath(chrome), chromedp.Flag("hide-scrollbars", true))
	allocCtx, cancelAlloc := chromedp.NewExecAllocator(ctx, opts...)
	defer cancelAlloc()
	shots := os.Getenv("AUM_SHOT_DIR")

	run := func(t *testing.T, as, path string, dark bool, steps ...chromedp.Action) {
		t.Helper()
		bctx, cancel := chromedp.NewContext(allocCtx)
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
	overlaps := `(sel) => {
	  const a = document.querySelector("aum-guide").shadowRoot.getElementById("open").getBoundingClientRect();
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
}
