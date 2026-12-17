package main

// Browser test for #906 (D02-08): when Aum is unavailable, capped or
// erroring, both Ask Aum pages show a plain message in their live region,
// never a raw error or nothing, and offer Try again only when it can help.
// It drives the real assistant.js (signed-in command bar) and ask-aum.js
// (floating Aum) against stand-in endpoints, so it needs Chrome but no
// database or model. Runs when Chrome is installed; in CI it must run.

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
)

// rawDetail is what a broken server or proxy might send; it must never
// reach the person.
const rawDetail = "panic: runtime error: pgx conn refused 10.0.0.7"

type askState struct {
	name  string
	reply func(w http.ResponseWriter, r *http.Request)
	want  string // part of the message the person sees
	retry bool   // command bar offers Try again
}

func jsonReply(status int, body string) func(http.ResponseWriter, *http.Request) {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		fmt.Fprint(w, body)
	}
}

var askStates = []askState{
	{"cap reached", jsonReply(http.StatusOK, `{"kind":"error","message":"This business has used its AI allowance for this month, so Aum is paused until the 1st. Everything you do by hand keeps working."}`),
		"used its AI allowance", false},
	{"setup problem", jsonReply(http.StatusOK, `{"kind":"error","message":"Aum can't answer right now because of a setup problem on our side. Our team has been told; trying again won't help yet.","retry":false}`),
		"setup problem", false},
	{"unavailable", jsonReply(http.StatusOK, `{"kind":"error","message":"The assistant is not available right now. Try again in a moment.","retry":true}`),
		"not available right now", true},
	{"server fault", func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, rawDetail, http.StatusInternalServerError)
	}, "Something went wrong on our side", true},
	{"error without words", jsonReply(http.StatusServiceUnavailable, `{"kind":"error","detail":"`+rawDetail+`"}`),
		"Something went wrong on our side", true},
	{"signed out", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
	}, "sign-in has ended", false},
	{"connection dropped", func(w http.ResponseWriter, r *http.Request) {
		conn, _, err := http.NewResponseController(w).Hijack()
		if err == nil {
			conn.Close()
		}
	}, "No connection", true},
}

func askStatesStandIn(t *testing.T) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.Handle("/static/", http.StripPrefix("/static/", http.FileServer(http.Dir("../../api/static"))))
	for i, s := range askStates {
		mux.HandleFunc(fmt.Sprintf("POST /state/%d", i), s.reply)
	}
	page := func(w http.ResponseWriter, body string) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprintf(w, "<!doctype html><html><head><meta charset=utf-8><title>states</title></head><body><main>%s</main></body></html>", body)
	}
	mux.HandleFunc("GET /login", func(w http.ResponseWriter, r *http.Request) { page(w, "<h1>Sign in</h1>") })
	// The command bar's markup, as partials/assistant_bar.html gives it.
	mux.HandleFunc("GET /bar/{i}", func(w http.ResponseWriter, r *http.Request) {
		page(w, `<section data-assistant data-endpoint="/state/`+r.PathValue("i")+`">
  <form><textarea aria-label="Ask Aum"></textarea><button class="ak-btn ak-send">Send</button></form>
  <div class="ak-result" aria-live="polite" tabindex="-1"></div>
</section><script src="/static/js/assistant.js"></script>`)
	})
	mux.HandleFunc("GET /guide/{i}", func(w http.ResponseWriter, r *http.Request) {
		page(w, `<p>Public page</p><script src="/static/js/ask-aum.js" data-mode="public" data-endpoint="/state/`+r.PathValue("i")+`"></script>`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func TestAskAumStatesInBrowser(t *testing.T) {
	chrome := needChrome(t)
	srv := askStatesStandIn(t)
	allocCtx, cancelAlloc := chromeAllocator(t.Context(), chrome)
	defer cancelAlloc()
	bctx, cancel := newChrome(t, allocCtx)
	defer cancel()

	for i, s := range askStates {
		t.Run("command bar/"+s.name, func(t *testing.T) {
			if err := chromedp.Run(bctx,
				chromedp.Navigate(fmt.Sprintf("%s/bar/%d", srv.URL, i)),
				chromedp.WaitVisible(`textarea`, chromedp.ByQuery),
				chromedp.Evaluate(`document.querySelector("textarea").value = "sold 2 rice"; document.querySelector(".ak-send").click(); true`, nil),
			); err != nil {
				t.Fatal(err)
			}
			if err := waitTrue(bctx, `(() => { const o = document.querySelector(".ak-result");
				return !document.querySelector(".ak-send").disabled && o.textContent !== "" && !o.textContent.includes("Working on it"); })()`, 10*time.Second); err != nil {
				t.Fatal(err)
			}
			var got struct {
				Message string `json:"message"`
				Live    string `json:"live"`
				Again   bool   `json:"again"`
				Words   string `json:"words"`
				Bad     bool   `json:"bad"`
			}
			if err := chromedp.Run(bctx, chromedp.Evaluate(`(() => { const o = document.querySelector(".ak-result");
				return {message: o.textContent, live: o.getAttribute("aria-live"), again: !!o.querySelector(".ak-again"),
					words: document.querySelector("textarea").value, bad: o.classList.contains("ak-bad")}; })()`, &got)); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(got.Message, s.want) || strings.Contains(got.Message, "panic") || strings.Contains(got.Message, "{") {
				t.Fatalf("message %q, want it to contain %q and no raw error", got.Message, s.want)
			}
			if got.Live != "polite" || !got.Bad {
				t.Fatalf("message must be announced (aria-live=%q) and marked as a problem (bad=%v)", got.Live, got.Bad)
			}
			if got.Again != s.retry {
				t.Fatalf("Try again shown = %v, want %v", got.Again, s.retry)
			}
			if got.Words != "sold 2 rice" {
				t.Fatalf("the person's words were lost: %q", got.Words)
			}
		})
	}

	const root = `document.querySelector("aum-guide").shadowRoot`
	for i, s := range askStates {
		t.Run("floating Aum/"+s.name, func(t *testing.T) {
			if err := chromedp.Run(bctx, chromedp.Navigate(fmt.Sprintf("%s/guide/%d", srv.URL, i))); err != nil {
				t.Fatal(err)
			}
			if err := waitTrue(bctx, `!!document.querySelector("aum-guide")?.shadowRoot?.getElementById("open")`, 10*time.Second); err != nil {
				t.Fatal(err)
			}
			if err := chromedp.Run(bctx, chromedp.Evaluate(`(() => {
				const r = `+root+`;
				r.getElementById("open").click();
				r.getElementById("q").value = "are you open today?";
				r.getElementById("send").click();
				return true;
			})()`, nil)); err != nil {
				t.Fatal(err)
			}
			if err := waitTrue(bctx, root+`.querySelectorAll("#log p.bad").length > 0`, 10*time.Second); err != nil {
				t.Fatal(err)
			}
			var got struct {
				Message string `json:"message"`
				Live    string `json:"live"`
			}
			if err := chromedp.Run(bctx, chromedp.Evaluate(`(() => { const l = `+root+`.getElementById("log");
				const bad = l.querySelectorAll("p.bad");
				return {message: bad[bad.length - 1].textContent, live: l.getAttribute("aria-live")}; })()`, &got)); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(got.Message, s.want) || strings.Contains(got.Message, "panic") || strings.Contains(got.Message, "{") {
				t.Fatalf("message %q, want it to contain %q and no raw error", got.Message, s.want)
			}
			if got.Live != "polite" {
				t.Fatalf("log must be a polite live region, aria-live=%q", got.Live)
			}
		})
	}
}
