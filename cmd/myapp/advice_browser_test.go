package main

import (
	"context"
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
)

// TestOwnerAdviceInBrowser opens the owner's recommendations and brief on a
// phone (#1467): the seeded problem is named with its figure, the reasons
// open, nothing runs off the screen, and the dashboard links to both.
func TestOwnerAdviceInBrowser(t *testing.T) {
	dbURL, chrome := needBrowser(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	base := "http://" + ln.Addr().String()
	t.Setenv("BASE_URL", base)
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_owner_advice")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	sessions := seedScreenshotData(t, ctx, pool)
	// 40 sold a week ago at $1.00 that cost $1.50 each: $20.00 lost. The
	// long name checks wrapping.
	if _, err := pool.Exec(ctx, `
		WITH w AS (SELECT id FROM workspaces WHERE name = 'Corner Shop'),
		p AS (INSERT INTO products (workspace_id, sku, name, price, cost, stock_quantity, created_at)
			SELECT id, 'LOSS', 'Sparkling Water With Natural Lemon, 12 Ounce', 1, 1.5, 200, NOW() - interval '90 days' FROM w RETURNING id, workspace_id),
		o AS (INSERT INTO orders (workspace_id, number, customer_id, order_date, status, subtotal, total, created_at)
			SELECT w.id, 99001, (SELECT id FROM customers WHERE workspace_id = w.id ORDER BY id LIMIT 1), CURRENT_DATE - 7, 'fulfilled', 40, 40, NOW() - interval '7 days' FROM w RETURNING id)
		INSERT INTO order_items (order_id, product_id, sku, name, quantity, unit_price, line_total, unit_cost_snapshot)
		SELECT o.id, p.id, 'LOSS', 'x', 40, 1, 40, 1.5 FROM o, p`); err != nil {
		t.Fatal(err)
	}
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
	bctx, cancelT := context.WithTimeout(bctx, 90*time.Second)
	defer cancelT()

	shot := func(name string) {
		dir := os.Getenv("ADVICE_SHOT_DIR")
		if dir == "" {
			return
		}
		for _, mode := range []string{"light", "dark"} {
			var png []byte
			if err := chromedp.Run(bctx,
				emulation.SetEmulatedMedia().WithFeatures([]*emulation.MediaFeature{{Name: "prefers-color-scheme", Value: mode}}),
				chromedp.Sleep(200*time.Millisecond), chromedp.FullScreenshot(&png, 100)); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, name+"-"+mode+".png"), png, 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	open := func(path string, width int64) (text string, over int) {
		t.Helper()
		if err := chromedp.Run(bctx,
			chromedp.EmulateViewport(width, 844),
			network.SetCookie("aumkeeper_session", sessions["owner"]).WithDomain("127.0.0.1").WithPath("/").WithHTTPOnly(true),
			chromedp.Navigate(base+path),
			chromedp.WaitVisible("main h1", chromedp.ByQuery),
			chromedp.Text("main", &text, chromedp.ByQuery),
			chromedp.Evaluate(`document.documentElement.scrollWidth - document.documentElement.clientWidth`, &over),
		); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		return text, over
	}

	for _, width := range []int64{320, 390, 1280} {
		for _, path := range []string{"/advice", "/brief", "/brief?span=week", "/brief?span=month"} {
			if _, over := open(path, width); over > 0 {
				t.Errorf("%s at %d px runs %d px off the screen", path, width, over)
			}
		}
	}
	text, _ := open("/advice", 390)
	for _, want := range []string{"Sparkling Water With Natural Lemon, 12 Ounce is selling for less than it costs you", "Do this now", "Estimate: about $20.00 every four weeks"} {
		if !strings.Contains(text, want) {
			t.Errorf("/advice doesn't say %q:\n%s", want, text)
		}
	}
	item := `li[id^="sold-below-cost-"]`
	shot("advice-closed")
	var why string
	if err := chromedp.Run(bctx,
		// Centred, as a person scrolls it: the tab bar covers the bottom edge.
		chromedp.Evaluate(`document.querySelector('`+item+` summary').scrollIntoView({block: "center"})`, nil),
		chromedp.Click(item+" summary", chromedp.ByQuery),
		chromedp.WaitVisible(item+" dl", chromedp.ByQuery),
		chromedp.Text(item+" details", &why, chromedp.ByQuery)); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"$1.00 a unit", "$1.50", "What this can't tell you"} {
		if !strings.Contains(why, want) {
			t.Errorf("the reasons don't say %q: %s", want, why)
		}
	}
	shot("advice")
	// Answer it: it leaves the list, and the answer is shown with no result yet.
	if err := chromedp.Run(bctx,
		chromedp.Evaluate(`document.querySelector('`+item+` button[value=approved]').scrollIntoView({block: "center"})`, nil),
		chromedp.Click(item+" button[value=approved]", chromedp.ByQuery),
		chromedp.WaitVisible("#decided", chromedp.ByQuery),
		chromedp.Text("main", &text, chromedp.ByQuery)); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Recorded. Nothing was changed for you", "You approved this on", "Too early to say"} {
		if !strings.Contains(text, want) {
			t.Errorf("after answering, the page doesn't say %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "Do this now") {
		t.Errorf("an answered recommendation is still listed:\n%s", text)
	}
	shot("answered")
	if text, _ = open("/brief?span=week", 390); !strings.Contains(text, "it needs a whole earlier period with sales") || !strings.Contains(text, "For tomorrow") {
		t.Errorf("/brief: %s", text)
	}
	shot("brief-week")
	open("/brief", 390)
	shot("brief-day")
	var links int
	open("/dashboard", 390)
	if err := chromedp.Run(bctx, chromedp.Evaluate(`document.querySelectorAll('main a[href="/advice"], main a[href="/brief"]').length`, &links)); err != nil || links != 2 {
		t.Errorf("dashboard links: %d, %v", links, err)
	}
	shot("dashboard")
}
