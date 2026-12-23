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

// TestQuickStaffOnPhone types ten names on a phone with only the keyboard
// (#1399): Enter moves to the next person and adds rows as needed, and one
// Save adds everyone. Set STAFF_SHOTS to a folder to keep screenshots.
func TestQuickStaffOnPhone(t *testing.T) {
	dbURL, chrome := needBrowser(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	base := "http://" + ln.Addr().String()
	t.Setenv("BASE_URL", base)
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_quick_staff_phone")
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
	bctx, cancel := newChrome(t, allocCtx)
	defer cancel()
	bctx, cancelT := context.WithTimeout(bctx, 90*time.Second)
	defer cancelT()
	run := func(what string, actions ...chromedp.Action) {
		t.Helper()
		if err := chromedp.Run(bctx, actions...); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	shot := func(name string) {
		dir := os.Getenv("STAFF_SHOTS")
		if dir == "" {
			return
		}
		var png []byte
		run("screenshot", chromedp.Sleep(700*time.Millisecond), chromedp.CaptureScreenshot(&png))
		if err := os.WriteFile(dir+"/"+name+".png", png, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	fits := func(page string) {
		t.Helper()
		var over int
		run("measure "+page, chromedp.Evaluate(`document.documentElement.scrollWidth - innerWidth`, &over))
		if over > 0 {
			t.Errorf("%s is %d px wider than the phone", page, over)
		}
	}
	var before int
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM staff").Scan(&before); err != nil {
		t.Fatal(err)
	}

	run("open Add staff",
		chromedp.EmulateViewport(390, 844, chromedp.EmulateMobile),
		network.SetCookie("aumkeeper_session", sessions["owner"]).WithDomain("127.0.0.1").WithPath("/").WithHTTPOnly(true),
		chromedp.Navigate(base+"/addstaff"),
		chromedp.WaitVisible(`#people input`, chromedp.ByQuery),
		chromedp.Focus(`#people input`, chromedp.ByQuery),
	)
	shot("1-add-empty")
	names := "Tessa Rowe,Umar,Vic Stone,Wen,Xena Cole,Yusuf,Zoe Hart,Abe,Bea Cruz,Cal"
	for i, n := range strings.Split(names, ",") {
		if i > 0 {
			run("next person", chromedp.KeyEvent(kb.Enter))
		}
		run("type "+n, chromedp.KeyEvent(n))
	}
	fits("Add staff")
	shot("2-add-ten")
	run("save", chromedp.Click("#saveStaff", chromedp.ByQuery), chromedp.WaitVisible("#list", chromedp.ByQuery))
	var after int
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM staff").Scan(&after); err != nil {
		t.Fatal(err)
	}
	if after-before != 10 {
		t.Fatalf("added %d people, want 10", after-before)
	}
	fits("Staff")
	shot("3-staff-list")
	run("open a new person",
		chromedp.Evaluate(`[...document.querySelectorAll(".item")].find(e => e.dataset.search.startsWith("Umar")).click()`, nil),
		chromedp.WaitVisible(`.person:not([hidden]) .later`, chromedp.ByQuery))
	shot("4-card")
	run("scroll the card", chromedp.Evaluate(`document.getElementById("pane-scroll").scrollTop = 9999`, nil))
	shot("5-card-later")
	if os.Getenv("STAFF_SHOTS") != "" {
		run("desktop", chromedp.EmulateViewport(1280, 900), chromedp.Navigate(base+"/addstaff"), chromedp.WaitVisible(`#people`, chromedp.ByQuery))
		shot("6-desktop-add")
		run("desktop list", chromedp.Navigate(base+"/staffs"), chromedp.WaitVisible(`#list`, chromedp.ByQuery))
		shot("7-desktop-list")
	}
}
