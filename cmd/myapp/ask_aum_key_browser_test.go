package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
)

// The Aum button sends one key per question: the same one when a question
// that got no answer is repeated soon after, a new one otherwise (#1583).
func TestAumButtonRepeatsAQuestionWithTheSameKey(t *testing.T) {
	chrome := needChrome(t)
	var mu sync.Mutex
	var keys []string
	mux := http.NewServeMux()
	mux.Handle("/static/", http.StripPrefix("/static/", http.FileServer(http.Dir("../../api/static"))))
	mux.HandleFunc("/ask", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		keys = append(keys, r.Header.Get("Idempotency-Key"))
		n := len(keys)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if n == 1 || n == 4 { // no usable answer
			fmt.Fprint(w, `{"kind":"error","message":"Not now."}`)
			return
		}
		fmt.Fprint(w, `{"kind":"answer","message":"Twelve."}`)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, `<!doctype html><title>key</title><main>x</main><script src="/static/js/ask-aum.js" data-mode="public" data-endpoint="/ask"></script>`)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	allocCtx, cancelAlloc := chromeAllocator(context.Background(), chrome)
	defer cancelAlloc()
	ctx, cancel := newChrome(t, allocCtx)
	defer cancel()
	ctx, cancelT := context.WithTimeout(ctx, 60*time.Second)
	defer cancelT()

	if err := chromedp.Run(ctx, chromedp.Navigate(srv.URL)); err != nil {
		t.Fatal(err)
	}
	if err := waitTrue(ctx, `!!document.querySelector("aum-guide")?.shadowRoot?.getElementById("open")`, 10*time.Second); err != nil {
		t.Fatal(err)
	}
	ask := func(n int, text string) {
		t.Helper()
		if err := chromedp.Run(ctx, chromedp.Evaluate(fmt.Sprintf(`(() => {
			const r = document.querySelector("aum-guide").shadowRoot;
			r.getElementById("open").click();
			r.getElementById("q").value = %q;
			r.querySelector("form").requestSubmit();
			return true;
		})()`, text), nil)); err != nil {
			t.Fatal(err)
		}
		for end := time.Now().Add(10 * time.Second); ; time.Sleep(30 * time.Millisecond) {
			mu.Lock()
			got := len(keys)
			mu.Unlock()
			if got == n {
				break
			}
			if time.Now().After(end) {
				t.Fatalf("question %d never arrived (%d did)", n, got)
			}
		}
		time.Sleep(200 * time.Millisecond) // the answer is shown
	}
	ask(1, "how many?") // fails
	ask(2, "how many?") // repeated: the same key
	ask(3, "how many?") // answered before: a new question
	ask(4, "how much?") // fails
	if err := chromedp.Run(ctx, chromedp.Evaluate(`{ const now = Date.now; Date.now = () => now() + 121000; }`, nil)); err != nil {
		t.Fatal(err)
	}
	ask(5, "how much?") // too long ago to repeat an old answer
	mu.Lock()
	defer mu.Unlock()
	if len(keys[0]) < 8 || keys[1] != keys[0] || keys[2] == keys[1] || keys[3] == keys[2] || keys[4] == keys[3] {
		t.Fatalf("keys = %q", keys)
	}
}
