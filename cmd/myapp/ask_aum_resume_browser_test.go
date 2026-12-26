package main

// Browser test for #904 (D02-06): Ask Aum keeps the conversation when the
// person moves to another page, never shows it to another account on the
// same device, forgets it on sign-out or Clear, and hands a public-page
// conversation into the signed-in one only after a sign-in started from
// that browser, on the page that sign-in lands on. Store devices (staff PIN
// sessions, no scope) keep nothing. It drives the real ask-aum.js against stand-in pages, so it
// needs Chrome but no database or model.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
)

func resumeStandIn(t *testing.T) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.Handle("/static/", http.StripPrefix("/static/", http.FileServer(http.Dir("../../api/static"))))
	page := func(w http.ResponseWriter, body string) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprintf(w, "<!doctype html><html><head><meta charset=utf-8><title>resume</title></head><body><main>%s</main></body></html>", body)
	}
	mux.HandleFunc("POST /answer", func(w http.ResponseWriter, r *http.Request) {
		var in struct{ Text string }
		_ = json.NewDecoder(r.Body).Decode(&in)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"kind": "answer", "message": "Answer to: " + in.Text,
			"links": []map[string]string{{"label": "Orders", "href": "/orders"}},
		})
	})
	mux.HandleFunc("POST /fail", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"kind":"error","message":"Something went wrong on our side. Try again."}`)
	})
	mux.HandleFunc("GET /wsfail/{scope}", func(w http.ResponseWriter, r *http.Request) {
		page(w, `<p>Workspace</p><script src="/static/js/ask-aum.js" data-mode="workspace" data-endpoint="/fail" data-scope="`+r.PathValue("scope")+`"></script>`)
	})
	// A signed-in page for one person in one business.
	mux.HandleFunc("GET /ws/{scope}", func(w http.ResponseWriter, r *http.Request) {
		page(w, `<p>Workspace</p><form method="post" action="/auth/logout"><button id="signout">Sign out</button></form>
<script src="/static/js/ask-aum.js" data-mode="workspace" data-endpoint="/answer" data-scope="`+r.PathValue("scope")+`"></script>`)
	})
	// A public page with the sign-in form.
	mux.HandleFunc("GET /pub", func(w http.ResponseWriter, r *http.Request) {
		page(w, `<p>Public</p><form method="post" action="/auth/start"><input name="email" value="a@example.test"><button id="signin">Send link</button></form>
<script src="/static/js/ask-aum.js" data-mode="public" data-endpoint="/answer"></script>`)
	})
	mux.HandleFunc("POST /auth/start", func(w http.ResponseWriter, r *http.Request) { page(w, "<h1>Check your email</h1>") })
	// The page a sign-in link opens (public, like auth_verify.html): sending
	// it signs in and lands on the page in "to", or shows an error page.
	mux.HandleFunc("GET /verify", func(w http.ResponseWriter, r *http.Request) {
		page(w, `<form method="post" action="/auth/verify"><input type="hidden" name="to" value="`+r.URL.Query().Get("to")+`"><button id="continue">Continue</button></form>
