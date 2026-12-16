package main

// Audit (#891, D01-01): on a 390×844 phone, does the floating Aum button
// cover anything on any page the screenshot suite knows about? Two checks per
// page, in light and dark: scrolled to the end, nothing in <main> sits under
// the button; and tabbing through every control, no focused control is left
// under it. Findings are reported, not failed: set AUM_AUDIT=1 to run, and
// AUM_AUDIT_OUT to write a JSON report.

import (
	"context"
	"encoding/json"
	"net"
	"net/http/httptest"
	"os"
	"sort"
	"testing"
	"time"

	"aumkeeper/db"
	"aumkeeper/internal/render"

	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"
)

type aumAuditRow struct {
	Screen   string   `json:"screen"`
	Path     string   `json:"path"`
	As       string   `json:"as"`
	Dark     bool     `json:"dark"`
	NoButton bool     `json:"no_button,omitempty"`
	AtEnd    []string `json:"covered_at_end,omitempty"`
	Focused  []string `json:"covered_when_focused,omitempty"`
	Err      string   `json:"error,omitempty"`
}

const aumFocusCovered = `(() => {
  const b = document.querySelector("aum-guide")?.shadowRoot?.getElementById("open");
  const el = document.activeElement;
  if (!b || !el || el === document.body || el.tagName === "AUM-GUIDE") return "";
  const a = b.getBoundingClientRect(), r = el.getBoundingClientRect();
  if (!r.width || !r.height) return "";
  if (r.left < a.right && r.right > a.left && r.top < a.bottom && r.bottom > a.top)
    return el.tagName.toLowerCase() + (el.id ? "#" + el.id : "") + (el.name ? "[name=" + el.name + "]" : "") + " \"" + (el.innerText || el.value || el.getAttribute("aria-label") || "").trim().slice(0, 40) + "\"";
  return "";
})()`

func TestAumOverlapAudit(t *testing.T) {
	if os.Getenv("AUM_AUDIT") != "1" {
		t.Skip("set AUM_AUDIT=1 to run the #891 audit")
	}
	dbURL, chrome := needBrowser(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	base := "http://" + ln.Addr().String()
	t.Setenv("BASE_URL", base)
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_aum_audit")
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

	var rows []aumAuditRow
	seen := map[string]bool{}
	for _, dark := range []bool{false, true} {
		for _, sc := range screenshotScreens(base, publicPageRoutes(t, base)) {
			key := sc.As + sc.Path + sc.WantURL
			if seen[key+boolKey(dark)] {
				continue
			}
			seen[key+boolKey(dark)] = true
			row := aumAuditRow{Screen: sc.Name, Path: sc.Path, As: sc.As, Dark: dark}
			bctx, cancel := newChrome(t, allocCtx)
			bctx, cancelT := context.WithTimeout(bctx, 60*time.Second)
			acts := []chromedp.Action{chromedp.EmulateViewport(390, 844, chromedp.EmulateMobile), emulation.SetFocusEmulationEnabled(true)}
			if dark {
				acts = append(acts, emulation.SetEmulatedMedia().WithFeatures([]*emulation.MediaFeature{{Name: "prefers-color-scheme", Value: "dark"}}))
			}
			if sc.As != "" {
				acts = append(acts, network.SetCookie("aumkeeper_session", sessions[sc.As]).WithDomain("127.0.0.1").WithPath("/").WithHTTPOnly(true))
			}
			acts = append(acts, chromedp.Navigate(base+sc.Path), chromedp.WaitReady("body"))
			acts = append(acts, sc.Steps...)
			acts = append(acts, chromedp.Sleep(400*time.Millisecond), chromedp.ActionFunc(func(ctx context.Context) error {
				var has bool
				if err := chromedp.Evaluate(`!!document.querySelector("aum-guide")?.shadowRoot?.getElementById("open")`, &has).Do(ctx); err != nil {
					return err
				}
				if !has {
					row.NoButton = true
					return nil
				}
				if err := chromedp.Evaluate(`window.scrollTo(0, document.documentElement.scrollHeight); true`, nil).Do(ctx); err != nil {
					return err
				}
				_ = chromedp.Sleep(300 * time.Millisecond).Do(ctx)
				if err := chromedp.Evaluate(aumCovers, &row.AtEnd).Do(ctx); err != nil {
					return err
				}
				// Tab through the page from the top.
				if err := chromedp.Evaluate(`window.scrollTo(0,0); document.activeElement?.blur(); true`, nil).Do(ctx); err != nil {
					return err
				}
				got := map[string]bool{}
				for i := 0; i < 80; i++ {
					if err := chromedp.KeyEvent(kb.Tab).Do(ctx); err != nil {
						return err
					}
					_ = chromedp.Sleep(120 * time.Millisecond).Do(ctx)
					var hit string
					if err := chromedp.Evaluate(aumFocusCovered, &hit).Do(ctx); err != nil {
						return err
					}
					if hit != "" && !got[hit] {
						got[hit] = true
						row.Focused = append(row.Focused, hit)
					}
				}
				return nil
			}))
			if err := chromedp.Run(bctx, acts...); err != nil {
				row.Err = err.Error()
			}
			cancelT()
			cancel()
			rows = append(rows, row)
			if len(row.AtEnd) > 0 || len(row.Focused) > 0 || row.Err != "" {
				t.Logf("FINDING %s %s dark=%v end=%v focus=%v err=%s", sc.Name, sc.Path, dark, row.AtEnd, row.Focused, row.Err)
			}
		}
	}
	sort.SliceStable(rows, func(i, j int) bool { return rows[i].Screen < rows[j].Screen })
	if out := os.Getenv("AUM_AUDIT_OUT"); out != "" {
		b, _ := json.MarshalIndent(rows, "", "  ")
		if err := os.WriteFile(out, b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	t.Logf("audited %d page states", len(rows))
}

func boolKey(b bool) string {
	if b {
		return "/dark"
	}
	return "/light"
}
