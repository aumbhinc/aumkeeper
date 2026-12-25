package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
)

// A field draft that ran out of time (504) says Aum can't be reached; it does
// not ask for more words, which would be another paid request (#1659). Other
// failures keep their message, and the owner's own words always stay. It
// drives the real ask-aum.js against a stand-in for POST /assistant/guide.
func TestAumSlowDraftMessageInBrowser(t *testing.T) {
	chrome := needChrome(t)
	const (
		slow = "Aum can't reach AI right now. You can still type or dictate."
		more = "I need a little more to go on. Say what it's for, or type it yourself."
	)
	var status, asked atomic.Int64
	mux := http.NewServeMux()
	mux.Handle("/static/", http.StripPrefix("/static/", http.FileServer(http.Dir("../../api/static"))))
	mux.HandleFunc("POST /assistant/guide", func(w http.ResponseWriter, _ *http.Request) {
		asked.Add(1)
		if s := int(status.Load()); s != http.StatusOK {
			http.Error(w, "Guide failed", s)
		} // else 200 with no words: the model had too little to go on
	})
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, `<!doctype html><title>draft</title><main><label for="note">Note</label><textarea id="note"></textarea></main>
<script src="/static/js/ask-aum.js" data-mode="workspace" data-ai="true" data-endpoint="/ask"></script>`)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	allocCtx, cancelAlloc := chromeAllocator(context.Background(), chrome)
	defer cancelAlloc()
	ctx, cancel := newChrome(t, allocCtx)
	defer cancel()
	ctx, cancelT := context.WithTimeout(ctx, 90*time.Second)
	defer cancelT()

	const root = `document.querySelector("aum-guide").shadowRoot`
	for _, tc := range []struct {
		name   string
		status int64
		want   string
	}{
		{"too slow", http.StatusGatewayTimeout, slow},
		{"quick provider error", http.StatusServiceUnavailable, more},
		{"too little to go on", http.StatusOK, more},
	} {
		t.Run(tc.name, func(t *testing.T) {
			status.Store(tc.status)
			asked.Store(0)
			if err := chromedp.Run(ctx, chromedp.Navigate(srv.URL)); err != nil {
				t.Fatal(err)
			}
			if err := waitTrue(ctx, `!!document.querySelector("aum-guide")?.shadowRoot?.getElementById("open")`, 10*time.Second); err != nil {
				t.Fatal(err)
			}
			if err := chromedp.Run(ctx,
				chromedp.SendKeys(`#note`, "Call Sam on Friday", chromedp.ByQuery),
				chromedp.Evaluate(`(() => {
					const r = `+root+`;
					r.getElementById("open").click();
					r.getElementById("q").value = "make it polite";
					r.getElementById("send").click();
					return true;
				})()`, nil),
			); err != nil {
				t.Fatal(err)
			}
			// The owner's line, then Aum's answer in place of "…".
			if err := waitTrue(ctx, `(() => { const p = `+root+`.querySelectorAll("#log p");
				return p.length > 1 && p[p.length - 1].textContent !== "…" && !p[p.length - 1].classList.contains("me"); })()`, 10*time.Second); err != nil {
				t.Fatal(err)
			}
			var got struct {
				Log   string `json:"log"`
				Last  string `json:"last"`
				Field string `json:"field"`
				Draft bool   `json:"draft"`
			}
			if err := chromedp.Run(ctx, chromedp.Evaluate(`(() => { const r = `+root+`, p = r.querySelectorAll("#log p");
				return {log: r.getElementById("log").textContent, last: p[p.length - 1].textContent,
					field: document.getElementById("note").value, draft: !r.getElementById("draft").hidden}; })()`, &got)); err != nil {
				t.Fatal(err)
			}
			if got.Last != tc.want {
				t.Errorf("message %q, want %q", got.Last, tc.want)
			}
			if tc.want == slow && strings.Contains(got.Log, "more to go on") {
				t.Errorf("a slow draft asked for more words: %q", got.Log)
			}
			if got.Field != "Call Sam on Friday" || got.Draft {
				t.Errorf("field %q (suggestion shown: %v), want the owner's words untouched", got.Field, got.Draft)
			}
			if n := asked.Load(); n != 1 {
				t.Errorf("drafts asked for = %d, want 1", n)
			}
		})
	}
}