<script src="/static/js/ask-aum.js" data-mode="public" data-endpoint="/answer"></script>`)
	})
	mux.HandleFunc("POST /auth/verify", func(w http.ResponseWriter, r *http.Request) {
		if to := r.FormValue("to"); strings.HasPrefix(to, "/ws/") {
			http.Redirect(w, r, to, http.StatusSeeOther)
			return
		}
		page(w, `<h1>Unable to sign in</h1><script src="/static/js/ask-aum.js" data-mode="public" data-endpoint="/answer"></script>`)
	})
	// A store device page: staff PIN sessions render Aum with no scope.
	mux.HandleFunc("GET /store", func(w http.ResponseWriter, r *http.Request) {
		page(w, `<p>My Day</p><script src="/static/js/ask-aum.js" data-mode="workspace" data-endpoint="/answer" data-scope=""></script>`)
	})
	mux.HandleFunc("POST /auth/logout", func(w http.ResponseWriter, r *http.Request) { page(w, "<h1>Signed out</h1>") })
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func TestAskAumResumesConversationInBrowser(t *testing.T) {
	chrome := needChrome(t)
	srv := resumeStandIn(t)
	allocCtx, cancelAlloc := chromeAllocator(context.Background(), chrome)
	defer cancelAlloc()
	bctx, cancel := newChrome(t, allocCtx)
	defer cancel()
	bctx, cancelT := context.WithTimeout(bctx, 120*time.Second)
	defer cancelT()

	const root = `document.querySelector("aum-guide").shadowRoot`
	run := func(t *testing.T, actions ...chromedp.Action) {
		t.Helper()
		if err := chromedp.Run(bctx, actions...); err != nil {
			t.Fatal(err)
		}
	}
	visit := func(t *testing.T, path string) {
		t.Helper()
		run(t, chromedp.Navigate(srv.URL+path))
		if err := waitTrue(bctx, `!!document.querySelector("aum-guide")?.shadowRoot?.getElementById("open")`, 10*time.Second); err != nil {
			t.Fatal(err)
		}
	}
	// logText opens Aum and returns what its conversation shows.
	logText := func(t *testing.T) string {
		t.Helper()
		var got string
		run(t, chromedp.Evaluate(`(() => { const r = `+root+`; r.getElementById("open").click(); return r.getElementById("log").textContent; })()`, &got))
		return got
	}
	ask := func(t *testing.T, text string) {
		t.Helper()
		run(t, chromedp.Evaluate(fmt.Sprintf(`(() => { const r = %s; if (!r.querySelector("dialog").open) r.getElementById("open").click();
			r.getElementById("q").value = %q; r.getElementById("send").click(); return true; })()`, root, text), nil))
		if err := waitTrue(bctx, fmt.Sprintf(`%s.getElementById("log").textContent.includes(%q)`, root, "Answer to: "+text), 10*time.Second); err != nil {
			t.Fatal(err)
		}
	}
	storedKeys := func(t *testing.T) string {
		t.Helper()
		var got string
		run(t, chromedp.Evaluate(`[...Object.keys(sessionStorage), ...Object.keys(localStorage)].filter(k => k.startsWith("aum.chat.")).sort().join(",")`, &got))
		return got
	}
	// Listen before submitting so the next assertion runs in the new
	// document, not the execution context being torn down (#1759).
	submitAndNavigate := func(t *testing.T, id string) {
		t.Helper()
		if _, err := chromedp.RunResponse(bctx, chromedp.Evaluate(`document.getElementById("`+id+`").closest("form").requestSubmit(); true`, nil)); err != nil {
			t.Fatal(err)
		}
	}
	submit := func(t *testing.T, id, wait string) {
		t.Helper()
		submitAndNavigate(t, id)
		if err := waitTrue(bctx, `document.querySelector("h1")?.textContent === "`+wait+`"`, 10*time.Second); err != nil {
			t.Fatal(err)
		}
	}
	// signIn opens the sign-in link page and continues, landing on "to".
	signIn := func(t *testing.T, to string) {
		t.Helper()
		visit(t, "/verify?to="+to)
		submitAndNavigate(t, "continue")
		if err := waitTrue(bctx, `location.pathname === "`+to+`" && !!document.querySelector("aum-guide")?.shadowRoot?.getElementById("open")`, 10*time.Second); err != nil {
			t.Fatal(err)
		}
	}
	reset := func(t *testing.T) {
		t.Helper()
		visit(t, "/pub")
		run(t, chromedp.Evaluate(`sessionStorage.clear(); localStorage.clear(); true`, nil))
	}

	t.Run("follows the person to the next page", func(t *testing.T) {
		reset(t)
		visit(t, "/ws/w1u1")
		ask(t, "how many orders today")
		visit(t, "/ws/w1u1")
		var note string
		run(t, chromedp.Evaluate(root+`.getElementById("privacy").textContent`, &note))
		if !strings.Contains(note, "stays in this browser tab") {
			t.Fatalf("the note %q should say the conversation stays in this tab", note)
		}
		got := logText(t)
		for _, want := range []string{"how many orders today", "Answer to: how many orders today", "Orders"} {
			if !strings.Contains(got, want) {
				t.Fatalf("after a page change the conversation shows %q, want it to contain %q", got, want)
			}
		}
		visit(t, "/pub")
		run(t, chromedp.Evaluate(root+`.getElementById("privacy").textContent`, &note))
		if strings.Contains(note, "stays in this browser tab") {
			t.Fatalf("a public page must not promise tab-only keeping: %q", note)
		}
	})

	t.Run("a problem message is not carried to the next page", func(t *testing.T) {
		visit(t, "/wsfail/w8u8")
		run(t, chromedp.Evaluate(`(() => { const r = `+root+`; r.getElementById("open").click();
			r.getElementById("q").value = "sold 2 rice"; r.getElementById("send").click(); return true; })()`, nil))
		if err := waitTrue(bctx, root+`.querySelectorAll("#log p.bad").length > 0`, 10*time.Second); err != nil {
			t.Fatal(err)
		}
		visit(t, "/ws/w8u8")
		if got := logText(t); !strings.Contains(got, "sold 2 rice") || strings.Contains(got, "went wrong") {
			t.Fatalf("after a page change the conversation shows %q; want the question and no problem message", got)
		}
	})

	t.Run("another account on this device never sees it", func(t *testing.T) {
		visit(t, "/ws/w1u2")
		if got := logText(t); got != "" {
			t.Fatalf("another person's page shows %q", got)
		}
		if got := storedKeys(t); strings.Contains(got, "w1u1") {
			t.Fatalf("the first person's conversation is still stored: %s", got)
		}
	})

	t.Run("Clear forgets it", func(t *testing.T) {
		visit(t, "/ws/w1u2")
		ask(t, "stock of rice")
		run(t, chromedp.Evaluate(root+`.getElementById("clear").click(); true`, nil))
		visit(t, "/ws/w1u2")
		if got := logText(t); got != "" {
			t.Fatalf("after Clear the conversation shows %q", got)
		}
	})

	t.Run("Clear on a public page also drops a waiting sign-in copy", func(t *testing.T) {
		reset(t)
		visit(t, "/pub")
		ask(t, "what does it cost")
		submit(t, "signin", "Check your email")
		visit(t, "/pub")
		run(t, chromedp.Evaluate(`(() => { const r = `+root+`; r.getElementById("open").click(); r.getElementById("clear").click(); return true; })()`, nil))
		if keys := storedKeys(t); strings.Contains(keys, "handoff") {
			t.Fatalf("Clear left the sign-in copy: %s", keys)
		}
	})

	t.Run("sign-out forgets it", func(t *testing.T) {
		visit(t, "/ws/w5u5")
		ask(t, "profit this week")
		submit(t, "signout", "Signed out")
		if got := storedKeys(t); got != "" {
			t.Fatalf("after sign-out these are still stored: %s", got)
		}
	})

	t.Run("public conversation follows a sign-in started here, once", func(t *testing.T) {
		reset(t)
		visit(t, "/pub")
		ask(t, "what does it cost")
		submit(t, "signin", "Check your email")
		signIn(t, "/ws/w2u9")
		got := logText(t)
		if !strings.Contains(got, "what does it cost") || !strings.Contains(got, "signed in now") {
			t.Fatalf("after signing in the conversation shows %q", got)
		}
		if keys := storedKeys(t); strings.Contains(keys, "handoff") {
			t.Fatalf("the handoff copy must be used once and removed: %s", keys)
		}
		// Another account later in this browser gets nothing.
		visit(t, "/ws/w3u3")
		if got := logText(t); got != "" {
			t.Fatalf("a later account sees %q", got)
		}
	})

	t.Run("a later sign-in on a shared device doesn't take an earlier person's conversation", func(t *testing.T) {
		reset(t)
		visit(t, "/pub")
		ask(t, "do you sell gift cards")
		submit(t, "signin", "Check your email") // person A starts a sign-in and walks away
		// Person B, in a new tab (empty tab storage), starts their own.
		visit(t, "/pub")
		run(t, chromedp.Evaluate(`sessionStorage.clear(); true`, nil))
		visit(t, "/pub")
		submit(t, "signin", "Check your email")
		if keys := storedKeys(t); strings.Contains(keys, "handoff") {
			t.Fatalf("B's sign-in left A's handoff in place: %s", keys)
		}
		visit(t, "/ws/w9u9")
		if got := logText(t); got != "" {
			t.Fatalf("B's account shows A's conversation: %q", got)
		}
	})

	t.Run("no handoff without a sign-in started here", func(t *testing.T) {
		reset(t)
		visit(t, "/pub")
		ask(t, "do you do payroll")
		visit(t, "/ws/w4u4")
		if got := logText(t); got != "" {
			t.Fatalf("a public conversation reached a signed-in page without a sign-in: %q", got)
		}
	})

	t.Run("an account that was already signed in doesn't take a handoff", func(t *testing.T) {
		reset(t)
		visit(t, "/pub")
		ask(t, "is my data safe")
		submit(t, "signin", "Check your email") // A starts a sign-in and leaves it
		// B, already signed in, opens a workspace page (no sign-in landed here).
		visit(t, "/ws/w7u7")
		if got := logText(t); got != "" {
			t.Fatalf("an already-signed-in account shows A's conversation: %q", got)
		}
		if keys := storedKeys(t); strings.Contains(keys, "handoff") {
			t.Fatalf("the handoff must be deleted unused: %s", keys)
		}
	})

	t.Run("a failed sign-in link doesn't let the next page take a handoff", func(t *testing.T) {
		reset(t)
		visit(t, "/pub")
		ask(t, "can I import products")
		submit(t, "signin", "Check your email")
		visit(t, "/verify?to=bad")
		submit(t, "continue", "Unable to sign in")
		visit(t, "/ws/w7u7") // the device's usual, already signed-in account
		if got := logText(t); got != "" {
			t.Fatalf("after a failed sign-in another account shows %q", got)
		}
		if keys := storedKeys(t); strings.Contains(keys, "handoff") {
			t.Fatalf("the handoff must be deleted unused: %s", keys)
		}
	})

	t.Run("staff on a store device keep nothing and take no handoff", func(t *testing.T) {
		reset(t)
		visit(t, "/store") // staff member A
		ask(t, "order for table four")
		if keys := storedKeys(t); keys != "" {
			t.Fatalf("a store device kept: %s", keys)
		}
		visit(t, "/store") // staff member B, same tab, no sign-out between
		if got := logText(t); got != "" {
			t.Fatalf("the next staff member sees %q", got)
		}
		// Even right after a sign-in mark, a store page adopts nothing.
		run(t, chromedp.Evaluate(`localStorage.setItem("aum.chat.handoff", JSON.stringify({at: Date.now(), items: [{t: "visitor question", c: "me"}]}));
			sessionStorage.setItem("aum.landing", String(Date.now())); true`, nil))
		visit(t, "/store")
		if got := logText(t); got != "" {
			t.Fatalf("a store page adopted a handoff: %q", got)
		}
		if keys := storedKeys(t); keys != "" {
			t.Fatalf("a store page must delete the handoff: %s", keys)
		}
	})

	t.Run("an old handoff is not used", func(t *testing.T) {
		reset(t)
		run(t, chromedp.Evaluate(`localStorage.setItem("aum.chat.handoff", JSON.stringify({at: Date.now() - 31*60*1000, items: [{t: "old question", c: "me"}]})); true`, nil))
		visit(t, "/ws/w6u6")
		if got := logText(t); got != "" {
			t.Fatalf("a handoff older than 30 minutes was used: %q", got)
		}
		if keys := storedKeys(t); strings.Contains(keys, "handoff") {
			t.Fatalf("an expired handoff must be removed: %s", keys)
		}
	})
}
