package main

import (
	"context"
	"fmt"
	"net"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"aumkeeper/db"
	"aumkeeper/internal/render"

	"github.com/chromedp/cdproto/accessibility"
	cdpruntime "github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"
)

// TestKeyboardOnlySignupToFirstSale is the keyboard and screen reader run
// of issue 412 (Golden Path Phase 3, #776). A new owner goes from the sign-up
// form on the home page to the receipt of their first sale using only the
// keys a keyboard or screen reader user has: Tab, Enter, Space, the arrow
// keys and typing. Nothing is clicked, focused or filled in by script; the
// one exception is opening the emailed sign-in link, which arrives outside
// the page.
//
// At every focus stop it reads the focused node from Chrome's accessibility
// tree, the same tree a screen reader reads, and fails if the stop has no
// role or no name, since a screen reader would announce it as an unlabelled
// control. Real screen readers on real devices (VoiceOver, TalkBack, NVDA)
// are still checked by hand and recorded on issue 412.
func TestKeyboardOnlySignupToFirstSale(t *testing.T) {
	dbURL, chrome := needBrowser(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	base := "http://" + ln.Addr().String()
	t.Setenv("BASE_URL", base)

	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_keyboard_signup")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	mailer := &lockedMailer{}
	templates := loadTemplates(t)
	t.Chdir("../..")
	srv := httptest.NewUnstartedServer(secureHandler(buildRoutesWithMailer(render.NewRenderer(templates, false), pool, mailer), true))
	srv.Listener.Close()
	srv.Listener = ln
	srv.Start()
	defer srv.Close()

	allocCtx, cancelAlloc := chromeAllocator(ctx, chrome)
	defer cancelAlloc()
	bctx, cancel := newChrome(t, allocCtx)
	defer cancel()
	bctx, cancelT := context.WithTimeout(bctx, 3*time.Minute)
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
	if err := chromedp.Run(bctx, chromedp.EmulateViewport(1280, 900)); err != nil {
		t.Fatal(err)
	}

	run := func(what string, actions ...chromedp.Action) {
		t.Helper()
		if err := chromedp.Run(bctx, actions...); err != nil {
			var loc string
			_ = chromedp.Run(bctx, chromedp.Location(&loc))
			t.Fatalf("%s: %v (at %s, js errors %q)", what, err, loc, jsErrs)
		}
	}
	// waitPath waits for the address to reach a path that passes ok,
	// riding out the navigation itself.
	waitPath := func(what string, ok func(string) bool) {
		t.Helper()
		var path string
		for deadline := time.Now().Add(15 * time.Second); ; {
			err := chromedp.Run(bctx, chromedp.Evaluate(`location.pathname`, &path))
			if err == nil && ok(path) {
				run("load "+what, chromedp.WaitReady("body", chromedp.ByQuery))
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("never reached %s: at %q, %v (js errors %q)", what, path, err, jsErrs)
			}
			time.Sleep(100 * time.Millisecond)
		}
	}
	is := func(path string) func(string) bool { return func(p string) bool { return p == path } }

	// announced reads the focused node from the accessibility tree and
	// returns how a screen reader would announce it: role and name.
	announced := func() (role, name string) {
		t.Helper()
		var nodes []*accessibility.Node
		run("read the accessibility tree", chromedp.ActionFunc(func(ctx context.Context) error {
			var err error
			nodes, err = accessibility.GetFullAXTree().Do(ctx)
			return err
		}))
		for _, n := range nodes {
			if n.Ignored {
				continue
			}
			focused := false
			for _, p := range n.Properties {
				if p.Name == accessibility.PropertyNameFocused && p.Value != nil && string(p.Value.Value) == "true" {
					focused = true
				}
			}
			if !focused {
				continue
			}
			r := axString(n.Role)
			if r == "RootWebArea" || r == "WebArea" {
				continue
			}
			return r, axString(n.Name)
		}
		return "", ""
	}
	var stops, unnamed []string
	check := func(page string) {
		t.Helper()
		// Tab past the last control leaves the page for the browser's own
		// controls and focus sits on the body: that is the end of the tab
		// order, not an unlabelled control.
		var onBody bool
		run("check for the end of the page", chromedp.Evaluate(`!document.activeElement || document.activeElement === document.body`, &onBody))
		if onBody {
			stops = append(stops, page+": (end of page)")
			return
		}
		role, name := announced()
		stops = append(stops, fmt.Sprintf("%s: %s %q", page, role, name))
		if role == "" || strings.TrimSpace(name) == "" {
			var el string
			_ = chromedp.Run(bctx, chromedp.Evaluate(`(() => { const e = document.activeElement; return e ? e.outerHTML.slice(0, 160) : "none"; })()`, &el))
			unnamed = append(unnamed, fmt.Sprintf("%s: role %q name %q on %s", page, role, name, el))
		}
	}
	// tabTo presses Tab until the element matching js has focus, checking
	// what a screen reader announces at every stop on the way.
	tabTo := func(page, what, js string) {
		t.Helper()
		for n := 0; n < 80; n++ {
			var on bool
			run("check focus", chromedp.Evaluate(js, &on))
			if n > 0 {
				check(page)
			}
			if on {
				t.Logf("%s: %d Tab presses to %s", page, n, what)
				return
			}
			run("press Tab", chromedp.KeyEvent(kb.Tab))
		}
		t.Fatalf("%s: Tab never reached %s", page, what)
	}
	active := func(sel string) string {
		return fmt.Sprintf(`!!document.activeElement && document.activeElement.matches(%q)`, sel)
	}
	typeKeys := func(what, text string) { run(what, chromedp.KeyEvent(text)) }
	press := func(what, key string) { run(what, chromedp.KeyEvent(key)) }

	// 1. Home page: the sign-up form.
	run("open the home page", chromedp.Navigate(base+"/"), chromedp.WaitReady("body", chromedp.ByQuery))
	tabTo("home", "the email field", active(`#start input[name=email]`))
	typeKeys("type the email", "keyboard.owner@journey.test")
	press("Enter submits sign-up", kb.Enter)
	waitPath("check email", is("/auth/check-email"))

	msg, ok := mailer.last()
	if !ok {
		t.Fatal("no sign-in email was sent")
	}
	link := regexp.MustCompile(`https?://\S+/auth/verify\?token=\S+`).FindString(msg.Body)
	if link == "" {
		t.Fatalf("sign-in email has no verify link:\n%s", msg.Body)
	}
	run("open the emailed link", chromedp.Navigate(base+link[strings.Index(link, "/auth/verify"):]), chromedp.WaitReady("body", chromedp.ByQuery))

	// 2. Confirm the sign-in.
	tabTo("verify", "Continue", active(`form[action="/auth/verify"] button[type=submit]`))
	press("Enter on Continue", kb.Enter)
	waitPath("onboarding", is("/onboarding"))

	// 3. Set up the business. New owners see one question (#1204); this
	// journey takes the "add more details" link to the full form, which
	// must work from the keyboard too. The quick path has its own test.
	tabTo("onboarding", "add more details", active(`a[href="/onboarding?details=1"]`))
	press("Enter opens the full form", kb.Enter)
	run("full setup form", chromedp.WaitVisible(`#fullName`, chromedp.ByQuery))
	tabTo("onboarding", "your name", active(`#fullName`))
	typeKeys("type your name", "Kai Owner")
	tabTo("onboarding", "business name", active(`#businessName`))
	typeKeys("type the business name", "Keyboard Grocery")
	tabTo("onboarding", "kind of business", active(`input[name=industry]`))
	press("Space picks the kind of business", " ")
	tabTo("onboarding", "team size", active(`input[name=teamSize]`))
	press("Space picks the team size", " ")
	tabTo("onboarding", "state", active(`#state`))
	press("Arrow down picks a state", kb.ArrowDown)
	var industry, size, state string
	run("read the choices",
		chromedp.Evaluate(`(document.querySelector("input[name=industry]:checked") || {}).value || ""`, &industry),
		chromedp.Evaluate(`(document.querySelector("input[name=teamSize]:checked") || {}).value || ""`, &size),
		chromedp.Evaluate(`document.getElementById("state").value`, &state),
	)
	if industry == "" || size == "" || state == "" {
		t.Fatalf("keyboard choices on onboarding: industry %q, team size %q, state %q; want all set", industry, size, state)
	}
	tabTo("onboarding", "Start using AumKeeper", active(`form[action="/onboarding"] button[type=submit]`))
	press("Enter starts the workspace", kb.Enter)
	// The address and hours step (#936) can be skipped from the keyboard.
	waitPath("business setup", is("/setup/business"))
	tabTo("business setup", "Skip for now", active(`a[href="/dashboard?welcome=1"]`))
	press("Enter skips the address and hours", kb.Enter)
	waitPath("the dashboard", is("/dashboard"))

	// 4. Add the first product from the dashboard.
	run("first-sale card", chromedp.WaitVisible(`#first-sale`, chromedp.ByQuery))
	tabTo("dashboard", "Add your first product", active(`.first-sale a.btn.primary`))
	press("Enter on Add your first product", kb.Enter)
	waitPath("add product", is("/addproduct"))
	run("product form", chromedp.WaitVisible(`#name`, chromedp.ByQuery))
	tabTo("add product", "product name", active(`#name`))
	typeKeys("type the product name", "Keyboard coffee")
	tabTo("add product", "price", active(`#price`))
	typeKeys("type the price", "6.00")
	tabTo("add product", "cost", active(`#cost`))
	typeKeys("type the cost", "3.50")
	tabTo("add product", "opening stock", active(`#stockQuantity`))
	typeKeys("type the stock", "5")
	tabTo("add product", "Save and return to sale", active(`form button.btn-primary[type=submit]`))
	press("Enter saves the product", kb.Enter)
	waitPath("new sale", is("/addorder"))

	// 5. Sell it for cash.
	run("new product on the sale", chromedp.WaitVisible(`button.tile[data-just-added="true"]`, chromedp.ByQuery))
	var lines int
	run("count cart lines", chromedp.Evaluate(`document.querySelectorAll("#cart .line").length`, &lines))
	if lines == 0 {
		tabTo("new sale", "the new product", active(`button.tile[data-just-added="true"]`))
		press("Enter adds it to the sale", kb.Enter)
		run("one line in the cart", chromedp.Poll(`document.querySelectorAll("#cart .line").length === 1`, nil, chromedp.WithPollingTimeout(5*time.Second)))
	}
	tabTo("new sale", "Charge", active(`#charge`))
	press("Enter on Charge", kb.Enter)
	run("payment view", chromedp.Poll(`document.getElementById("ticket").dataset.view === "pay"`, nil, chromedp.WithPollingTimeout(5*time.Second)))
	tabTo("payment", "the exact cash amount", active(`#quick button`))
	press("Enter takes the exact cash", kb.Enter)
	run("Complete sale ready", chromedp.Poll(`document.getElementById("complete").getAttribute("aria-disabled") === "false"`, nil, chromedp.WithPollingTimeout(5*time.Second)))
	tabTo("payment", "Complete sale", active(`#complete`))
	press("Enter completes the sale", kb.Enter)
	waitPath("the receipt", func(p string) bool { return strings.HasSuffix(p, "/receipt") })
	var heading string
	run("receipt heading", chromedp.Text(`h1`, &heading, chromedp.ByQuery))
	if !strings.Contains(heading, "Sale complete") {
		t.Errorf("receipt heading %q, want Sale complete", heading)
	}

	var orders int
	var status string
	if err := pool.QueryRow(ctx, `SELECT count(*), COALESCE(max(status), '') FROM orders`).Scan(&orders, &status); err != nil {
		t.Fatal(err)
	}
	if orders != 1 || status != "fulfilled" {
		t.Errorf("after the keyboard sale: %d orders, status %q; want one fulfilled sale", orders, status)
	}
	if len(jsErrs) > 0 {
		t.Errorf("script errors on the way: %q", jsErrs)
	}
	t.Logf("focus stops, as announced (%d):\n  %s", len(stops), strings.Join(stops, "\n  "))
	if len(unnamed) > 0 {
		t.Errorf("%d focus stops a screen reader would announce without a role or name:\n  %s", len(unnamed), strings.Join(unnamed, "\n  "))
	}
}

// axString returns an accessibility value as plain text.
func axString(v *accessibility.Value) string {
	if v == nil {
		return ""
	}
	s := strings.TrimSpace(string(v.Value))
	return strings.Trim(s, `"`)
}
