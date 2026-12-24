package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"aumkeeper/db"
	"aumkeeper/internal/render"

	"github.com/chromedp/cdproto/input"
	cdpruntime "github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"
)

// TestStorefrontCartInBrowser is the keyboard and narrow-screen check for
// issue 522, in a real browser at 390x844. A shopper uses the keyboard
// alone (Tab, Enter, typing digits; no mouse): searches the store, sets a
// quantity, adds to the cart, sees the saved count and subtotal, searches
// again and goes Back (the search text and the saved cart are still shown),
// opens the cart, changes a quantity and removes the line. The store and
// cart pages must not scroll sideways, and every control used needs an
// accessible name and, per docs/type-and-layout.md ("Every tap target is at
// least 44x44px"), a smaller touch dimension of at least 44 CSS px.
// Space on a button is native browser behaviour and is not driven here:
// chromedp has no Space key constant.
func TestStorefrontCartInBrowser(t *testing.T) {
	dbURL, chrome := needBrowser(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	base := "http://" + ln.Addr().String()
	t.Setenv("BASE_URL", base)
	t.Setenv("STOREFRONT_BASE_DOMAIN", "")
	t.Setenv("STOREFRONT_ORDERS_ENABLED", "true")
	t.Setenv("CHECKOUT_SIGNING_KEY", strings.Repeat("k", 32))

	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_storefront_cart")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	seedScreenshotData(t, ctx, pool) // Corner Shop: coffee, bagel and honey published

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
	// run gives every step its own short deadline, so a hang names its step.
	run := func(d time.Duration, actions ...chromedp.Action) error {
		c, cancelStep := context.WithTimeout(bctx, d)
		defer cancelStep()
		return chromedp.Run(c, actions...)
	}
	// state describes the page, for the Back diagnostics.
	state := func() string {
		var st string
		if err := run(15*time.Second, chromedp.Evaluate(`[location.href, document.title, "history=" + history.length, document.readyState,
			"search box=" + JSON.stringify(document.getElementById("shop-q") ? document.getElementById("shop-q").value : null)].join(" | ")`, &st)); err != nil {
			return "unreadable: " + err.Error()
		}
		return st
	}
	started := time.Now()
	step := func(name string, actions ...chromedp.Action) {
		t.Helper()
		if err := run(15*time.Second, actions...); err != nil {
			var where string
			_ = run(15*time.Second, chromedp.Evaluate(`location.pathname + location.search + " focus=" + (document.activeElement ? document.activeElement.tagName + "#" + document.activeElement.id : "")`, &where))
			t.Fatalf("%s: %v (at %s; js errors %q)", name, err, where, jsErrs)
		}
		t.Logf("%-34s done at %s", name, time.Since(started).Round(time.Millisecond))
	}
	text := func(sel string) string {
		t.Helper()
		var s string
		step("read "+sel, chromedp.Evaluate(`(document.querySelector(`+strconv.Quote(sel)+`) || {textContent: ""}).textContent.trim()`, &s))
		return s
	}
	wait := func(name, js string) {
		t.Helper()
		// Evaluate again on each try rather than using chromedp.Poll: a page
		// restored by Back keeps its old script context, and a poll bound
		// to it never sees the restored page.
		var err error
		for end := time.Now().Add(15 * time.Second); time.Now().Before(end); time.Sleep(100 * time.Millisecond) {
			var ok bool
			if err = run(5*time.Second, chromedp.Evaluate("!!("+js+")", &ok)); err == nil && ok {
				return
			}
		}
		if err == nil {
			err = errors.New("the condition never became true")
		}
		t.Fatalf("%s: %v (page: %s; js errors %q)", name, err, state(), jsErrs)
	}
	// tabTo presses Tab until the element is focused, as a keyboard user
	// would, then checks the focused control's accessible name and size.
	tabTo := func(what, js string) {
		t.Helper()
		for n := 0; n < 40; n++ {
			var on bool
			if err := run(15*time.Second, chromedp.Evaluate("!!("+js+")", &on)); err != nil {
				t.Fatal(err)
			}
			if on {
				var c struct {
					Name string  `json:"name"`
					Min  float64 `json:"min"`
				}
				if err := run(15*time.Second, chromedp.Evaluate(`(function () {
					var e = document.activeElement, r = e.getBoundingClientRect();
					var name = e.getAttribute("aria-label") || "";
					if (!name && e.labels && e.labels.length) name = e.labels[0].textContent;
					if (!name) name = e.textContent;
					return { name: name.trim(), min: Math.min(r.width, r.height) };
				})()`, &c)); err != nil {
					t.Fatal(err)
				}
				if c.Name == "" || c.Min < 43.9 {
					t.Errorf("%s: accessible name %q, smaller dimension %.1fpx (want a name and at least 44px)", what, c.Name, c.Min)
				}
				return
			}
			if err := run(15*time.Second, chromedp.KeyEvent(kb.Tab)); err != nil {
				t.Fatal(err)
			}
		}
		t.Fatalf("Tab never reached %s", what)
	}
	noSideScroll := func(page string) {
		t.Helper()
		var w struct{ Scroll, Inner int }
		step(page+": width", chromedp.Evaluate(`({scroll: document.documentElement.scrollWidth, inner: window.innerWidth})`, &w))
		if w.Scroll > w.Inner {
			t.Errorf("%s scrolls sideways at 390px: scrollWidth %d > innerWidth %d", page, w.Scroll, w.Inner)
		}
	}
	store := base + "/shop/corner-shop"
	focusedIs := func(id string) string { return `document.activeElement && document.activeElement.id === "` + id + `"` }
	search := func(q string) {
		t.Helper()
		tabTo("the search box", focusedIs("shop-q"))
		step("type "+q, chromedp.Evaluate(`document.activeElement.select()`, nil), chromedp.KeyEvent(q), chromedp.KeyEvent(kb.Enter))
		wait("results for "+q, `location.search.indexOf("q=`+q+`") >= 0 && document.readyState === "complete"`)
	}

	step("open the store at phone size",
		chromedp.EmulateViewport(390, 844, chromedp.EmulateMobile),
		chromedp.Navigate(store),
		chromedp.WaitVisible(`#shop-q`, chromedp.ByQuery),
	)
	noSideScroll("store page")

	search("coffee")
	// The tile starts with a single Add button; Enter adds one, then the
	// keyboard sets the exact number by typing.
	tabTo("Add one Cold brew coffee", `document.activeElement && document.activeElement.getAttribute("aria-label") === "Add one Cold brew coffee"`)
	step("Enter on Add", chromedp.KeyEvent(kb.Enter))
	step("Space on +", chromedp.KeyEvent(" "))
	wait("two in the box", `document.querySelector("input[name^=qty_]").value === "2"`)
	step("back to the box", chromedp.KeyEvent(kb.Tab, chromedp.KeyModifiers(input.ModifierShift)))
	tabTo("the quantity box", `document.activeElement && document.activeElement.name && document.activeElement.name.indexOf("qty_") === 0`)
	// Clearing the box to type a new number keeps it in place (#1362).
	step("clear the box", chromedp.Evaluate(`document.activeElement.select()`, nil), chromedp.KeyEvent(kb.Backspace))
	wait("the cleared box still open for typing", `document.activeElement.name.indexOf("qty_") === 0 && document.activeElement.value === "" && document.activeElement.offsetParent !== null`)
	step("leave it blank", chromedp.Evaluate(`document.activeElement.blur()`, nil))
	wait("a blank box back at zero", `document.querySelector("input[name^=qty_]").value === "0" && document.querySelector(".commerce-stepper").classList.contains("is-empty")`)
	step("add one again", chromedp.Click(`.commerce-stepper button:last-child`, chromedp.ByQuery),
		chromedp.Focus(`input[name^=qty_]`, chromedp.ByQuery))
	step("type 3", chromedp.Evaluate(`document.activeElement.select()`, nil), chromedp.KeyEvent(kb.Backspace), chromedp.KeyEvent("3"))
	wait("the pending total", `document.getElementById("add-to-cart").textContent.indexOf("Add 3 to cart") === 0`)
	tabTo("Add to cart", focusedIs("add-to-cart"))
	step("Enter on Add to cart", chromedp.KeyEvent(kb.Enter))
	wait("the cart page", `location.pathname === "/shop/corner-shop/cart" && document.querySelector(".commerce-total dd") !== null`)
	if got := text(`.commerce-total dd`); got != "$13.50" {
		t.Fatalf("cart subtotal after adding 3 coffees: %q, want $13.50", got)
	}
	noSideScroll("cart page")

	// Back to the shop by keyboard: the header shows the saved cart.
	tabTo("Back to shop", `document.activeElement && document.activeElement.textContent.trim() === "Back to shop"`)
	step("Enter on Back to shop", chromedp.KeyEvent(kb.Enter))
	wait("the store page", `location.pathname === "/shop/corner-shop" && document.getElementById("shop-q") !== null`)
	if got := text(`.commerce-cart-link`); !strings.Contains(got, "3 items") || !strings.Contains(got, "$13.50") {
		t.Fatalf("header cart link %q, want 3 items and $13.50", got)
	}
	search("honey")
	search("bagel")
	beforeBack := state()
	t.Logf("before Back: %s", beforeBack)
	step("browser Back", chromedp.Evaluate(`history.back()`, nil))
	wait("the honey search again (before Back: "+beforeBack+")", `location.search.indexOf("q=honey") >= 0 && document.getElementById("shop-q") !== null`)
	t.Logf("after Back: %s", state())
	var kept string
	step("read the search box", chromedp.Evaluate(`document.getElementById("shop-q").value`, &kept))
	if kept != "honey" {
		t.Errorf("after Back the search box shows %q, want honey", kept)
	}
	if got := text(`.commerce-cart-link`); !strings.Contains(got, "3 items") || !strings.Contains(got, "$13.50") {
		t.Errorf("after Back the header cart link is %q, want the saved cart", got)
	}

	// Open the cart with the keyboard, change the quantity, remove the line.
	tabTo("the cart link", `document.activeElement && document.activeElement.classList.contains("commerce-cart-link")`)
	step("Enter on Cart", chromedp.KeyEvent(kb.Enter))
	wait("the cart", `location.pathname === "/shop/corner-shop/cart" && document.querySelector(".commerce-total dd") !== null`)
	tabTo("the cart quantity box", `document.activeElement && document.activeElement.name && document.activeElement.name.indexOf("qty_") === 0`)
	// Safari before 16 has no requestSubmit; the change is still saved (#1362).
	step("type 2 without requestSubmit", chromedp.Evaluate(`HTMLFormElement.prototype.requestSubmit = undefined; document.activeElement.select()`, nil),
		chromedp.KeyEvent("2"), chromedp.Evaluate(`document.activeElement.blur()`, nil))
	wait("the saved quantity without requestSubmit", `document.querySelector(".commerce-total dd") !== null && document.querySelector(".commerce-total dd").textContent === "$9.00"`)
	tabTo("the cart quantity box again", `document.activeElement && document.activeElement.name && document.activeElement.name.indexOf("qty_") === 0`)
	step("type 1 and Enter", chromedp.Evaluate(`document.activeElement.select()`, nil), chromedp.KeyEvent("1"), chromedp.KeyEvent(kb.Enter))
	wait("the saved quantity", `document.querySelector(".commerce-total dd") !== null && document.querySelector(".commerce-total dd").textContent === "$4.50"`)
	tabTo("Remove", `document.activeElement && document.activeElement.textContent.trim() === "Remove"`)
	step("Enter on Remove", chromedp.KeyEvent(kb.Enter))
	wait("the empty cart", `document.body.textContent.indexOf("Your cart is empty") >= 0`)

	// Add only picks a quantity. Going straight to Cart keeps what was
	// picked (#1457); with nothing picked, Cart leaves the cart as it is.
	storePage := `location.pathname === "/shop/corner-shop" && document.querySelector("a.commerce-cart-link") !== null && document.querySelector(".commerce-stepper button, .commerce-quantity button") !== null`
	step("the store again", chromedp.Navigate(base+"/shop/corner-shop"))
	wait("the store page", storePage)
	step("tap Add, then Cart", chromedp.Evaluate(`[...document.querySelectorAll(".commerce-quantity button")].find((b) => /^Add/.test(b.textContent.trim()) && b.checkVisibility()).click(); document.querySelector("a.commerce-cart-link").click()`, nil))
	wait("the picked item in the cart", `location.pathname === "/shop/corner-shop/cart" && document.querySelector(".commerce-total dd") !== null`)
	total := text(".commerce-total dd")
	step("the store with a saved cart", chromedp.Navigate(base+"/shop/corner-shop"))
	wait("the store page", storePage)
	step("tap Cart only", chromedp.Evaluate(`document.querySelector("a.commerce-cart-link").click()`, nil))
	wait("the same cart", `location.pathname === "/shop/corner-shop/cart" && document.querySelector(".commerce-total dd") !== null`)
	if got := text(".commerce-total dd"); got != total || total == "" {
		t.Errorf("Cart with nothing picked changed the total from %q to %q", total, got)
	}

	// Back from the cart, the browser fills the quantity in again. It is in
	// the cart already, so adding something else must not send it twice.
	var first, second string
	pick := `[...document.querySelectorAll(".commerce-quantity button")].filter((b) => b.checkVisibility() && b.textContent.trim() !== "−")`
	step("empty the cart", chromedp.Evaluate(`[...document.querySelectorAll("button")].find((b) => b.textContent.trim() === "Remove").click()`, nil))
	wait("the empty cart again", `document.body.textContent.indexOf("Your cart is empty") >= 0`)
	step("the store once more", chromedp.Navigate(base+"/shop/corner-shop"))
	wait("the store page", storePage)
	step("Add the first item, then Cart", chromedp.Evaluate(pick+`[0].click(); document.querySelector("a.commerce-cart-link").click()`, nil))
	wait("one item in the cart", `location.pathname === "/shop/corner-shop/cart" && document.querySelectorAll("input[name^=qty_]").length === 1`)
	quantities := `[...document.querySelectorAll("input[name^=qty_]")].map((i) => i.value).join(" ")`
	step("read the cart", chromedp.Evaluate(quantities, &first))
	step("Back", chromedp.Evaluate(`history.back()`, nil))
	wait("the store page after Back", storePage)
	step("settle", chromedp.Sleep(400*time.Millisecond))
	step("Add the second item, then Cart", chromedp.Evaluate(pick+`[1].click(); document.querySelector("a.commerce-cart-link").click()`, nil))
	wait("two items in the cart", `location.pathname === "/shop/corner-shop/cart" && document.querySelectorAll("input[name^=qty_]").length === 2`)
	step("read the cart", chromedp.Evaluate(quantities, &second))
	if first != "1" || second != "1 1" {
		t.Errorf("quantities %q, then after Back and another item %q; want 1, then 1 1", first, second)
	}

	// The store refuses one item: nothing went into the cart, so Back still
	// has everything the shopper picked.
	empty := func() {
		t.Helper()
		step("open the cart", chromedp.Navigate(base+"/shop/corner-shop/cart"))
		for range 5 {
			var left int
			step("count the lines", chromedp.Evaluate(`document.querySelectorAll("input[name^=qty_]").length`, &left))
			if left == 0 {
				break
			}
			step("remove a line", chromedp.Evaluate(`[...document.querySelectorAll("button")].find((b) => b.textContent.trim() === "Remove").click()`, nil))
			wait("one line fewer", fmt.Sprintf(`document.readyState === "complete" && document.querySelectorAll("input[name^=qty_]").length < %d`, left))
		}
		step("the store", chromedp.Navigate(base+"/shop/corner-shop"))
		wait("the store page", storePage)
	}
	empty()
	var soldOut int
	step("pick two items", chromedp.Evaluate(pick+`.slice(0, 2).forEach((b) => b.click()); Number([...document.querySelectorAll("input[name^=qty_]")].filter((i) => i.value === "1")[1].name.slice(4))`, &soldOut))
	var had int
	if err := pool.QueryRow(ctx, `WITH was AS (SELECT stock_quantity FROM products WHERE id = $1)
		UPDATE products SET stock_quantity = 0 WHERE id = $1 RETURNING (SELECT stock_quantity FROM was)`, soldOut).Scan(&had); err != nil {
		t.Fatal(err)
	}
	step("tap Cart", chromedp.Evaluate(`document.querySelector("a.commerce-cart-link").click()`, nil))
	wait("the refusal", `/sold out|not enough/i.test(document.body.textContent) && !document.querySelector("a.commerce-cart-link")`)
	step("Back", chromedp.Evaluate(`history.back()`, nil))
	wait("the store page after a refusal", storePage)
	step("settle", chromedp.Sleep(400*time.Millisecond))
	var kept2 string
	step("read the picks", chromedp.Evaluate(`[...document.querySelectorAll("input[name^=qty_]")].filter((i) => i.value !== "0").map((i) => i.value).join(" ")`, &kept2))
	if kept2 != "1 1" {
		t.Errorf("after a refusal and Back the picks are %q, want 1 1", kept2)
	}
	if _, err := pool.Exec(ctx, `UPDATE products SET stock_quantity = $2 WHERE id = $1`, soldOut, had); err != nil {
		t.Fatal(err)
	}

	// Two quick taps on Cart send the pick once.
	empty()
	var sends int
	step("tap Cart twice", chromedp.Evaluate(pick+`[0].click();
		window.sends = 0;
		addEventListener("submit", (e) => { if (!e.defaultPrevented) window.sends++; });
		document.querySelector("a.commerce-cart-link").click();
		document.querySelector("a.commerce-cart-link").click();
		window.sends`, &sends))
	wait("the cart after two taps", `location.pathname === "/shop/corner-shop/cart" && document.querySelectorAll("input[name^=qty_]").length === 1`)
	step("read the cart", chromedp.Evaluate(quantities, &first))
	if sends != 1 || first != "1" {
		t.Errorf("two taps on Cart sent the pick %d times and left %q in the cart, want once and 1", sends, first)
	}
	if len(jsErrs) > 0 {
		t.Errorf("script errors: %q", jsErrs)
	}
}
