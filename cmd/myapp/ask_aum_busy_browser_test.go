package main

// Browser test for #959: when the AI provider is busy, the server answers
// with retry_after, and both Ask Aum pages keep Send off for that wait so a
// person cannot resubmit (each resubmission would be another provider
// call), then turn it back on. It drives the real assistant.js (the
// signed-in command bar and the public helper dialog) and ask-aum.js (the
// floating Aum button, public mode) against a stand-in endpoint, so it
// needs Chrome but no database or model. Runs when Chrome is installed;
// in CI it must run.

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
)

// busyWaitSeconds is the retry_after the stand-in sends. Short, so the
// test also sees Send come back.
const busyWaitSeconds = 2

// needChrome returns the Chrome binary, skipping the test when there is
// none, except in CI, where a skip would look like a pass.
func needChrome(t *testing.T) string {
	t.Helper()
	chrome := chromePath()
	if chrome != "" {
		return chrome
	}
	if os.Getenv("CI") != "" {
		t.Fatal("running in CI but Chrome was not found; the browser tests must not be skipped here")
	}
	t.Skip("needs Chrome")
	return ""
}

// busyStandIn serves the two scripts from api/static and a /busy endpoint
// that always answers like the server does when the provider is busy. It
// counts the questions that reach it.
func busyStandIn(t *testing.T) (*httptest.Server, *int64) {
	t.Helper()
	var asked int64
	mux := http.NewServeMux()
	mux.Handle("/static/", http.StripPrefix("/static/", http.FileServer(http.Dir("../../api/static"))))
	mux.HandleFunc("/busy", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "POST only", http.StatusMethodNotAllowed)
			return
		}
		atomic.AddInt64(&asked, 1)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"kind":"error","message":"Aum is busy right now. Your words are still here; try again in about %d seconds.","retry":true,"retry_after":%d}`, busyWaitSeconds, busyWaitSeconds)
	})
	page := func(body string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			fmt.Fprintf(w, "<!doctype html><html><head><meta charset=utf-8><title>busy</title></head><body><main>%s</main></body></html>", body)
		}
	}
	// The command bar's markup, as partials/assistant_bar.html gives it.
	mux.HandleFunc("/bar", page(`<section data-assistant data-endpoint="/busy">
  <form><textarea aria-label="Ask Aum"></textarea><button class="ak-btn ak-send">Send</button></form>
  <div class="ak-result" aria-live="polite"></div>
