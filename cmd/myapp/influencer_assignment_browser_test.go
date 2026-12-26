package main

// Browser test (#1212, #1213) on a phone-sized screen, through the real
// router: an owner creates an assignment, a professional with no business
// accepts it with the confidentiality terms and delivers, the owner
// confirms and ends it. Checks tap sizes and sideways scrolling on the way.

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"net"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"aumkeeper/db"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"

	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/chromedp"
)

func TestInfluencerAssignmentJourneyOnAPhone(t *testing.T) {
	dbURL, chrome := needBrowser(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	base := "http://" + ln.Addr().String()
	t.Setenv("BASE_URL", base)
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_assignment_phone")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	accounts := repository.NewAccountRepository(repository.New(pool))
	owner := newAccount(t, ctx, pool, "owner@assign.test")
	pro, err := accounts.UpsertUser(ctx, "pro@assign.test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE users SET email_verified_at = NOW() WHERE id = $1`, pro.ID); err != nil { // as opening a sign-in link does
		t.Fatal(err)
	}
	if err := repository.RegisterInfluencer(ctx, pool, pro.ID, domain.InfluencerInput{DisplayName: "Pat", Classification: "accountant"}); err != nil {
		t.Fatal(err)
	}
	as := func(u domain.User) chromedp.Action {
		raw := sha256.Sum256([]byte(u.Email + time.Now().String()))
		token := base64.RawURLEncoding.EncodeToString(raw[:])
		hash := sha256.Sum256([]byte(token))
		if err := accounts.CreateSession(ctx, u.ID, hash[:], time.Now().Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
		return network.SetCookie("aumkeeper_session", token).WithDomain("127.0.0.1").WithPath("/").WithHTTPOnly(true)
	}

	templates := loadTemplates(t)
	t.Chdir("../..")
	srv := httptest.NewUnstartedServer(secureHandler(buildRoutes(render.NewRenderer(templates, false), pool), true))
	srv.Listener.Close()
	srv.Listener = ln
	srv.Start()
	defer srv.Close()

	allocCtx, cancelAlloc := chromeAllocator(ctx, chrome)
	defer cancelAlloc()
	bctx, cancel := newChrome(t, allocCtx)
	defer cancel()
	bctx, cancelT := context.WithTimeout(bctx, 90*time.Second)
	defer cancelT()

	fits := func(page string) chromedp.Action {
		return chromedp.ActionFunc(func(ctx context.Context) error {
			var bad []string
			err := chromedp.Evaluate(`(() => {
			  const bad = [];
			  if (document.documentElement.scrollWidth > innerWidth) bad.push("scrolls sideways: " + document.documentElement.scrollWidth);
			  for (const e of document.querySelectorAll("button,a,summary,select,textarea,input:not([type=hidden]):not([type=checkbox]),label.check")) {
			    const r = e.getBoundingClientRect();
			    if (r.width > 0 && r.height > 0 && r.height < 43.5) bad.push(e.tagName + " " + e.textContent.slice(0, 30) + " is " + r.height + "px tall");
			  }
			  return bad;
			})()`, &bad).Do(ctx)
			if len(bad) > 0 {
				t.Errorf("%s: %s", page, strings.Join(bad, "; "))
			}
			if dir := os.Getenv("SHOTS"); dir != "" && err == nil {
				var png []byte
				if err = chromedp.FullScreenshot(&png, 90).Do(ctx); err == nil {
					err = os.WriteFile(dir+"/"+page+".jpg", png, 0o600)
				}
			}
			return err
		})
	}
	// shows waits for text across a form post: an error while the page is
	// being replaced only means asking again.
	shows := func(text string) chromedp.Action {
		return chromedp.ActionFunc(func(ctx context.Context) error {
			for deadline := time.Now().Add(15 * time.Second); time.Now().Before(deadline); {
				var body string
				if err := chromedp.Evaluate(`document.readyState === "complete" ? document.body.innerText : ""`, &body).Do(ctx); err == nil && strings.Contains(body, text) {
					return nil
				}
				if err := chromedp.Sleep(50 * time.Millisecond).Do(ctx); err != nil {
					return err
				}
			}
			return fmt.Errorf("the page never showed %q", text)
		})
	}
	lastDay := time.Now().UTC().AddDate(0, 0, 5).Format(time.DateOnly)
	err = chromedp.Run(bctx,
		chromedp.EmulateViewport(360, 740, chromedp.EmulateMobile),
		as(owner.User),
		chromedp.Navigate(base+"/assignments"),
		shows("No assignments yet."),
		fits("owner-form"),
		chromedp.SendKeys(`input[name=email]`, "pro@assign.test"),
		chromedp.SendKeys(`input[name=title]`, "December books"),
		chromedp.SendKeys(`textarea[name=scope]`, "Check that December sales match the bank."),
		chromedp.SendKeys(`textarea[name=deliverables]`, "Checked sales list"),
		chromedp.SetValue(`input[name=ends_on]`, lastDay),
		chromedp.Click(`input[name=consent]`),
		chromedp.Click(`form[action="/assignments"] button`),
		shows("Waiting for an answer"),

		as(pro),
		chromedp.Navigate(base+"/influencer/assignments"),
		shows("Keeping it private"),
		fits("invitation"),
		chromedp.Click(`input[name=agree]`),
		chromedp.Click(`form[action$="/accept"] button`),
		shows("Not delivered yet."),
		chromedp.SendKeys(`textarea[name=note]`, "Matched every day to the bank."),
		fits("active"),
		chromedp.Click(`form[action$="/deliver"] button`),
		shows("Waiting for the owner."),

		as(owner.User),
		chromedp.Navigate(base+"/assignments"),
		shows("Matched every day to the bank."),
		fits("owner-review"),
		chromedp.Click(`form[action$="/confirm"] button`),
		shows("1 confirmed"),
		chromedp.Click(`form[action$="/end"] button`),
		shows("How satisfied are you?"),
		fits("owner-ended"),

		as(pro),
		chromedp.Navigate(base+"/influencer/assignments"),
		shows("Your notes:"),
		fits("influencer-ended"),
	)
	if err != nil {
		var body string
		_ = chromedp.Run(bctx, chromedp.Evaluate(`document.body.innerText`, &body))
		t.Fatalf("%v\n%s", err, body)
	}
}
