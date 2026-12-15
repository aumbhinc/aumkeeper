package main

// Browser test for #761: in a real browser, a workspace on Free (past its
// complimentary month) is not offered Aum drafting, and the 402 the server
// gives for POST /assistant/guide leaves the page working. A workspace in its
// first month is offered it. Runs when TEST_DATABASE_URL is set and Chrome is
// installed; otherwise it is skipped.

import (
	"context"
	"net"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"aumkeeper/api/handlers"
	"aumkeeper/db"
	"aumkeeper/internal/assistant"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"

	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/cdproto/network"
	cdpruntime "github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/chromedp"
)

const (
	freeDataAI = `document.querySelector('script[src*="ask-aum.js"]').dataset.ai`
	aumReady   = `!!document.querySelector("aum-guide")?.shadowRoot?.getElementById("open")`
	// focusReason puts a text field on the page, focuses it and opens Aum for
	// it; the result is the drafting buttons Aum offers the person.
	focusReason = `(() => {
	  let ta = document.getElementById("t761");
	  if (!ta) { ta = document.createElement("textarea"); ta.id = "t761"; ta.setAttribute("aria-label", "Reason"); document.querySelector("main").append(ta); }
	  ta.blur(); ta.focus();
	  const r = document.querySelector("aum-guide").shadowRoot;
	  r.getElementById("open").click();
	  return [...r.querySelectorAll("#jobs button")].map((b) => b.textContent);
	})()`
	// guideRequest is what ask-aum.js sends to draft a field.
	guideRequest = `fetch("/assistant/guide", {method: "POST", credentials: "same-origin",
	  headers: {"Content-Type": "application/json", Accept: "application/json, text/plain"},
	  body: JSON.stringify({question: "Field: Reason.\nCurrent value: (empty)\nRequest: Write a good value for this field.", draft: true})}).then((r) => r.status)`
	// freshScript loads ask-aum.js again with drafting on, as a page would
	// for a workspace that still has it, so the script's own 402 path runs.
	freshScript = `(() => {
	  const old = document.querySelector('script[src*="ask-aum.js"]');
	  document.querySelector("aum-guide").remove();
	  const s = document.createElement("script");
	  s.src = old.src; s.dataset.mode = "workspace"; s.dataset.ai = "true"; s.dataset.endpoint = old.dataset.endpoint || "";
	  document.head.append(s);
	  return true;
	})()`
	aumLog = `document.querySelector("aum-guide").shadowRoot.getElementById("log").textContent`
)

