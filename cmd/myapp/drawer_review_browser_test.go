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

// TestDrawerReviewComesFirstInBrowser (#1461): on a phone, the count under
// review is on the screen with its confirm button, has the focus and says
// the drawer is still open. It used to be below the fold under "Open".
func TestDrawerReviewComesFirstInBrowser(t *testing.T) {
	dbURL, chrome := needBrowser(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	base := "http://" + ln.Addr().String()
	t.Setenv("BASE_URL", base)
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_drawer_review")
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
	// press fills the form that holds the button and submits it.
	press := func(value, field, amount string) chromedp.Action {
		return chromedp.Evaluate(`(() => {
		  const b = document.querySelector("button[name=action][value='`+value+`']");
		  b.form.elements["`+field+`"].value = "`+amount+`";
		  for (const i of b.form.querySelectorAll("input[required]")) if (!i.value) i.value = "0";
		  b.click();
		  return true;
		})()`, nil)
	}
	do("open the drawer",
		chromedp.EmulateViewport(390, 844, chromedp.EmulateMobile),
		network.SetCookie("aumkeeper_session", sessions["empty"]).WithDomain("127.0.0.1").WithPath("/").WithHTTPOnly(true),
		chromedp.Navigate(base+"/cash-drawer"),
		chromedp.WaitVisible(`button[value="open"]`, chromedp.ByQuery),
		press("open", "amount", "100"),
		chromedp.WaitVisible(`button[value="review"]`, chromedp.ByQuery),
	)
	var got struct {
		Bottom, Height float64
		Focus, Text    string
	}
	do("review a short count",
		press("review", "counted-cash", "96.31"),
		chromedp.WaitVisible(`button[value="close"]`, chromedp.ByQuery),
		chromedp.Sleep(300*time.Millisecond),
		chromedp.Evaluate(`(() => {
		  const b = document.querySelector("button[value=close]");
		  return { Bottom: b.getBoundingClientRect().bottom, Height: innerHeight, Focus: document.activeElement.id,
		    Text: b.closest("section").querySelector("h2 ~ p").textContent };
		})()`, &got),
	)
	// 56px of tab bar covers the bottom of the screen.
	if got.Bottom > got.Height-56 {
		t.Errorf("Confirm and close drawer ends at %.0f, off a %.0f px screen", got.Bottom, got.Height)
	}
	if got.Focus != "closeout-review" {
		t.Errorf("focus is on %q, want the review", got.Focus)
	}
	if got.Text != "The drawer is still open. Check the counts, then confirm to close it." {
		t.Errorf("the review starts with %q", got.Text)
	}
}
