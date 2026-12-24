package main

import (
	"context"
	"net"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"aumkeeper/db"
	"aumkeeper/internal/render"

	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"
)

// TestStaffJourneyInBrowser adds one person and then ten with only their
// names, on a phone and on a desktop, and gives a new person a shift and a
// task (#1399). They have no login, email or pay at any point.
//
// With STAFF_PACE=1 it types about three letters a second and takes a
// second for each tap, as a person does, and logs how long each part took.
// STAFF_SHOTS names a folder for screenshots.
func TestStaffJourneyInBrowser(t *testing.T) {
	dbURL, chrome := needBrowser(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	base := "http://" + ln.Addr().String()
	t.Setenv("BASE_URL", base)
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_staff_journey")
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
	paced := os.Getenv("STAFF_PACE") != ""

	for _, screen := range []struct {
		name          string
		width, height int64
		opts          []chromedp.EmulateViewportOption
		one           string
		ten           string
	}{
		{"phone", 390, 844, []chromedp.EmulateViewportOption{chromedp.EmulateMobile}, "Tessa Rowe",
			"Umar Khan,Vic Stone,Wen,Xena Cole,Yusuf,Zoe Hart,Abe Lund,Bea Cruz,Cal,Dot Ames"},
		{"desktop", 1280, 900, nil, "Ivo Marsh",
			"Jan Peck,Kai Ross,Lena,Milo Finch,Nia,Omar Diaz,Pia Voss,Quin,Rex Hale,Sol Vega"},
	} {
		t.Run(screen.name, func(t *testing.T) {
			bctx, cancel := newChrome(t, allocCtx)
			defer cancel()
			bctx, cancelT := context.WithTimeout(bctx, 120*time.Second)
			defer cancelT()
			taps := 0
			run := func(what string, actions ...chromedp.Action) {
				t.Helper()
				if err := chromedp.Run(bctx, actions...); err != nil {
					t.Fatalf("%s: %v", what, err)
				}
			}
			tap := func(sel, then string) {
				t.Helper()
				taps++
				if paced {
					time.Sleep(time.Second)
				}
				run("tap "+sel, chromedp.WaitVisible(sel, chromedp.ByQuery), chromedp.Click(sel, chromedp.ByQuery), chromedp.WaitVisible(then, chromedp.ByQuery))
			}
			typeText := func(s string) {
				t.Helper()
				for _, r := range s {
					key := string(r)
					if r == '\n' {
						key = kb.Enter
					}
					if paced {
						time.Sleep(330 * time.Millisecond)
					}
					run("type", chromedp.KeyEvent(key))
				}
			}
			// On a phone the card slides up. A tap before it stops can miss.
			settled := func() {
				t.Helper()
				if screen.name == "phone" {
					run("the card settles", chromedp.Poll(`document.querySelector("#pane.open")?.getBoundingClientRect().bottom <= innerHeight + 0.5`, nil))
				}
			}
			shot := func(name string) {
				if dir := os.Getenv("STAFF_SHOTS"); dir != "" {
					var png []byte
					run("screenshot", chromedp.Sleep(600*time.Millisecond), chromedp.CaptureScreenshot(&png))
					if err := os.WriteFile(dir+"/"+screen.name+"-"+name+".png", png, 0o644); err != nil {
						t.Fatal(err)
					}
				}
			}
			fits := func(page string) {
				t.Helper()
				var over int
				run("measure "+page, chromedp.Evaluate(`document.documentElement.scrollWidth - innerWidth`, &over))
				if over > 0 {
					t.Errorf("%s is %d px too wide", page, over)
				}
			}
			count := func(from string, args ...any) (n int) {
				t.Helper()
				if err := pool.QueryRow(ctx, "SELECT count(*) FROM "+from, args...).Scan(&n); err != nil {
					t.Fatal(err)
				}
				return n
			}
			users, invites := count("users"), count("invitations")
			run("open Staff", chromedp.EmulateViewport(screen.width, screen.height, screen.opts...),
				network.SetCookie("aumkeeper_session", sessions["owner"]).WithDomain("127.0.0.1").WithPath("/").WithHTTPOnly(true),
				chromedp.Navigate(base+"/staffs"), chromedp.WaitVisible("main", chromedp.ByQuery))

			// One person: Add, the name, Save.
			before, start := count("staff"), time.Now()
			if add := `header a[href="/addstaff"]`; screen.name == "phone" {
				tap(add, "#firstName")
			} else {
				tap(`main a[href="/addstaff"]`, "#firstName")
			}
			shot("1-add-one")
			typeText(screen.one)
			tap(`#newStaffForm .btn-primary[type="submit"]`, "#list")
			if n := count("staff") - before; n != 1 {
				t.Fatalf("one person: %d added", n)
			}
			t.Logf("one person: %d taps, %.1f s", taps, time.Since(start).Seconds())

			// Ten people: Add several, ten names, Add staff.
			before, start, taps = count("staff"), time.Now(), 0
			if screen.name == "phone" {
				// The new person's card is open over the header. Close it.
				tap("#pane-close", `header a[href="/addstaff"]`)
				run("the card closes", chromedp.WaitNotPresent(".pane.open", chromedp.ByQuery))
				// The header has only a plus.
				tap(`header a[href="/addstaff"]`, "#firstName")
			}
			tap(`main a[href="/staffs/import"]`, "textarea#list") // it has the focus
			fits("Add several")
			typeText(strings.ReplaceAll(screen.ten, ",", "\n"))
			shot("2-add-ten")
			tap(`#staffListForm .btn-primary`, `button.item`)
			if n := count("staff") - before; n != 10 {
				t.Fatalf("ten people: %d added", n)
			}
			t.Logf("ten people: %d taps, %.1f s", taps, time.Since(start).Seconds())
			fits("Staff")
			shot("3-staff")

			// A new person takes a shift and a task straight away.
			first, _, _ := strings.Cut(screen.ten, " ")
			var id int
			if err := pool.QueryRow(ctx, `SELECT id FROM staff WHERE first_name = $1 AND email = '' AND user_id IS NULL
				AND COALESCE(wage, 0) = 0 AND COALESCE(payment_frequency, '') = ''`, first).Scan(&id); err != nil {
				t.Fatalf("%s should have only a name: %v", first, err)
			}
			run("card", chromedp.Evaluate(`[...document.querySelectorAll("button.item")].find(e => e.dataset.search.startsWith("`+first+`")).click()`, nil),
				chromedp.WaitVisible(`.person:not([hidden]) a[href^="/schedule?staff="]`, chromedp.ByQuery))
			settled()
			shot("4-card")
			tap(`.person:not([hidden]) a[href^="/schedule?staff="]`, "#shift-form")
			shot("5-shift")
			run("save the shift", chromedp.Submit("#shift-form", chromedp.ByQuery), chromedp.WaitNotVisible("#shift-form", chromedp.ByQuery))
			if n := count("shifts WHERE staff_id = $1", id); n < 1 {
				t.Errorf("%s has no shift", first)
			}
			run("open the task form", chromedp.Navigate(base+"/staffs"), chromedp.WaitVisible("#list", chromedp.ByQuery),
				chromedp.Evaluate(`[...document.querySelectorAll("button.item")].find(e => e.dataset.search.startsWith("`+first+`")).click()`, nil))
			settled()
			tap(`.person:not([hidden]) .sec a[href^="/addtask"]`, "#title")
			run("save the task", chromedp.SendKeys("#title", "Open the kitchen", chromedp.ByQuery), chromedp.Submit("#title", chromedp.ByQuery), chromedp.WaitVisible("#list", chromedp.ByQuery))
			if n := count("tasks WHERE staff_id = $1 AND title = 'Open the kitchen'", id); n != 1 {
				t.Errorf("%s has %d tasks, want 1", first, n)
			}
			if count("users") != users || count("invitations") != invites {
				t.Error("adding staff made a login or an invitation")
			}
		})
	}
}