func TestFreeWorkspaceIsNotOfferedDraftingInBrowser(t *testing.T) {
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
	t.Setenv("ANTHROPIC_API_KEY", "test-not-used")
	t.Setenv("AUM_GUIDE", "")
	old := newAssistantModel
	newAssistantModel = func() assistant.Interpreter { return scriptedModel{} }
	t.Cleanup(func() { newAssistantModel = old })
	guide := new(countingGuide)
	oldGuide := newGuideModel
	newGuideModel = func() handlers.GuideModel { return guide }
	t.Cleanup(func() { newGuideModel = oldGuide })

	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_free_offer")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	accounts := repository.NewAccountRepository(repository.New(pool))
	signIn := func(email string, pastMonth bool, n int) string {
		t.Helper()
		acct := newAccount(t, ctx, pool, email)
		if pastMonth {
			pool.Exec(ctx, `UPDATE entitlement_grants SET starts_at = NOW() - INTERVAL '40 days', ends_at = NOW() - INTERVAL '1 second' WHERE workspace_id = $1`, acct.Workspace.ID)
			pool.Exec(ctx, `UPDATE subscriptions SET trial_ends_at = NOW() - INTERVAL '1 minute' WHERE workspace_id = $1`, acct.Workspace.ID)
		}
		token := strings.Repeat("b", 40) + strconv.Itoa(761+n)
		if err := accounts.CreateSession(ctx, acct.User.ID, scheduleTokenHash(token), time.Now().Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
		return token
	}
	free, first := signIn("free-offer@example.test", true, 1), signIn("first-month-offer@example.test", false, 2)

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
	// browse signs in, loads the dashboard and runs steps; any script error fails the test.
	browse := func(t *testing.T, token string, steps ...chromedp.Action) {
		t.Helper()
		bctx, cancel := chromedp.NewContext(allocCtx)
		defer cancel()
		bctx, cancelT := context.WithTimeout(bctx, 60*time.Second)
		defer cancelT()
		var mu sync.Mutex
		var jsErrs []string
		chromedp.ListenTarget(bctx, func(ev any) {
			if e, ok := ev.(*cdpruntime.EventExceptionThrown); ok {
				msg := e.ExceptionDetails.Text
				if e.ExceptionDetails.Exception != nil {
					msg += " " + e.ExceptionDetails.Exception.Description
				}
				mu.Lock()
				jsErrs = append(jsErrs, msg)
				mu.Unlock()
			}
		})
		all := []chromedp.Action{emulation.SetFocusEmulationEnabled(true),
			network.SetCookie("aumkeeper_session", token).WithDomain("127.0.0.1").WithPath("/").WithHTTPOnly(true),
			chromedp.Navigate(base + "/dashboard"), chromedp.Poll(aumReady, nil)}
		if err := chromedp.Run(bctx, append(all, steps...)...); err != nil {
			t.Fatal(err)
		}
		mu.Lock()
		defer mu.Unlock()
		if len(jsErrs) > 0 {
			t.Errorf("script errors: %v", jsErrs)
		}
	}
	eval := func(js string, res any, await bool) chromedp.Action {
		return chromedp.Evaluate(js, res, func(p *cdpruntime.EvaluateParams) *cdpruntime.EvaluateParams { return p.WithAwaitPromise(await) })
	}

	t.Run("first month is offered drafting", func(t *testing.T) {
		var ai string
		var jobs []string
		browse(t, first, eval(freeDataAI, &ai, false), eval(focusReason, &jobs, false))
		if ai != "true" || len(jobs) != 1 || jobs[0] != "Suggest a value" {
			t.Fatalf("first month: data-ai=%q, offered %q; want true and Suggest a value", ai, jobs)
		}
	})
	t.Run("Free past its month is not offered drafting and the 402 leaves the page working", func(t *testing.T) {
		var ai, said string
		var jobs, again []string
		var status int
		var handedOver bool
		browse(t, free,
			eval(freeDataAI, &ai, false),
			eval(focusReason, &jobs, false),
			// The same request the script sends: refused before the model.
			eval(guideRequest, &status, true),
			// The script's own path when it still believes drafting is on.
			eval(freshScript, &handedOver, false),
			chromedp.Poll(aumReady, nil),
			eval(focusReason, nil, false),
			chromedp.Poll(`document.querySelector("aum-guide").shadowRoot.querySelectorAll("#jobs button").length === 1`, nil),
			eval(`document.querySelector("aum-guide").shadowRoot.querySelector("#jobs button").click(); true`, nil, false),
			chromedp.Poll(`(`+aumLog+`).includes("type or dictate")`, nil),
			eval(aumLog, &said, false),
			// Aum still closes and opens, and now offers no drafting.
			eval(`document.querySelector("aum-guide").shadowRoot.getElementById("close").click(); true`, nil, false),
			eval(focusReason, &again, false),
		)
		if ai != "false" || len(jobs) != 0 {
			t.Errorf("Free: data-ai=%q, offered %q; want false and nothing", ai, jobs)
		}
		if status != 402 {
			t.Errorf("POST /assistant/guide from the page: %d, want 402", status)
		}
		if !strings.Contains(said, "Intelligent") && !strings.Contains(said, "Free") {
			t.Errorf("after the 402 Aum said %q, want the plan message", said)
		}
		if len(again) != 0 {
			t.Errorf("after the 402 Aum still offers %q", again)
		}
	})
	if guide.calls != 0 {
		t.Fatalf("model called %d times for the Free workspace's page; want 0 (first month never clicks draft)", guide.calls)
	}
}
