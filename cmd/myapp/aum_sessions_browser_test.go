package main

// Browser test for the Aum sessions page (#951): in Chrome, on the real app
// and a real database, a person approves a waiting step, stops a running
// session, and sees a session move on without touching the page. A team
// member can neither open nor act on somebody else's session. It also checks
// that the new-session form is usable: its styles were once overridden by
// the "New" badge, which left a 54-pixel box to type a job in.

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"aumkeeper/db"
	aumtools "aumkeeper/internal/aum"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"

	"github.com/chromedp/cdproto/network"
	cdpruntime "github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/chromedp"
)

func TestAumSessionsInBrowser(t *testing.T) {
	dbURL, chrome := needBrowser(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	base := "http://" + ln.Addr().String()
	t.Setenv("BASE_URL", base)
	t.Setenv("ANTHROPIC_API_KEY", "test-not-used")

	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_aum_sessions")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	cookies := seedScreenshotData(t, ctx, pool)
	var ws, ownerID int
	if err := pool.QueryRow(ctx, `SELECT m.workspace_id, m.user_id FROM workspace_members m
		JOIN users u ON u.id = m.user_id WHERE u.email = 'owner@corner-shop.example'`).Scan(&ws, &ownerID); err != nil {
		t.Fatal(err)
	}
	// The business is on Intelligent; the engine reads that before each step.
	if _, err := pool.Exec(ctx, `UPDATE subscriptions SET status = 'active', plan = 'intelligent' WHERE workspace_id = $1`, ws); err != nil {
		t.Fatal(err)
	}
	// A second team member, so "another member's session" is exactly that.
	colleague, err := repository.NewAccountRepository(repository.New(pool)).UpsertUser(ctx, "sam@corner-shop.example")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO workspace_members (workspace_id, user_id, role) VALUES ($1, $2, 'member')`, ws, colleague.ID); err != nil {
		t.Fatal(err)
	}

	templates := loadTemplates(t)
	t.Chdir("../..")
	srv := httptest.NewUnstartedServer(secureHandler(buildRoutes(render.NewRenderer(templates, false), pool), true))
	srv.Listener.Close()
	srv.Listener = ln
	srv.Start()
	defer srv.Close()
	engine := aumEngine.Load()
	if engine == nil {
		t.Fatal("the app built no objective engine")
	}
	defer engine.Wait()

	owner := aumtools.Actor{WorkspaceID: ws, UserID: ownerID, Role: domain.RoleOwner}
	other := aumtools.Actor{WorkspaceID: ws, UserID: colleague.ID, Role: domain.RoleMember}

	steps := func(id int64) (string, map[string]string) {
		t.Helper()
		obj, tasks, err := engine.Status(ctx, owner, id)
		if err != nil {
			t.Fatal(err)
		}
		m := map[string]string{}
		for _, task := range tasks {
			m[task.Ref] = task.Status
		}
		return obj.Status, m
	}
	// waiting starts a session as actor and returns once it waits for a
	// person: one step is done and one must not run before the approval.
	waiting := func(t *testing.T, actor aumtools.Actor, key, title string) int64 {
		t.Helper()
		obj, _, _, err := engine.Submit(ctx, actor, key, aumtools.Plan{Title: title, Steps: []aumtools.Step{
			{Ref: "list", Tool: aumtools.ToolReorderList, Input: json.RawMessage(`{}`)},
			{Ref: "ok", Approval: true, After: []string{"list"}},
			{Ref: "recheck", Tool: aumtools.ToolReorderList, After: []string{"ok"}, Input: json.RawMessage(`{}`)},
		}})
		if err != nil {
			t.Fatal(err)
		}
		deadline := time.Now().Add(15 * time.Second)
		for {
			status, s := steps(obj.ID)
			if s["ok"] == aumtools.TaskAwaitingApproval {
				return obj.ID
			}
			if time.Now().After(deadline) {
				t.Fatalf("session %d after 15s: %s %v; wanted it to wait for approval", obj.ID, status, s)
			}
			time.Sleep(25 * time.Millisecond)
		}
	}

	allocCtx, cancelAlloc := chromeAllocator(ctx, chrome)
	defer cancelAlloc()
	browse := func(t *testing.T, as string, mobile bool, path string, actions ...chromedp.Action) {
		t.Helper()
		bctx, cancel := newChrome(t, allocCtx)
		defer cancel()
		bctx, cancelT := context.WithTimeout(bctx, 45*time.Second)
		defer cancelT()
		view := chromedp.EmulateViewport(1280, 900)
		if mobile {
			view = chromedp.EmulateViewport(390, 844, chromedp.EmulateMobile)
		}
		all := append([]chromedp.Action{view,
			network.SetCookie("aumkeeper_session", cookies[as]).WithDomain("127.0.0.1").WithPath("/").WithHTTPOnly(true),
			chromedp.Navigate(base + path),
			chromedp.WaitReady(".ses-main", chromedp.ByQuery),
		}, actions...)
		if err := chromedp.Run(bctx, all...); err != nil {
			t.Fatal(err)
		}
	}
	// tap brings a button to the middle of the screen, as a thumb would, and
	// presses it. It fails when something else lies over the button there.
	tap := func(sel string) chromedp.Action {
		return chromedp.ActionFunc(func(ctx context.Context) error {
			var over string
			if err := chromedp.Evaluate(fmt.Sprintf(`(() => {
				const b = document.querySelector(%q);
				b.scrollIntoView({block: 'center', behavior: 'instant'});
				const r = b.getBoundingClientRect(), at = document.elementFromPoint(r.x + r.width/2, r.y + r.height/2);
				return b.contains(at) ? '' : (at ? at.outerHTML.slice(0, 200) : 'nothing');
			})()`, sel), &over).Do(ctx); err != nil {
				return err
			}
			if over != "" {
				return fmt.Errorf("%s is covered by %s", sel, over)
			}
			return chromedp.Click(sel, chromedp.ByQuery).Do(ctx)
		})
	}
	open := func(id int64) string { return fmt.Sprintf("/aum/sessions?open=%d", id) }
	const shown = ".ses-head .ses-state."

	for name, mobile := range map[string]bool{"desktop": false, "phone": true} {
		t.Run(name+"/approve a waiting step", func(t *testing.T) {
			id := waiting(t, owner, "browser-approve-"+name, "Approve in the browser")
			var state, stepsText string
			browse(t, "owner", mobile, open(id),
				chromedp.WaitVisible(shown+"blocked", chromedp.ByQuery),
				chromedp.Text(".ses-steps", &stepsText, chromedp.ByQuery),
				tap(`form[action$="/steps/ok/approve"] button`),
				chromedp.WaitVisible(shown+"succeeded", chromedp.ByQuery),
				chromedp.Text(".ses-head .ses-state", &state, chromedp.ByQuery),
			)
			// Before the approval, one step was done and the last one was not.
			if strings.Count(stepsText, "Done") != 1 || !strings.Contains(stepsText, "Waiting") {
				t.Errorf("steps shown before the approval: %q", stepsText)
			}
			if state != "Done" {
				t.Errorf("session shown as %q after the approval", state)
			}
			if status, s := steps(id); status != aumtools.ObjectiveSucceeded || s["recheck"] != aumtools.TaskSucceeded {
				t.Errorf("stored after the approval: %s %v", status, s)
			}
		})

		t.Run(name+"/stop a running session", func(t *testing.T) {
			id := waiting(t, owner, "browser-stop-"+name, "Stop in the browser")
			var forms int
			browse(t, "owner", mobile, open(id),
				chromedp.WaitVisible(shown+"blocked", chromedp.ByQuery),
				tap(".ses-stop"),
				chromedp.WaitVisible(shown+"cancelled", chromedp.ByQuery),
				chromedp.Evaluate(`document.querySelectorAll('.ses-main form').length`, &forms),
			)
			if forms != 0 {
				t.Errorf("a stopped session still offers %d actions", forms)
			}
			if status, s := steps(id); status != aumtools.ObjectiveCancelled || s["recheck"] == aumtools.TaskSucceeded {
				t.Errorf("stored after stopping: %s %v", status, s)
			}
		})

		t.Run(name+"/new-session form is usable", func(t *testing.T) {
			var box struct {
				Form, Text, Page, View float64
				Stacked                bool
			}
			browse(t, "owner", mobile, "/aum/sessions",
				chromedp.WaitVisible("#ses-job", chromedp.ByQuery),
				chromedp.Evaluate(`(() => {
					const form = document.querySelector('form.ses-new'), text = document.querySelector('#ses-job');
					const label = form.querySelector('label').getBoundingClientRect(), t = text.getBoundingClientRect();
					return {Form: form.getBoundingClientRect().width, Text: t.width, Stacked: label.bottom <= t.top + 1,
						Page: document.documentElement.scrollWidth, View: window.innerWidth};
				})()`, &box),
			)
			if box.Text < box.Form*0.9 || !box.Stacked {
				t.Errorf("the job box is %.0fpx of a %.0fpx form, label above it: %v", box.Text, box.Form, box.Stacked)
			}
			if box.Page > box.View+1 {
				t.Errorf("the page is %.0fpx wide in a %.0fpx window", box.Page, box.View)
			}
		})
	}

	t.Run("the open page follows the session by itself", func(t *testing.T) {
		id := waiting(t, owner, "browser-live", "Watch from the browser")
		browse(t, "owner", false, open(id),
			chromedp.WaitVisible(shown+"blocked", chromedp.ByQuery),
			chromedp.ActionFunc(func(context.Context) error {
				_, err := engine.Decide(ctx, owner, id, "ok", true)
				return err
			}),
			chromedp.WaitVisible(shown+"succeeded", chromedp.ByQuery),
		)
	})

	t.Run("a member cannot reach somebody else's session", func(t *testing.T) {
		const secret = "Private to a colleague"
		for who, actor := range map[string]aumtools.Actor{"owner": owner, "colleague": other} {
			id := waiting(t, actor, "browser-private-"+who, secret)
			var page string
			var detail int
			var approve, stop, read int
			post := func(path string, code *int) chromedp.Action {
				return chromedp.Evaluate(fmt.Sprintf(`fetch(%q, {method: 'POST'}).then(r => r.status)`, path), code, awaitPromise)
			}
			browse(t, "member", false, open(id),
				chromedp.Text("body", &page, chromedp.ByQuery),
				chromedp.Evaluate(`document.querySelectorAll('.ses-steps').length`, &detail),
				post(fmt.Sprintf("/aum/sessions/%d/steps/ok/approve", id), &approve),
				post(fmt.Sprintf("/aum/sessions/%d/cancel", id), &stop),
				chromedp.Evaluate(fmt.Sprintf(`fetch('/assistant/objectives/%d').then(r => r.status)`, id), &read, awaitPromise),
			)
			if !strings.Contains(page, "That session isn't available.") || strings.Contains(page, secret) || detail != 0 {
				t.Errorf("%s's session, opened by a member (%d step lists): %s", who, detail, page)
			}
			if approve != http.StatusNotFound || stop != http.StatusNotFound || read != http.StatusNotFound {
				t.Errorf("%s's session: a member's approve, stop and read answered %d, %d and %d", who, approve, stop, read)
			}
			if status, s := steps(id); status != aumtools.ObjectiveRunning || s["ok"] != aumtools.TaskAwaitingApproval {
				t.Errorf("%s's session moved: %s %v", who, status, s)
			}
		}
	})
}

// awaitPromise makes chromedp.Evaluate wait for the promise a script returns.
func awaitPromise(p *cdpruntime.EvaluateParams) *cdpruntime.EvaluateParams {
	return p.WithAwaitPromise(true)
}
