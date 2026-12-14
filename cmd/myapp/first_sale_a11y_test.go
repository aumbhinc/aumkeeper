package main

import (
	"context"
	"fmt"
	"net"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"aumkeeper/db"
	"aumkeeper/internal/render"

	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/chromedp"
)

// a11yAudit checks the rendered page for the accessibility faults a
// machine can find reliably (issue 412). It returns one line per fault.
// It is not a full WCAG audit: contrast is checked against the tokens in
// api/tokens_test.go, and screen reader and zoom checks are done by hand.
const a11yAudit = `(() => {
  const out = [];
  const shown = el => {
    if (!el.getClientRects().length) return false;
    const cs = getComputedStyle(el);
    return cs.visibility !== "hidden" && cs.display !== "none" && !el.closest("[inert]");
  };
  const desc = el => {
    let s = el.tagName.toLowerCase();
    if (el.id) s += "#" + el.id;
    if (typeof el.className === "string" && el.className.trim()) s += "." + el.className.trim().split(/\s+/).join(".");
    if (el.getAttribute("name")) s += "[name=" + el.getAttribute("name") + "]";
    const t = (el.textContent || "").trim().replace(/\s+/g, " ").slice(0, 40);
    return t ? s + " \"" + t + "\"" : s;
  };
  const textOf = n => {
    if (n.nodeType === 3) return n.textContent;
    if (n.nodeType !== 1 || n.getAttribute("aria-hidden") === "true") return "";
    if (n.tagName === "IMG") return n.getAttribute("alt") || "";
    if (n.tagName.toLowerCase() === "svg") { const t = n.querySelector("title"); return n.getAttribute("aria-label") || (t ? t.textContent : ""); }
    return [...n.childNodes].map(textOf).join("");
  };
  const ids = s => (s || "").trim().split(/\s+/).filter(Boolean);
  const name = el => {
    const lb = ids(el.getAttribute("aria-labelledby")).map(i => document.getElementById(i)).filter(Boolean).map(e => e.textContent.trim()).join(" ").trim();
    if (lb) return lb;
    const al = (el.getAttribute("aria-label") || "").trim();
    if (al) return al;
    if (el.labels && el.labels.length) { const s = [...el.labels].map(l => textOf(l).trim()).join(" ").trim(); if (s) return s; }
    if (el.tagName === "INPUT" && /^(submit|button|reset)$/.test(el.type)) return el.value || "";
    if (!/^(INPUT|SELECT|TEXTAREA)$/.test(el.tagName)) { const s = textOf(el).trim(); if (s) return s; }
    return (el.getAttribute("title") || "").trim();
  };

  if (!(document.documentElement.getAttribute("lang") || "").trim()) out.push("html has no lang");
  const h1s = [...document.querySelectorAll("h1")].filter(shown);
  if (h1s.length !== 1) out.push(h1s.length + " visible h1 headings, want 1");

  // Every field and control has a name a screen reader can say. A
  // placeholder is not a label (docs/type-and-layout.md).
  for (const el of document.querySelectorAll('input:not([type=hidden]), select, textarea')) {
    if (shown(el) && !name(el)) out.push("field without a label: " + desc(el));
  }
  for (const el of document.querySelectorAll('button, a[href], summary, [role=button], [role=link]')) {
    if (shown(el) && !name(el)) out.push("control without a name: " + desc(el));
  }
  for (const el of document.querySelectorAll("img")) {
    if (shown(el) && !el.hasAttribute("alt")) out.push("image without alt: " + desc(el));
  }

  // References point at something; ids are unique; no positive tabindex.
  const seen = new Map();
  for (const el of document.querySelectorAll("[id]")) seen.set(el.id, (seen.get(el.id) || 0) + 1);
  for (const [id, n] of seen) if (n > 1) out.push("id used " + n + " times: " + id);
  for (const attr of ["aria-labelledby", "aria-describedby", "aria-controls", "for"]) {
    for (const el of document.querySelectorAll("[" + attr + "]")) {
      for (const id of ids(el.getAttribute(attr))) if (!document.getElementById(id)) out.push(attr + " points at a missing id " + id + ": " + desc(el));
    }
  }
  for (const el of document.querySelectorAll("[tabindex]")) {
    if (parseInt(el.getAttribute("tabindex"), 10) > 0) out.push("positive tabindex: " + desc(el));
  }

  // WCAG 2.2 target size (minimum): 24 by 24 CSS pixels. Links inside a
  // sentence are exempt.
  for (const el of document.querySelectorAll('button, a[href], select, summary, input[type=checkbox], input[type=radio], input[type=submit], input[type=button]')) {
    if (!shown(el)) continue;
    if (el.tagName === "A" && getComputedStyle(el).display === "inline") continue;
    let r = el.getBoundingClientRect();
    // A checkbox or radio counts with its label.
    if ((el.type === "checkbox" || el.type === "radio") && el.labels && el.labels.length) r = el.labels[0].getBoundingClientRect();
    if (r.width < 24 || r.height < 24) out.push("target smaller than 24px (" + Math.round(r.width) + "x" + Math.round(r.height) + "): " + desc(el));
  }
  return out;
})()`

