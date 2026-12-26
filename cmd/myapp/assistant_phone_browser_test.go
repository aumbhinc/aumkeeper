package main

// Browser checks for the third acceptance item of issue 570: the command bar
// by keyboard alone, on a phone whose keyboard leaves little screen, and
// retrying without losing what was typed or dictated. The real app, a real
// database and Chrome at 390 px wide, with the scripted model in place of
// Claude. Failed requests are forced in the page by wrapping fetch, and the
// invoice photo answer is a canned one, so no model is ever called. A short
// window (390x420) stands in for an open phone keyboard. Runs when
// TEST_DATABASE_URL is set and Chrome is installed; otherwise it is skipped.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/png"
	"net"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"aumkeeper/db"
	"aumkeeper/internal/assistant"
	"aumkeeper/internal/render"

	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/cdproto/page"
	cdpruntime "github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"
)

// phoneFetchStub wraps fetch in the page. It records every call in
// window.__calls, rejects the next window.__failNext command requests as a
// lost connection, and answers invoice photo requests from window.__photo.
// Everything else goes to the real server.
const phoneFetchStub = `(() => {
  const real = window.fetch.bind(window);
  window.__calls = [];
  window.__failNext = 0;
  window.__photo = [];
  window.fetch = function (u, o) {
    const url = String(u);
    window.__calls.push({ url: url, body: o && typeof o.body === "string" ? o.body : "" });
    if (url.indexOf("/assistant/command") >= 0 && window.__failNext > 0) {
      window.__failNext--;
      return Promise.reject(new TypeError("offline"));
    }
    if (url.indexOf("/assistant/invoice-photo") >= 0) {
      const s = window.__photo.shift();
      return Promise.resolve(new Response(JSON.stringify(s.body), { status: s.status, headers: { "Content-Type": "application/json" } }));
    }
    return real(u, o);
  };
  return true;
})()`

// phonePhotoAnswers: first the photo cannot be read (retry offered), then it
// can. One line is marked to check.
const phonePhotoAnswers = `window.__photo = [
  { status: 500, body: { message: "Reading the photo didn't work this time. Nothing was changed; try again or retake it.", retry: true } },
  { status: 200, body: { message: "Check every highlighted field against the photo.", draft: {
    supplier: "Rivera Wholesale", invoice_number: "A-17", subtotal: 15150, total: 15150, uncertain: [], problems: [],
    lines: [
      { description: "Coffee beans", quantity: 12, pack_size: 6, unit_cost: 650, line_total: 7800, uncertain: ["unit_cost"] },
      { description: "Paper cups", quantity: 5, pack_size: 0, unit_cost: 1200, line_total: 6000, uncertain: [] },
      { description: "Oat milk", quantity: 3, pack_size: 0, unit_cost: 450, line_total: 1350, uncertain: [] }
    ] } } }
]; true`

// phoneRecognition builds the init script that stands in for the browser's
// speech recognition. "none" removes it; "denied" refuses the microphone;
// "says" hears "sell 2 cold brew" and keeps listening until stopped.
func phoneRecognition(mode string) string {
	if mode == "none" {
		return `Object.defineProperty(window, "SpeechRecognition", { value: undefined, configurable: true });
Object.defineProperty(window, "webkitSpeechRecognition", { value: undefined, configurable: true });`
	}
	return `(() => {
  const mode = "` + mode + `";
  function Rec() {
    const self = this;
    this.start = function () {
      setTimeout(function () {
        if (mode === "denied") {
          if (self.onerror) self.onerror({ error: "not-allowed" });
          if (self.onend) self.onend();
        } else if (self.onresult) {
          self.onresult({ results: [[{ transcript: "sell 2 cold brew" }]] });
        }
      }, 50);
    };
    this.stop = function () { setTimeout(function () { if (self.onend) self.onend(); }, 0); };
  }
  Object.defineProperty(window, "SpeechRecognition", { value: Rec, configurable: true });
  Object.defineProperty(window, "webkitSpeechRecognition", { value: Rec, configurable: true });
})();`
}

// phoneBox is where a control sits and whether something else is on top of it.
type phoneBox struct {
	Top, Bottom, Left, Right float64
	Covered                  bool
}

type phoneView struct {
	VH, VW float64
	Box    phoneBox
}

