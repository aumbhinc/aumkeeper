package main

import (
	"context"
	"fmt"
	"net"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"aumkeeper/db"
	"aumkeeper/internal/mail"
	"aumkeeper/internal/render"

	"github.com/chromedp/cdproto/network"
	cdpruntime "github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/chromedp"
)

// lockedMailer keeps the emails the app sends, safe for the server's
// goroutines and the test to share.
type lockedMailer struct {
	mu   sync.Mutex
	sent []mail.Message
}

func (m *lockedMailer) Send(_ context.Context, msg mail.Message) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sent = append(m.sent, msg)
	return nil
}

func (m *lockedMailer) last() (mail.Message, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.sent) == 0 {
		return mail.Message{}, false
	}
	return m.sent[len(m.sent)-1], true
}

// TestSignupToFirstReceiptInBrowser covers the start of the issue 537 path
// that TestFirstSaleJourneyInBrowser (a set-up business, phone then keyboard)
// does not: a brand-new merchant, with no seeded data, signs up on the home
// page, opens the emailed link and sets up the business in a real browser,
// then goes on to a first receipt. The
// journey is interrupted twice (a fresh browser with the same session, as
// after closing the tab) and resumes on another screen size. Each step's
// time is logged.
func TestSignupToFirstReceiptInBrowser(t *testing.T) {
	dbURL, chrome := needBrowser(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	base := "http://" + ln.Addr().String()
	t.Setenv("BASE_URL", base)

	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_first_sale")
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
	shots := os.Getenv("JOURNEY_SHOT_DIR")

	// browser opens a fresh browser (no shared tab state) carrying cookies.
	browser := func(mobile bool, cookies []*network.Cookie) (context.Context, func(), *[]string) {
		bctx, cancel := newChrome(t, allocCtx)
		bctx, cancelT := context.WithTimeout(bctx, 90*time.Second)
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
		view := chromedp.EmulateViewport(1280, 900)
		if mobile {
			view = chromedp.EmulateViewport(390, 844, chromedp.EmulateMobile)
		}
		actions := []chromedp.Action{view}
		for _, c := range cookies {
			actions = append(actions, network.SetCookie(c.Name, c.Value).WithDomain(c.Domain).WithPath(c.Path).WithHTTPOnly(c.HTTPOnly))
		}
		if err := chromedp.Run(bctx, actions...); err != nil {
			t.Fatal(err)
		}
		return bctx, func() { cancelT(); cancel() }, &jsErrs
	}
	var timings []string
	step := func(bctx context.Context, name string, actions ...chromedp.Action) {
		t.Helper()
		start := time.Now()
		if err := chromedp.Run(bctx, actions...); err != nil {
			var loc string
			_ = chromedp.Run(bctx, chromedp.Location(&loc))
			t.Fatalf("%s: %v (at %s)", name, err, loc)
		}
		timings = append(timings, fmt.Sprintf("%-40s %6.2fs", name, time.Since(start).Seconds()))
		if shots != "" {
			var png []byte
			if err := chromedp.Run(bctx, chromedp.CaptureScreenshot(&png)); err == nil {
				file := strings.ToLower(regexp.MustCompile(`[^A-Za-z0-9]+`).ReplaceAllString(name, "-"))
				_ = os.WriteFile(filepath.Join(shots, fmt.Sprintf("%02d-%s.png", len(timings), file)), png, 0o644)
			}
		}
	}
	// waitURL waits until the page's path passes ok, retrying through
	// navigations (a page being replaced has no context to ask).
	waitURL := func(desc string, ok func(path string) bool) chromedp.Action {
		return chromedp.ActionFunc(func(ctx context.Context) error {
			deadline := time.Now().Add(15 * time.Second)
			var loc string
			for time.Now().Before(deadline) {
				if err := chromedp.Location(&loc).Do(ctx); err == nil {
					if u := strings.SplitN(strings.TrimPrefix(loc, base), "?", 2)[0]; ok(u) {
						return chromedp.WaitReady("body", chromedp.ByQuery).Do(ctx)
					}
				}
				time.Sleep(100 * time.Millisecond)
			}
			return fmt.Errorf("never reached %s (last %s)", desc, loc)
		})
	}
	waitPath := func(path string) chromedp.Action {
		return waitURL(path, func(p string) bool { return p == path })
	}
	journeyStart := time.Now()

	// 1. Sign up from the home page, on a phone.
	phone, closePhone, phoneErrs := browser(true, nil)
	step(phone, "Sign up with an email",
		chromedp.Navigate(base+"/"),
		chromedp.WaitVisible(`#start input[name=email]`, chromedp.ByQuery),
		chromedp.SetValue(`#start input[name=email]`, "new.owner@journey.test", chromedp.ByQuery),
		chromedp.Submit(`#start`, chromedp.ByQuery),
		waitPath("/auth/check-email"),
	)
	msg, ok := mailer.last()
	if !ok {
		t.Fatal("no sign-in email was sent")
	}
	link := regexp.MustCompile(`https?://\S+/auth/verify\?token=\S+`).FindString(msg.Body)
	if link == "" {
		t.Fatalf("sign-in email has no verify link:\n%s", msg.Body)
	}
	link = base + link[strings.Index(link, "/auth/verify"):]
	step(phone, "Open the emailed link and continue",
		chromedp.Navigate(link),
		chromedp.WaitVisible(`form[action="/auth/verify"] button[type=submit]`, chromedp.ByQuery),
		chromedp.Click(`form[action="/auth/verify"] button[type=submit]`, chromedp.ByQuery),
		waitPath("/onboarding"),
	)
	step(phone, "Set up the business",
		chromedp.WaitVisible(`#fullName`, chromedp.ByQuery),
		chromedp.SetValue(`#fullName`, "Nia Owner", chromedp.ByQuery),
		chromedp.SetValue(`#businessName`, "Journey Grocery", chromedp.ByQuery),
		chromedp.Click(`label[for="ind-0"]`, chromedp.ByQuery),
		chromedp.Click(`label[for="size-0"]`, chromedp.ByQuery),
		chromedp.SetValue(`#state`, "Texas", chromedp.ByQuery),
		chromedp.Click(`form[action="/onboarding"] button[type=submit]`, chromedp.ByQuery),
		// Zero-friction onboarding (#1205): the photo step comes next.
		waitPath("/setup/first-product"),
		chromedp.WaitVisible(`form[action="/setup/first-product"]`, chromedp.ByQuery),
		// Address and hours are in the Later To-Do; this journey adds them
		// now because it takes a pickup order later.
		chromedp.Navigate(base+"/setup/business"),
		waitPath("/setup/business"),
	)
	// Address and hours on a phone (#936). The hours are cleared so the
	// pickup order later in this journey is taken at any time of day.
	step(phone, "Add the address and hours",
		chromedp.WaitVisible(`textarea[name=address]`, chromedp.ByQuery),
		chromedp.SetValue(`textarea[name=address]`, "5 Market St, Austin, TX 78701", chromedp.ByQuery),
		chromedp.Evaluate(`document.querySelectorAll('input[type=time]').forEach(e => e.value = ''); true`, nil),
		chromedp.Click(`form[action="/setup/business"] button`, chromedp.ByQuery),
		waitPath("/dashboard"),
		chromedp.WaitVisible(`#first-sale`, chromedp.ByQuery),
	)
	var cookies []*network.Cookie
	if err := chromedp.Run(phone, chromedp.ActionFunc(func(ctx context.Context) error {
		var err error
		cookies, err = network.GetCookies().Do(ctx)
		return err
	})); err != nil {
		t.Fatal(err)
	}
	closePhone()
	if len(*phoneErrs) > 0 {
		t.Fatalf("script errors during sign-up: %v", *phoneErrs)
	}

	// Interrupted after workspace creation: a fresh phone browser resumes
	// from the dashboard, where the first-sale card is still the next step.
	phone2, closePhone2, phone2Errs := browser(true, cookies)
	step(phone2, "Resume: add the first product",
		chromedp.Navigate(base+"/dashboard"),
		chromedp.WaitVisible(`#first-sale`, chromedp.ByQuery),
		chromedp.Click(`.first-sale a.btn.primary`, chromedp.ByQuery),
		waitPath("/addproduct"),
		chromedp.WaitVisible(`#name`, chromedp.ByQuery),
		chromedp.SetValue(`#name`, "House coffee beans", chromedp.ByQuery),
		chromedp.SetValue(`#price`, "12.00", chromedp.ByQuery),
		chromedp.SetValue(`#cost`, "7.50", chromedp.ByQuery),
		chromedp.SetValue(`#stockQuantity`, "10", chromedp.ByQuery),
		chromedp.Click(`form button.btn-primary[type=submit]`, chromedp.ByQuery),
		waitPath("/addorder"),
		chromedp.WaitVisible(`button.tile[data-just-added="true"]`, chromedp.ByQuery),
	)
	closePhone2()
	if len(*phone2Errs) > 0 {
		t.Fatalf("script errors while adding the product: %v", *phone2Errs)
	}

	// Interrupted after the product save: resume on a desktop and sell it
	// for cash.
	desk, closeDesk, deskErrs := browser(false, cookies)
	defer closeDesk()
	var receiptHeading string
	step(desk, "Resume on desktop: sell it for cash",
		chromedp.Navigate(base+"/addorder"),
		chromedp.WaitVisible(`button.tile`, chromedp.ByQuery),
		chromedp.Click(`button.tile`, chromedp.ByQuery),
		chromedp.WaitVisible(`#charge`, chromedp.ByQuery),
		chromedp.Click(`#charge`, chromedp.ByQuery),
		chromedp.WaitVisible(`#tenderAmt`, chromedp.ByQuery),
		chromedp.SetValue(`#tenderAmt`, "20", chromedp.ByQuery),
		chromedp.Click(`#addTender`, chromedp.ByQuery),
		chromedp.Poll(`document.getElementById("complete").getAttribute("aria-disabled") !== "true"`, nil, chromedp.WithPollingTimeout(5*time.Second)),
		chromedp.Click(`#complete`, chromedp.ByQuery),
		waitURL("the receipt", func(p string) bool { return strings.HasSuffix(p, "/receipt") }),
		chromedp.Text(`h1`, &receiptHeading, chromedp.ByQuery),
	)
	if !strings.Contains(receiptHeading, "Sale complete") {
		t.Errorf("receipt heading %q, want Sale complete", receiptHeading)
	}
	var dashboard string
	step(desk, "Back on the dashboard",
		chromedp.Navigate(base+"/dashboard"),
		chromedp.WaitVisible(`main`, chromedp.ByQuery),
		chromedp.Text(`main`, &dashboard, chromedp.ByQuery),
	)
	if len(*deskErrs) > 0 {
		t.Fatalf("script errors during the sale: %v", *deskErrs)
	}

	// The records: one business, one product with its stock down by one,
	// one completed cash sale, nothing listed online, no demo data.
	var businesses, products, stock, orders, published int
	var status string
	var total float64
	q := func(sql string, dest ...any) {
		t.Helper()
		if err := pool.QueryRow(ctx, sql).Scan(dest...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	q(`SELECT COUNT(*) FROM workspaces`, &businesses)
	q(`SELECT COUNT(*), COALESCE(MAX(stock_quantity), 0) FROM products`, &products, &stock)
	q(`SELECT COUNT(*) FROM orders`, &orders)
	q(`SELECT status, total FROM orders ORDER BY id LIMIT 1`, &status, &total)
	q(`SELECT COUNT(*) FROM products WHERE COALESCE(online_published, false)`, &published)
	if businesses != 1 || products != 1 || orders != 1 {
		t.Errorf("records: %d businesses, %d products, %d orders; want one of each", businesses, products, orders)
	}
	if stock != 9 {
		t.Errorf("stock after the sale is %d, want 9 (10 opening less 1 sold)", stock)
	}
	if status != "fulfilled" || total != 12 {
		t.Errorf("sale is %q for %.2f, want fulfilled for 12.00", status, total)
	}
	if published != 0 {
		t.Errorf("%d products listed online; a register product must not be published unasked", published)
	}
	if strings.Contains(dashboard, "Make your first sale") {
		t.Error("dashboard still offers the first sale after it was made")
	}
	if !strings.Contains(dashboard, "$12.00") {
		t.Error("dashboard does not show the $12.00 sale")
	}

	timings = append(timings, fmt.Sprintf("%-40s %6.2fs", "Total, sign-up to dashboard", time.Since(journeyStart).Seconds()))
	t.Logf("first-sale journey timings:\n  %s", strings.Join(timings, "\n  "))
}