// a11yReflow finds what makes the page scroll sideways at the current
// width (WCAG 1.4.10: no horizontal scrolling at 320 CSS pixels).
const a11yReflow = `(() => {
  const w = document.documentElement.clientWidth;
  if (document.documentElement.scrollWidth <= w + 1) return "";
  let worst = null, right = w;
  for (const el of document.body.querySelectorAll("*")) {
    const r = el.getBoundingClientRect();
    if (r.right > right + 1 && r.width > 0 && getComputedStyle(el).position !== "fixed") { right = r.right; worst = el; }
  }
  const d = worst ? worst.tagName.toLowerCase() + (worst.id ? "#" + worst.id : "") + (typeof worst.className === "string" && worst.className.trim() ? "." + worst.className.trim().split(/\s+/).join(".") : "") : "?";
  return "page is " + document.documentElement.scrollWidth + "px wide at " + w + "px; widest: " + d + " reaching " + Math.round(right) + "px";
})()`

// TestFirstSaleAccessibility runs the automated checks over every page from
// signing up to the first receipt, on a phone, and checks that each page
// reflows at 320px (the width of 1280px at 400% zoom). Issue 412.
func TestFirstSaleAccessibility(t *testing.T) {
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
	pool := isolatedPool(t, ctx, dbURL, "e2e_first_sale_a11y")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	sessions := seedScreenshotData(t, ctx, pool)
	var orderID int
	if err := pool.QueryRow(ctx, `SELECT o.id FROM orders o JOIN workspace_members m ON m.workspace_id = o.workspace_id
		JOIN users u ON u.id = m.user_id WHERE u.email = 'owner@corner-shop.example' ORDER BY o.id LIMIT 1`).Scan(&orderID); err != nil {
		t.Fatal(err)
	}

	templates := loadTemplates(t)
	t.Chdir("../..")
	srv := httptest.NewUnstartedServer(secureHandler(buildRoutes(render.NewRenderer(templates, false), pool), true))
	srv.Listener.Close()
	srv.Listener = ln
	srv.Start()
	defer srv.Close()

	opts := append(chromedp.DefaultExecAllocatorOptions[:], chromedp.ExecPath(chrome))
	allocCtx, cancelAlloc := chromedp.NewExecAllocator(ctx, opts...)
	defer cancelAlloc()

	pages := []struct {
		name, as, path string
		// submit, when set, sends this form empty first, to check the
		// page that explains what to fix.
		submit string
	}{
		{name: "sign up (home)", path: "/"},
		{name: "check your email", path: "/auth/check-email?email=new-owner%40example.test"},
		{name: "set up the business", as: "fresh", path: "/onboarding"},
		{name: "set up the business, with errors", as: "fresh", path: "/onboarding", submit: `form[action="/onboarding"]`},
		{name: "empty dashboard", as: "empty", path: "/dashboard"},
		{name: "first product", as: "empty", path: "/addproduct?next=order"},
		{name: "first product, with errors", as: "empty", path: "/addproduct?next=order", submit: `form[action="/addproduct?next=order"]`},
		{name: "new sale, no products", as: "empty", path: "/addorder"},
		{name: "new sale", as: "owner", path: "/addorder"},
		{name: "receipt", as: "owner", path: fmt.Sprintf("/orders/%d/receipt", orderID)},
	}
	for _, p := range pages {
		t.Run(p.name, func(t *testing.T) {
			bctx, cancel := chromedp.NewContext(allocCtx)
			defer cancel()
			bctx, cancelT := context.WithTimeout(bctx, 45*time.Second)
			defer cancelT()
			actions := []chromedp.Action{chromedp.EmulateViewport(390, 844, chromedp.EmulateMobile)}
			if p.as != "" {
				actions = append(actions, network.SetCookie("aumkeeper_session", sessions[p.as]).WithDomain("127.0.0.1").WithPath("/").WithHTTPOnly(true))
			}
			actions = append(actions, chromedp.Navigate(base+p.path), chromedp.WaitReady("body", chromedp.ByQuery))
			if p.submit != "" {
				// Submit without the browser's own checks, as a screen
				// reader user pressing Enter in an empty form would reach
				// the server's explanation.
				actions = append(actions,
					chromedp.Evaluate(`(() => { const f = document.querySelector('`+p.submit+`'); f.noValidate = true; HTMLFormElement.prototype.submit.call(f); })()`, nil),
					chromedp.Sleep(500*time.Millisecond),
					chromedp.WaitReady("body", chromedp.ByQuery))
			}
			var faults []string
			var errorShown bool
			actions = append(actions,
				chromedp.Sleep(200*time.Millisecond),
				chromedp.Evaluate(a11yAudit, &faults),
				chromedp.Evaluate(`!!document.querySelector('[role=alert]:not(:empty), [aria-invalid="true"]')`, &errorShown))
			if err := chromedp.Run(bctx, actions...); err != nil {
				t.Fatal(err)
			}
			if p.submit != "" && !errorShown {
				t.Errorf("sending the form empty showed no error a screen reader would hear (role=alert or aria-invalid)")
			}
			var reflow string
			if err := chromedp.Run(bctx, chromedp.EmulateViewport(320, 640, chromedp.EmulateMobile), chromedp.Sleep(200*time.Millisecond),
				chromedp.Evaluate(a11yReflow, &reflow)); err != nil {
				t.Fatal(err)
			}
			if reflow != "" {
				faults = append(faults, "reflow at 320px: "+reflow)
			}
			if len(faults) > 0 {
				t.Errorf("%s (%s): %d accessibility faults:\n  %s", p.name, p.path, len(faults), strings.Join(faults, "\n  "))
			}
		})
	}
}