</section><script src="/static/js/assistant.js"></script>`))
	mux.HandleFunc("/guide", page(`<p>Public page</p><script src="/static/js/ask-aum.js" data-mode="public" data-endpoint="/busy"></script>`))
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv, &asked
}

// waitTrue polls a JavaScript expression until it is true.
func waitTrue(ctx context.Context, expr string, within time.Duration) error {
	deadline := time.Now().Add(within)
	for {
		var ok bool
		if err := chromedp.Run(ctx, chromedp.Evaluate(expr, &ok)); err != nil {
			return err
		}
		if ok {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("still false after %s: %s", within, expr)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func TestAskAumBusyHoldsSendInBrowser(t *testing.T) {
	chrome := needChrome(t)
	srv, asked := busyStandIn(t)
	allocCtx, cancelAlloc := chromeAllocator(context.Background(), chrome)
	defer cancelAlloc()
	bctx, cancel := newChrome(t, allocCtx)
	defer cancel()
	bctx, cancelT := context.WithTimeout(bctx, 90*time.Second)
	defer cancelT()

	t.Run("command bar", func(t *testing.T) {
		atomic.StoreInt64(asked, 0)
		const (
			send  = `document.querySelector(".ak-send")`
			again = `document.querySelector(".ak-again")`
		)
		if err := chromedp.Run(bctx,
			chromedp.Navigate(srv.URL+"/bar"),
			chromedp.WaitVisible(`textarea`, chromedp.ByQuery),
			chromedp.Evaluate(`document.querySelector("textarea").value = "sold 2 rice"; `+send+`.click(); true`, nil),
		); err != nil {
			t.Fatal(err)
		}
		if err := waitTrue(bctx, send+`.disabled && /^Wait \d+ s$/.test(`+send+`.textContent)`, 5*time.Second); err != nil {
			t.Fatal(err)
		}
		held := time.Now()
		var state struct {
			AgainDisabled bool   `json:"againDisabled"`
			AgainText     string `json:"againText"`
			Message       string `json:"message"`
		}
		if err := chromedp.Run(bctx, chromedp.Evaluate(`({againDisabled: `+again+`.disabled, againText: `+again+`.textContent,
			message: document.querySelector(".ak-result").textContent})`, &state)); err != nil {
			t.Fatal(err)
		}
		if !state.AgainDisabled || !strings.HasPrefix(state.AgainText, "Try again in ") {
			t.Fatalf("Try again during the wait: disabled=%v text=%q", state.AgainDisabled, state.AgainText)
		}
		if !strings.Contains(state.Message, "try again in about") {
			t.Fatalf("message %q does not say when to try again", state.Message)
		}
		// Every way to resend while held: Enter, the form and Try again.
		if err := chromedp.Run(bctx, chromedp.Evaluate(`(() => {
			const ta = document.querySelector("textarea");
			ta.dispatchEvent(new KeyboardEvent("keydown", {key: "Enter", bubbles: true, cancelable: true}));
			document.querySelector("form").requestSubmit();
			`+again+`.dispatchEvent(new MouseEvent("click", {bubbles: true}));
			return true;
		})()`, nil)); err != nil {
			t.Fatal(err)
		}
		time.Sleep(300 * time.Millisecond)
		if n := atomic.LoadInt64(asked); n != 1 {
			t.Fatalf("questions sent while Send was held = %d, want 1", n)
		}
		if err := waitTrue(bctx, `!`+send+`.disabled && `+send+`.textContent === "Send" && !`+again+`.disabled`, time.Duration(busyWaitSeconds+3)*time.Second); err != nil {
			t.Fatal(err)
		}
		if d := time.Since(held); d < time.Duration(busyWaitSeconds-1)*time.Second {
			t.Fatalf("Send came back after %s, want about %d s", d, busyWaitSeconds)
		}
		if err := chromedp.Run(bctx, chromedp.Evaluate(send+`.click(); true`, nil)); err != nil {
			t.Fatal(err)
		}
		if err := waitTrue(bctx, send+`.disabled`, 5*time.Second); err != nil {
			t.Fatal(err)
		}
		// Send turns off on the click, before the request reaches the
		// stand-in, so wait for the question to arrive (#1278).
		waitAsked(t, asked, 2, 5*time.Second)
	})

	t.Run("floating Aum, public", func(t *testing.T) {
		atomic.StoreInt64(asked, 0)
		const (
			root = `document.querySelector("aum-guide").shadowRoot`
			send = root + `.getElementById("send")`
		)
		if err := chromedp.Run(bctx, chromedp.Navigate(srv.URL+"/guide")); err != nil {
			t.Fatal(err)
		}
		if err := waitTrue(bctx, `!!document.querySelector("aum-guide")?.shadowRoot?.getElementById("open")`, 10*time.Second); err != nil {
			t.Fatal(err)
		}
		if err := chromedp.Run(bctx, chromedp.Evaluate(`(() => {
			document.activeElement?.blur?.();
			const r = `+root+`;
			r.getElementById("open").click();
			r.getElementById("q").value = "can I record Zelle payments?";
			r.getElementById("send").click();
			return true;
		})()`, nil)); err != nil {
			t.Fatal(err)
		}
		if err := waitTrue(bctx, send+`.disabled && /available in \d+ seconds/.test(`+send+`.getAttribute("aria-label"))`, 5*time.Second); err != nil {
			t.Fatal(err)
		}
		held := time.Now()
		var logText string
		if err := chromedp.Run(bctx, chromedp.Evaluate(root+`.getElementById("log").textContent`, &logText)); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(logText, "try again in about") {
			t.Fatalf("log %q does not say when to try again", logText)
		}
		// Enter and the form while held.
		if err := chromedp.Run(bctx, chromedp.Evaluate(`(() => {
			const r = `+root+`;
			const q = r.getElementById("q");
			q.value = "again?";
			q.dispatchEvent(new KeyboardEvent("keydown", {key: "Enter", bubbles: true, cancelable: true}));
			r.querySelector("form").requestSubmit();
			return true;
		})()`, nil)); err != nil {
			t.Fatal(err)
		}
		time.Sleep(300 * time.Millisecond)
		if n := atomic.LoadInt64(asked); n != 1 {
			t.Fatalf("questions sent while Send was held = %d, want 1", n)
		}
		if err := waitTrue(bctx, `!`+send+`.disabled && `+send+`.getAttribute("aria-label") === "Send"`, time.Duration(busyWaitSeconds+3)*time.Second); err != nil {
			t.Fatal(err)
		}
		if d := time.Since(held); d < time.Duration(busyWaitSeconds-1)*time.Second {
			t.Fatalf("Send came back after %s, want about %d s", d, busyWaitSeconds)
		}
		if err := chromedp.Run(bctx, chromedp.Evaluate(`(() => {
			const r = `+root+`;
			r.getElementById("q").value = "and now?";
			r.querySelector("form").requestSubmit();
			return true;
		})()`, nil)); err != nil {
			t.Fatal(err)
		}
		waitAsked(t, asked, 2, 5*time.Second)
	})
}

// waitAsked waits until the stand-in has received want questions, then
// checks that no more arrive shortly after, so a duplicate send still fails.
func waitAsked(t *testing.T, asked *int64, want int64, within time.Duration) {
	t.Helper()
	deadline := time.Now().Add(within)
	for atomic.LoadInt64(asked) < want {
		if time.Now().After(deadline) {
			t.Fatalf("questions after the wait = %d, want %d", atomic.LoadInt64(asked), want)
		}
		time.Sleep(50 * time.Millisecond)
	}
	time.Sleep(200 * time.Millisecond)
	if n := atomic.LoadInt64(asked); n != want {
		t.Fatalf("questions after the wait = %d, want %d", n, want)
	}
}
