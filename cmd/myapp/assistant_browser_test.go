package main

// Browser test for the dashboard command bar (issues 565, 568, 570): the
// real app, a real database and Chrome, with a scripted model in place of
// Claude. It runs when TEST_DATABASE_URL is set and Chrome is installed
// (CHROME_PATH picks a binary); otherwise it is skipped. Set
// ASSISTANT_SHOT_DIR to also save pictures.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"aumkeeper/db"
	"aumkeeper/internal/assistant"
	"aumkeeper/internal/render"

	"github.com/chromedp/cdproto/network"
	cdpruntime "github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"
)

// scriptedModel answers by keyword, like a well-behaved model would.
type scriptedModel struct{}

func (scriptedModel) Interpret(_ context.Context, in assistant.Input) (json.RawMessage, error) {
	empty := `"sale":{"lines":[],"customer":"","payment":""},"invoice":{"supplier":"","lines":[]}`
	switch c := strings.ToLower(in.Command); {
	case strings.Contains(c, "fail"):
		return nil, errors.New("provider down")
	case strings.Contains(c, "profit"):
		return json.RawMessage(`{"intent":"gross_profit","question":"",` + empty + `,"period":"today"}`), nil
	case strings.Contains(c, "jordan"):
		return json.RawMessage(`{"intent":"record_sale","question":"","sale":{"lines":[{"product":"cold brew","quantity":1}],"customer":"Jordan Rivera","payment":"cash"},"invoice":{"supplier":"","lines":[]},"period":""}`), nil
	case strings.Contains(c, "sell"):
		return json.RawMessage(`{"intent":"record_sale","question":"","sale":{"lines":[{"product":"cold brew","quantity":2}],"customer":"","payment":"cash"},"invoice":{"supplier":"","lines":[]},"period":""}`), nil
	}
	return json.RawMessage(`{"intent":"unsupported","question":"",` + empty + `,"period":""}`), nil
}