// phoneProbe reports the box of the element matching sel and the viewport.
// Covered is true when the element at its centre is not the element itself.
func phoneProbe(sel string) string {
	q, _ := json.Marshal(sel)
	return `(() => {
  const el = document.querySelector(` + string(q) + `);
  const r = el.getBoundingClientRect();
  const hit = document.elementFromPoint(r.left + r.width / 2, r.top + r.height / 2);
  return { VH: window.innerHeight, VW: window.innerWidth,
    Box: { Top: r.top, Bottom: r.bottom, Left: r.left, Right: r.right, Covered: !(hit && (hit === el || el.contains(hit))) } };
})()`
}

func TestAssistantBarOnPhoneAndKeyboard(t *testing.T) {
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
	pool := isolatedPool(t, ctx, dbURL, "e2e_assistant_phone")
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

	// A small picture to hand to the photo button. It is never read.
	photoFile := filepath.Join(t.TempDir(), "invoice.png")
	f, err := os.Create(photoFile)
	if err != nil {
		t.Fatal(err)
	}
	if err := png.Encode(f, image.NewRGBA(image.Rect(0, 0, 8, 8))); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}

	allocCtx, cancelAlloc := chromeAllocator(ctx, chrome)
	defer cancelAlloc()

	// phone opens the owner's dashboard in a phone-sized window of the given
	// height, with init scripts run before the page's own, then the steps.
	phone := func(t *testing.T, height int64, initScripts []string, steps ...chromedp.Action) {
		t.Helper()
		bctx, cancel := newChrome(t, allocCtx)
		defer cancel()
		bctx, cancelT := context.WithTimeout(bctx, 60*time.Second)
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
		defer func() {
			if len(jsErrs) > 0 {
				t.Errorf("script errors: %v", jsErrs)
			}
		}()
		// A background tab gets no focus events; emulate a focused page.
		all := []chromedp.Action{chromedp.EmulateViewport(390, height, chromedp.EmulateMobile), emulation.SetFocusEmulationEnabled(true)}
		for _, src := range initScripts {
			src := src
			all = append(all, chromedp.ActionFunc(func(ctx context.Context) error {
				_, err := page.AddScriptToEvaluateOnNewDocument(src).Do(ctx)
				return err
			}))
		}
		all = append(all,
			network.SetCookie("aumkeeper_session", sessions["owner"]).WithDomain("127.0.0.1").WithPath("/").WithHTTPOnly(true),
			chromedp.Navigate(base+"/dashboard"),
			chromedp.WaitVisible(".ak-ask", chromedp.ByQuery),
		)
		all = append(all, steps...)
		if err := chromedp.Run(bctx, all...); err != nil {
			t.Fatal(err)
		}
	}
	poll := func(js string) chromedp.Action {
		return chromedp.Poll(js, nil, chromedp.WithPollingTimeout(8*time.Second))
	}
	resultText := func(want string) chromedp.Action {
		return chromedp.ActionFunc(func(ctx context.Context) error {
			var got string
			for i := 0; i < 80; i++ {
				if err := chromedp.Text(".ak-result", &got, chromedp.ByQuery, chromedp.AtLeast(0)).Do(ctx); err == nil && strings.Contains(got, want) {
					return nil
				}
				time.Sleep(100 * time.Millisecond)
			}
			return errors.New("result never showed " + want + "; got " + got)
		})
	}
	settle := chromedp.Sleep(400 * time.Millisecond)
	const words = "sell 2 cold brew for cash"

	t.Run("keyboard only: focus order, example, Enter", func(t *testing.T) {
		var order []string
		var after, active string
		steps := []chromedp.Action{chromedp.Focus("#ak-ask-text", chromedp.ByQuery)}
		for i := 0; i < 5; i++ {
			var s string
			steps = append(steps, chromedp.KeyEvent(kb.Tab),
				chromedp.Evaluate(`document.activeElement.tagName + "." + document.activeElement.className`, &s),
				chromedp.ActionFunc(func(context.Context) error { order = append(order, s); return nil }))
		}
		steps = append(steps,
			// An example is picked with Enter and lands in the box, focused.
			chromedp.Focus(`[data-example="Sell 2 green tea for cash"]`, chromedp.ByQuery),
			chromedp.KeyEvent(kb.Enter),
			chromedp.Evaluate(`document.activeElement.id`, &active),
			chromedp.Value("#ak-ask-text", &after, chromedp.ByQuery),
			chromedp.KeyEvent(kb.Enter), // sends
			resultText("Record sale"),
		)
		phone(t, 844, []string{phoneRecognition("none")}, steps...)
		idx := func(part string) int {
			for i, s := range order {
				if strings.Contains(s, part) {
					return i
				}
			}
			return -1
		}
		photo, send, chip := idx("ak-btn ak-photo"), idx("ak-btn ak-send"), idx("ak-chip")
		if photo < 0 || send < 0 || chip < 0 || !(photo < send && send < chip) {
			t.Fatalf("Tab order after the box = %q, want Invoice photo, then Send, then the examples", order)
		}
		for _, s := range order {
			if strings.Contains(s, "ak-photo-file") || strings.Contains(s, "ak-mic") {
				t.Fatalf("Tab reached %q, which is hidden here", s)
			}
		}
		if active != "ak-ask-text" || after != "Sell 2 green tea for cash" {
			t.Fatalf("after Enter on an example: focus on %q, box %q", active, after)
		}
	})

	t.Run("microphone refused: text still works", func(t *testing.T) {
		var value string
		phone(t, 844, []string{phoneRecognition("denied")},
			chromedp.Click(".ak-mic", chromedp.ByQuery),
			poll(`document.querySelector(".ak-mic-status").textContent.indexOf("Microphone access is off") >= 0`),
			chromedp.SendKeys("#ak-ask-text", words, chromedp.ByQuery),
			chromedp.KeyEvent(kb.Enter),
			resultText("Record sale"),
			chromedp.Value("#ak-ask-text", &value, chromedp.ByQuery),
		)
		if value != words {
			t.Fatalf("box = %q", value)
		}
	})

	t.Run("no microphone at all: text still works", func(t *testing.T) {
		var hidden bool
		phone(t, 844, []string{phoneRecognition("none")},
			chromedp.Evaluate(`document.querySelector(".ak-mic").hidden`, &hidden),
			chromedp.SendKeys("#ak-ask-text", words, chromedp.ByQuery),
			chromedp.KeyEvent(kb.Enter),
			resultText("Record sale"),
		)
		if !hidden {
			t.Fatal("the Speak button is shown although the browser has no dictation")
		}
	})

	t.Run("dictation lands in the box, is edited, Escape stops it, then Send", func(t *testing.T) {
		var value, label string
		var sentBeforeEdit bool
		phone(t, 844, []string{phoneRecognition("says")},
			chromedp.Evaluate(phoneFetchStub, nil),
			chromedp.Click(".ak-mic", chromedp.ByQuery),
			poll(`document.getElementById("ak-ask-text").value === "sell 2 cold brew"`),
			chromedp.Evaluate(`window.__calls.length > 0 || document.querySelector(".ak-result").children.length > 0`, &sentBeforeEdit),
			chromedp.KeyEvent(kb.Escape),
			poll(`document.querySelector(".ak-mic").getAttribute("aria-pressed") === "false" && document.activeElement.id === "ak-ask-text"`),
			chromedp.Text(".ak-mic-label", &label, chromedp.ByQuery),
			chromedp.SendKeys("#ak-ask-text", " for cash", chromedp.ByQuery),
			chromedp.Value("#ak-ask-text", &value, chromedp.ByQuery),
			chromedp.KeyEvent(kb.Enter),
			resultText("Record sale"),
		)
		if sentBeforeEdit {
			t.Fatal("dictated words were sent before the owner pressed Send")
		}
		if label != "Speak" || value != words {
			t.Fatalf("after Escape and an edit: mic label %q, box %q", label, value)
		}
	})

	t.Run("failed send, then retry by keyboard keeps the words", func(t *testing.T) {
		var value string
		var calls int
		var same bool
		phone(t, 844, []string{phoneRecognition("none")},
			chromedp.Evaluate(phoneFetchStub, nil),
			chromedp.Evaluate(`window.__failNext = 1; true`, nil),
			chromedp.SendKeys("#ak-ask-text", words, chromedp.ByQuery),
			chromedp.KeyEvent(kb.Enter),
			resultText("Your words are still here"),
			chromedp.Value("#ak-ask-text", &value, chromedp.ByQuery),
			chromedp.Focus(".ak-result .ak-btn", chromedp.ByQuery),
			chromedp.KeyEvent(kb.Enter),
			resultText("Record sale"),
			chromedp.Evaluate(`window.__calls.length`, &calls),
			chromedp.Evaluate(`window.__calls.length === 2 && window.__calls[0].body === window.__calls[1].body`, &same),
		)
		if value != words {
			t.Fatalf("box after the failed send = %q", value)
		}
		if calls != 2 || !same {
			t.Fatalf("%d requests, retry sent the same words = %v; want 2 and true", calls, same)
		}
	})

	// A short window stands in for the phone keyboard being open.
	t.Run("short screen: box and Send stay visible and uncovered", func(t *testing.T) {
		var input, send, sendNoScroll phoneView
		var tabsTop, topBar float64
		phone(t, 420, []string{phoneRecognition("none")},
			chromedp.Focus("#ak-ask-text", chromedp.ByQuery),
			settle,
			chromedp.Evaluate(phoneProbe("#ak-ask-text"), &input),
			chromedp.Evaluate(phoneProbe(".ak-send"), &sendNoScroll),
			chromedp.Focus(".ak-send", chromedp.ByQuery),
			settle,
			chromedp.Evaluate(phoneProbe(".ak-send"), &send),
			chromedp.Evaluate(`document.querySelector(".m-tabs").getBoundingClientRect().top`, &tabsTop),
			chromedp.Evaluate(`document.querySelector(".m-top").getBoundingClientRect().bottom`, &topBar),
		)
		if input.VH != 420 {
			t.Fatalf("window is %v high, want 420", input.VH)
		}
		if b := input.Box; b.Top < 0 || b.Bottom > input.VH || b.Covered {
			t.Fatalf("box with focus: %+v in a %v high window", b, input.VH)
		}
		t.Logf("Send without scrolling: top %.0f bottom %.0f of %.0f", sendNoScroll.Box.Top, sendNoScroll.Box.Bottom, sendNoScroll.VH)
		if b := send.Box; b.Top < 0 || b.Bottom > send.VH || b.Covered {
			t.Fatalf("Send with focus: %+v in a %v high window", b, send.VH)
		}
		// All of Send, not only its middle: a tap on a covered edge opens
		// another page and the typed words are gone.
		if send.Box.Bottom > tabsTop || send.Box.Top < topBar {
			t.Fatalf("Send with focus is %.0f to %.0f, under the menu at %.0f or the bar that ends at %.0f", send.Box.Top, send.Box.Bottom, tabsTop, topBar)
		}
	})

	// As an owner does it: type, then tap Send where it is. The menu took the
	// tap and opened Products, and the words were gone (#1580). Dictation shows
	// the Speak button, which puts Send on a second row, lower down.
	for _, dictation := range []string{"none", "says"} {
		t.Run("short screen: type, then tap Send, dictation "+dictation, func(t *testing.T) {
			var path string
			phone(t, 420, []string{phoneRecognition(dictation)},
				chromedp.SendKeys("#ak-ask-text", words, chromedp.ByQuery),
				settle,
				chromedp.ActionFunc(func(ctx context.Context) error {
					var v phoneView
					if err := chromedp.Evaluate(phoneProbe(".ak-send"), &v).Do(ctx); err != nil {
						return err
					}
					if v.Box.Covered {
						return fmt.Errorf("something covers Send: %+v in a %v high window", v.Box, v.VH)
					}
					return chromedp.MouseClickXY((v.Box.Left+v.Box.Right)/2, (v.Box.Top+v.Box.Bottom)/2).Do(ctx)
				}),
				resultText("Record sale"),
				chromedp.Evaluate(`location.pathname`, &path),
			)
			if path != "/dashboard" {
				t.Fatalf("tapping Send opened %s", path)
			}
		})
	}

	// The box is brought into view a moment after it gets the focus. Someone
	// already elsewhere keeps their place, or their next tap misses.
	t.Run("moving on at once: the page doesn't jump back", func(t *testing.T) {
		var before, after float64
		phone(t, 844, []string{phoneRecognition("none")},
			chromedp.Evaluate(`document.querySelector("#ak-ask-text").focus({ preventScroll: true });
document.querySelector(".ak-send").focus({ preventScroll: true });
window.scrollTo(0, 300); window.scrollY`, &before),
			settle,
			chromedp.Evaluate(`window.scrollY`, &after),
		)
		if before == 0 || after != before {
			t.Fatalf("the page moved from %.0f to %.0f", before, after)
		}
	})

	for _, height := range []int64{844, 420} {
		height := height
		t.Run(fmt.Sprintf("photo review table at 390x%d: retry keeps typed text, page does not widen, fields reachable, lines sent", height), func(t *testing.T) {
			var value, lastBody string
			var cells []phoneView
			var scrollW, innerW float64
			steps := []chromedp.Action{
				chromedp.Evaluate(phoneFetchStub, nil),
				chromedp.Evaluate(phonePhotoAnswers, nil),
				chromedp.SendKeys("#ak-ask-text", words, chromedp.ByQuery),
				chromedp.SetUploadFiles(".ak-photo-file", []string{photoFile}, chromedp.ByQuery),
				resultText("Reading the photo didn't work"),
				chromedp.WaitVisible(".ak-photo-preview img", chromedp.ByQuery),
				chromedp.Value("#ak-ask-text", &value, chromedp.ByQuery),
				chromedp.Focus(`//button[text()="Try again"]`, chromedp.BySearch),
				chromedp.KeyEvent(kb.Enter),
				chromedp.WaitVisible(".ak-photo-lines", chromedp.ByQuery),
				settle,
				chromedp.Evaluate(`document.documentElement.scrollWidth`, &scrollW),
				chromedp.Evaluate(`window.innerWidth`, &innerW),
				// Arrive at the first field by Tab, as a keyboard user does.
				chromedp.Focus("#ak-photo-invoice-number", chromedp.ByQuery),
				chromedp.KeyEvent(kb.Tab),
			}
			// Tab across the first row (item, quantity, per case, unit cost, line total).
			for i := 0; i < 5; i++ {
				var v phoneView
				steps = append(steps, settle,
					chromedp.Evaluate(`document.activeElement.setAttribute("data-probe", "1"); true`, nil),
					chromedp.Evaluate(phoneProbe(`[data-probe="1"]`), &v),
					chromedp.ActionFunc(func(context.Context) error { cells = append(cells, v); return nil }),
					chromedp.Evaluate(`document.activeElement.removeAttribute("data-probe"); true`, nil),
					chromedp.KeyEvent(kb.Tab))
			}
			steps = append(steps,
				// Correct a unit cost, then send the lines from the keyboard.
				chromedp.SetValue(`.ak-photo-lines tbody tr:first-child td:nth-child(4) input`, "7.25", chromedp.ByQuery),
				chromedp.Focus(".ak-photo-form .ak-send", chromedp.ByQuery),
				chromedp.KeyEvent(kb.Enter),
				poll(`window.__calls.filter(c => c.url.indexOf("/assistant/command") >= 0).length === 1`),
				chromedp.Evaluate(`window.__calls.filter(c => c.url.indexOf("/assistant/command") >= 0)[0].body`, &lastBody),
			)
			phone(t, height, []string{phoneRecognition("none")}, steps...)
			if value != words {
				t.Fatalf("typed text after the failed photo read = %q", value)
			}
			if innerW != 390 || scrollW > innerW {
				t.Errorf("page is %v wide (scroll width %v) with the photo table open; the screen is 390", innerW, scrollW)
			}
			for i, c := range cells {
				b := c.Box
				if b.Top < 0 || b.Bottom > c.VH || b.Left < 0 || b.Right > c.VW || b.Covered {
					t.Errorf("field %d of the photo table, focused: %+v (window %vx%v)", i+1, b, c.VW, c.VH)
				}
			}
			var sent struct {
				Text    string `json:"text"`
				Invoice string `json:"invoice_text"`
			}
			if err := json.Unmarshal([]byte(lastBody), &sent); err != nil {
				t.Fatalf("request body %q: %v", lastBody, err)
			}
			if sent.Text != words || !strings.Contains(sent.Invoice, "Supplier: Rivera Wholesale") || !strings.Contains(sent.Invoice, "unit cost $7.25") {
				t.Fatalf("sent %+v, want the typed words and the corrected invoice lines", sent)
			}
		})
	}
}
