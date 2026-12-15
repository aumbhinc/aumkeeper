package main

import (
	"context"
	"fmt"
	"net"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"aumkeeper/db"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"

	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/cdproto/network"
	cdpruntime "github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/chromedp"
)

// TestInlineReviewInBrowser checks issue 608 in a real browser: a money or
// stock decision is reviewed inside the page, nothing is sent until Confirm,
// Keep it backs out, and Confirm does what the review said.
func TestInlineReviewInBrowser(t *testing.T) {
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
	pool := isolatedPool(t, ctx, dbURL, "e2e_inline_review")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	sessions := seedScreenshotData(t, ctx, pool)
	// An open counter order: online pickups are declined in the pickup
	// queue, so the Orders page has no Cancel button for them (#760).
	var ws, product int
	if err := pool.QueryRow(ctx, `SELECT p.workspace_id, p.id FROM products p JOIN workspaces w ON w.id = p.workspace_id
		WHERE w.name = 'Corner Shop' AND p.stock_quantity > 0 ORDER BY p.id LIMIT 1`).Scan(&ws, &product); err != nil {
		t.Fatal(err)
	}
	counterOrder, err := repository.NewOrderRepository(repository.New(pool)).Create(ctx, domain.Order{WorkspaceID: ws, WalkIn: true,
		Status: domain.OrderStatusOpen, OrderDate: time.Now(), Items: []domain.OrderItem{{ProductID: product, Quantity: 1}}})
	if err != nil {
		t.Fatal(err)
	}
	orderID := counterOrder.ID
	status := func() string {
		t.Helper()
		var s string
		if err := pool.QueryRow(ctx, `SELECT status FROM orders WHERE id = $1`, orderID).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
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
	bctx, cancel := chromedp.NewContext(allocCtx)
	defer cancel()
	bctx, cancelT := context.WithTimeout(bctx, 60*time.Second)
	defer cancelT()
	var jsErrs []string
	chromedp.ListenTarget(bctx, func(ev any) {
		if e, ok := ev.(*cdpruntime.EventExceptionThrown); ok {
			jsErrs = append(jsErrs, e.ExceptionDetails.Text)
		}
	})

	section := fmt.Sprintf(`section.person[data-id="%d"]`, orderID)
	cancelBtn := section + ` form[data-review] button[type=submit]`
	review := section + ` form[data-review] .review`
	var reviewText string
	var reviewShown, buttonHidden bool
	if err := chromedp.Run(bctx,
		chromedp.EmulateViewport(390, 844, chromedp.EmulateMobile),
		network.SetCookie("aumkeeper_session", sessions["owner"]).WithDomain("127.0.0.1").WithPath("/").WithHTTPOnly(true),
		chromedp.Navigate(fmt.Sprintf("%s/orders?id=%d", base, orderID)),
		chromedp.WaitVisible(cancelBtn, chromedp.ByQuery),
		// Opening the order pane moves focus to its Close button 50 ms later
		// (orders.html). Wait for that, as a person would, or that timer
		// takes focus back from the review on a fast click.
		chromedp.Poll(`document.activeElement && document.activeElement.id === "pane-close"`, nil, chromedp.WithPollingTimeout(5*time.Second)),
		chromedp.Click(cancelBtn, chromedp.ByQuery),
		chromedp.WaitVisible(review, chromedp.ByQuery),
		chromedp.Text(review+" .review-text", &reviewText, chromedp.ByQuery),
		chromedp.Evaluate(`!!document.activeElement && document.activeElement.classList.contains("review-text")`, &reviewShown),
		chromedp.Evaluate(`getComputedStyle(document.querySelector('`+cancelBtn+`')).display === "none"`, &buttonHidden),
	); err != nil {
		t.Fatal(err)
	}
	if got := status(); got != "open" {
		t.Fatalf("after the first press the order is %q; nothing should be sent before Confirm", got)
	}
	// INLINE_REVIEW_SHOT_DIR=dir saves the open review in light and dark.
	if dir := os.Getenv("INLINE_REVIEW_SHOT_DIR"); dir != "" {
		for _, mode := range []string{"light", "dark"} {
			var png []byte
			if err := chromedp.Run(bctx,
				emulation.SetEmulatedMedia().WithFeatures([]*emulation.MediaFeature{{Name: "prefers-color-scheme", Value: mode}}),
				chromedp.ScrollIntoView(review, chromedp.ByQuery),
				chromedp.Sleep(300*time.Millisecond),
				chromedp.CaptureScreenshot(&png),
			); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "inline-review-"+mode+".png"), png, 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	if reviewText == "" || !reviewShown || !buttonHidden {
		var where string
		_ = chromedp.Run(bctx, chromedp.Evaluate(`(function(){var a=document.activeElement;return "hasFocus="+document.hasFocus()+" active="+(a?(a.tagName+"#"+a.id+"."+a.className+" "+(a.outerHTML||"").slice(0,120)):"none")})()`, &where))
		t.Fatalf("review text %q, focused %v (%s), original button hidden %v", reviewText, reviewShown, where, buttonHidden)
	}

	// Keep it backs out and puts the button back.
	var reviewGone bool
	if err := chromedp.Run(bctx,
		chromedp.Click(review+" .review-no", chromedp.ByQuery),
		chromedp.WaitVisible(cancelBtn, chromedp.ByQuery),
		chromedp.Evaluate(`!document.querySelector('`+review+`')`, &reviewGone),
	); err != nil {
		t.Fatal(err)
	}
	if !reviewGone || status() != "open" {
		t.Fatalf("Keep it: review gone %v, order %q", reviewGone, status())
	}

	// Confirm sends it.
	if err := chromedp.Run(bctx,
		chromedp.Click(cancelBtn, chromedp.ByQuery),
		chromedp.WaitVisible(review, chromedp.ByQuery),
		chromedp.Sleep(500*time.Millisecond), // past the double-press guard
		chromedp.Click(review+" .review-ok", chromedp.ByQuery),
		chromedp.Sleep(1500*time.Millisecond),
	); err != nil {
		t.Fatal(err)
	}
	if got := status(); got != "cancelled" {
		t.Fatalf("after Confirm the order is %q, want cancelled", got)
	}
	if len(jsErrs) > 0 {
		t.Fatalf("script errors: %v", jsErrs)
	}
}