func chromePath() string {
	if p := os.Getenv("CHROME_PATH"); p != "" {
		return p
	}
	for _, p := range []string{"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome", "google-chrome", "chromium", "chromium-browser"} {
		if _, err := exec.LookPath(p); err == nil {
			return p
		}
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	return ""
}

// chromeStartTimeout is how long Chrome may take to print its DevTools address.
// chromedp waits 20 seconds by default, which a busy CI runner can exceed.
const chromeStartTimeout = 60 * time.Second

// chromeAllocator returns the allocator every browser test uses: chromedp's
// defaults, the Chrome at path (when set), a longer start-up wait and any extra
// options.
func chromeAllocator(parent context.Context, path string, extra ...chromedp.ExecAllocatorOption) (context.Context, context.CancelFunc) {
	opts := append(chromedp.DefaultExecAllocatorOptions[:], chromedp.WSURLReadTimeout(chromeStartTimeout))
	if path != "" {
		opts = append(opts, chromedp.ExecPath(path))
	}
	return chromedp.NewExecAllocator(parent, append(opts, extra...)...)
}

// newChrome opens a browser context from allocCtx and starts Chrome now. If
// Chrome fails to start it tries once more with a fresh browser process and
// profile. Only the start is retried; the caller runs its steps (and their
// assertions) once, afterwards, so a real failure is never retried.
func newChrome(t *testing.T, allocCtx context.Context) (context.Context, context.CancelFunc) {
	t.Helper()
	var err error
	for attempt := 1; attempt <= 2; attempt++ {
		bctx, cancel := chromedp.NewContext(allocCtx)
		if err = chromedp.Run(bctx); err == nil {
			return bctx, cancel
		}
		cancel()
		t.Logf("Chrome did not start (attempt %d of 2): %v", attempt, err)
	}
	t.Fatalf("Chrome did not start after 2 attempts: %v", err)
	return nil, nil
}

// needBrowser returns the test database URL and the Chrome binary that the
// browser tests need. When either is missing it skips the test, except in CI
// (the CI variable is set, as GitHub Actions does), where a skip would look
// the same as a pass, so it fails instead.
func needBrowser(t *testing.T) (dbURL, chrome string) {
	t.Helper()
	dbURL = os.Getenv("TEST_DATABASE_URL")
	chrome = chromePath()
	var missing []string
	if dbURL == "" {
		missing = append(missing, "TEST_DATABASE_URL is not set")
	}
	if chrome == "" {
		missing = append(missing, "Chrome was not found")
	}
	if len(missing) == 0 {
		return dbURL, chrome
	}
	if os.Getenv("CI") != "" {
		t.Fatalf("running in CI but %s; the browser tests must not be skipped here", strings.Join(missing, " and "))
	}
	t.Skip("needs TEST_DATABASE_URL and Chrome")
	return "", ""
}

func TestAssistantBarInBrowser(t *testing.T) {
	dbURL, chrome := needBrowser(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	base := "http://" + ln.Addr().String()
	t.Setenv("BASE_URL", base)
	t.Setenv("ANTHROPIC_API_KEY", "test-not-used")
	old := newAssistantModel
	newAssistantModel = func() assistant.Interpreter { return scriptedModel{} }
	t.Cleanup(func() { newAssistantModel = old })

	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_assistant")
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
	shots := os.Getenv("ASSISTANT_SHOT_DIR")

	browse := func(t *testing.T, as string, mobile bool, steps ...chromedp.Action) {
		t.Helper()
		bctx, cancel := newChrome(t, allocCtx)
		defer cancel()
		bctx, cancelT := context.WithTimeout(bctx, 45*time.Second)
		defer cancelT()
		// Any script error fails the test.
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
		defer func() {
			if len(jsErrs) > 0 {
				t.Errorf("script errors: %v", jsErrs)
			}
		}()
		view := chromedp.EmulateViewport(1280, 900)
		if mobile {
			view = chromedp.EmulateViewport(390, 844, chromedp.EmulateMobile)
		}
		all := []chromedp.Action{view,
			network.SetCookie("aumkeeper_session", sessions[as]).WithDomain("127.0.0.1").WithPath("/").WithHTTPOnly(true),
			chromedp.Navigate(base + "/dashboard"),
			chromedp.WaitVisible(".ak-ask", chromedp.ByQuery),
		}
		all = append(all, steps...)
		if shots != "" {
			var png []byte
			all = append(all, chromedp.FullScreenshot(&png, 90), chromedp.ActionFunc(func(context.Context) error {
				return os.WriteFile(filepath.Join(shots, strings.ReplaceAll(t.Name(), "/", "_")+".png"), png, 0o644)
			}))
		}
		if err := chromedp.Run(bctx, all...); err != nil {
			t.Fatal(err)
		}
	}
	resultText := func(want string) chromedp.Action {
		return chromedp.ActionFunc(func(ctx context.Context) error {
			var got string
			for i := 0; i < 50; i++ {
				if err := chromedp.Text(".ak-result", &got, chromedp.ByQuery, chromedp.AtLeast(0)).Do(ctx); err == nil && strings.Contains(got, want) {
					return nil
				}
				time.Sleep(100 * time.Millisecond)
			}
			var html, src string
			_ = chromedp.Evaluate(`document.querySelector(".ak-result").innerHTML`, &html).Do(ctx)
			_ = chromedp.Evaluate(`[...document.scripts].map(s=>s.src).join(" ")`, &src).Do(ctx)
			return errors.New("result never showed " + want + "; got " + got + "\nHTML: " + html + "\nscripts: " + src)
		})
	}

	for _, mobile := range []bool{false, true} {
		name := "desktop"
		if mobile {
			name = "mobile"
		}
		t.Run(name+"/owner profit", func(t *testing.T) {
			browse(t, "owner", mobile,
				chromedp.Click(`[data-example="What was my gross profit today?"]`, chromedp.ByQuery),
				chromedp.Click(".ak-send", chromedp.ByQuery),
				resultText("not net income"),
				resultText("Sales and costs report"),
			)
		})
		t.Run(name+"/owner sale by keyboard", func(t *testing.T) {
			var value, position string
			browse(t, "owner", mobile,
				chromedp.SendKeys("#ak-ask-text", "sell 2 cold brew for cash", chromedp.ByQuery),
				chromedp.KeyEvent(kb.Enter),
				resultText("Cold brew coffee"),
				resultText("Record sale · $9.00"),
				chromedp.Value("#ak-ask-text", &value, chromedp.ByQuery),
				chromedp.Evaluate(`getComputedStyle(document.querySelector(".ak-ask")).position`, &position),
			)
			if value != "sell 2 cold brew for cash" {
				t.Fatalf("input after send = %q", value)
			}
			if position == "fixed" || position == "sticky" {
				t.Fatalf("bar is %s; the phone keyboard could cover it", position)
			}
		})
		t.Run(name+"/owner edits and records a sale", func(t *testing.T) {
			var before, after int
			count := func(n *int) chromedp.Action {
				return chromedp.ActionFunc(func(ctx context.Context) error {
					return pool.QueryRow(ctx, `SELECT COUNT(*) FROM orders WHERE client_token LIKE 'ai-%'`).Scan(n)
				})
			}
			browse(t, "owner", mobile,
				count(&before),
				chromedp.SendKeys("#ak-ask-text", "sell 2 cold brew for cash", chromedp.ByQuery),
				chromedp.Click(".ak-send", chromedp.ByQuery),
				resultText("Stock "),
				chromedp.SetValue(".ak-qty-input", "3", chromedp.ByQuery),
				chromedp.Evaluate(`document.querySelector(".ak-qty-input").dispatchEvent(new Event("input"))`, nil),
				resultText("Update totals first"),
				chromedp.Click(`//button[text()="Update totals"]`, chromedp.BySearch),
				resultText("Record sale · $13.50"),
				chromedp.Click(`//button[starts-with(text(),"Record sale")]`, chromedp.BySearch),
				resultText("Sale recorded."),
				resultText("View the sale"),
				count(&after),
			)
			if after != before+1 {
				t.Fatalf("orders %d → %d, want one more", before, after)
			}
		})
		t.Run(name+"/retry keeps the words", func(t *testing.T) {
			var value string
			browse(t, "owner", mobile,
				chromedp.SendKeys("#ak-ask-text", "this will fail", chromedp.ByQuery),
				chromedp.Click(".ak-send", chromedp.ByQuery),
				resultText("Try again"),
				chromedp.Value("#ak-ask-text", &value, chromedp.ByQuery),
			)
			if value != "this will fail" {
				t.Fatalf("input after error = %q", value)
			}
		})
		// A sale recorded here has no customer (#571): the person who named
		// one is told before confirming and again afterwards.
		t.Run(name+"/named customer is not dropped in silence", func(t *testing.T) {
			var href string
			browse(t, "owner", mobile,
				chromedp.SendKeys("#ak-ask-text", "sell one cold brew to Jordan Rivera, cash", chromedp.ByQuery),
				chromedp.Click(".ak-send", chromedp.ByQuery),
				resultText("It won't be on Jordan Rivera's record"),
				chromedp.AttributeValue(".ak-walk-in a", "href", &href, nil, chromedp.ByQuery),
				chromedp.Click(".ak-review .ak-send", chromedp.ByQuery),
				resultText("It isn't on Jordan Rivera's record"),
			)
			if href != "/addorder" {
				t.Errorf("the link to sell by name goes to %q", href)
			}
			// The words must match the books: a sale was saved, not on Jordan.
			var sales, onRecord int
			if err := pool.QueryRow(ctx, `SELECT COUNT(*), COUNT(*) FILTER (WHERE c.first_name = 'Jordan') FROM orders o
				JOIN customers c ON c.id = o.customer_id WHERE o.notes = 'Recorded with the assistant'`).Scan(&sales, &onRecord); err != nil {
				t.Fatal(err)
			}
			if sales == 0 || onRecord != 0 {
				t.Errorf("%d sales from Aum, %d on Jordan's record; want some and none", sales, onRecord)
			}
		})
		t.Run(name+"/member is told no", func(t *testing.T) {
			var chips int
			browse(t, "member", mobile,
				chromedp.Evaluate(`document.querySelectorAll('[data-example="What was my gross profit today?"]').length`, &chips),
				chromedp.SendKeys("#ak-ask-text", "what was my profit today?", chromedp.ByQuery),
				chromedp.KeyEvent(kb.Enter),
				resultText("Only owners and admins"),
			)
			if chips != 0 {
				t.Fatal("member sees the profit example")
			}
		})
	}

	// Try again is the same submission; Send is a new one (#1577).
	t.Run("one key per submission", func(t *testing.T) {
		var keys []string
		sends := func(n int) chromedp.Action {
			return chromedp.Poll(fmt.Sprintf(`window.akKeys.length === %d && !document.querySelector(".ak-send").disabled`, n), nil)
		}
		browse(t, "owner", false,
			chromedp.Evaluate(`window.akKeys = []; const f = window.fetch; window.fetch = (u, o) => {
				if (u === "/assistant/command") window.akKeys.push(o.headers["Idempotency-Key"] || ""); return f(u, o); }`, nil),
			chromedp.SendKeys("#ak-ask-text", "this will fail", chromedp.ByQuery),
			chromedp.Click(".ak-send", chromedp.ByQuery),
			sends(1),
			chromedp.Click(".ak-again", chromedp.ByQuery),
			sends(2),
			chromedp.Click(".ak-send", chromedp.ByQuery),
			sends(3),
			chromedp.Evaluate(`window.akKeys`, &keys),
		)
		if len(keys) != 3 || len(keys[0]) < 8 || keys[1] != keys[0] || keys[2] == keys[0] {
			t.Fatalf("keys = %q", keys)
		}
	})
}
