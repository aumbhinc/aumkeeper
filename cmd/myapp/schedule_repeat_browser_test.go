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
	"aumkeeper/internal/repository"

	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/chromedp"
)

// Repeating a day on a phone, as the owner does it (#1738): tap Repeat on
// Monday, tap Whole week, tap the button. The form's running total says
// what will be added before anything is, the week then shows the drafts and
// the overtime questions, and Undo takes the step back. On a wide screen
// the same Repeat sits in the day's column heading.
func TestRepeatDayInBrowser(t *testing.T) {
	dbURL, chrome := needBrowser(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	base := "http://" + ln.Addr().String()
	t.Setenv("BASE_URL", base)
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_repeat_browser")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	owner := newAccount(t, ctx, pool, "repeat@browser.test")
	ws := owner.Workspace.ID
	if _, err := pool.Exec(ctx, `UPDATE workspaces SET time_zone = 'America/Chicago' WHERE id = $1`, ws); err != nil {
		t.Fatal(err)
	}
	token := strings.Repeat("p", 43)
	if err := repository.NewAccountRepository(repository.New(pool)).CreateSession(ctx, owner.User.ID, scheduleTokenHash(token), time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	// Monday January 7, 2030: four shifts, 33 hours, one overnight.
	for _, sh := range []struct{ name, from, to, position string }{
		{"Ana", "2030-01-07 06:00", "2030-01-07 14:00", "Cashier"}, {"Ben", "2030-01-07 14:00", "2030-01-07 22:00", "Cashier"},
		{"Cy", "2030-01-07 22:00", "2030-01-08 06:00", "Overnight"}, {"Dee", "2030-01-07 10:00", "2030-01-07 19:00", "Kitchen"}} {
		if _, err := pool.Exec(ctx, `WITH st AS (INSERT INTO staff (workspace_id, first_name, last_name, job_role, email, status)
				VALUES ($1, $2, 'Lake', '', '', 'active') RETURNING id)
			INSERT INTO shifts (workspace_id, staff_id, starts_at, ends_at, position)
			SELECT $1, st.id, $3::timestamp AT TIME ZONE 'America/Chicago', $4::timestamp AT TIME ZONE 'America/Chicago', $5 FROM st`,
			ws, sh.name, sh.from, sh.to, sh.position); err != nil {
			t.Fatal(err)
		}
	}
	shifts := func() (n int, hours float64) {
		t.Helper()
		if err := pool.QueryRow(ctx, `SELECT count(*), COALESCE(sum(extract(epoch FROM ends_at - starts_at)), 0) / 3600
			FROM shifts WHERE workspace_id = $1 AND published_at IS NULL`, ws).Scan(&n, &hours); err != nil {
			t.Fatal(err)
		}
		return n, hours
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
	shot := func(name string, full bool) chromedp.Action {
		return chromedp.ActionFunc(func(ctx context.Context) error {
			dir := os.Getenv("SCREENSHOT_DIR")
			if dir == "" {
				return nil
			}
			time.Sleep(400 * time.Millisecond) // let the sheet finish sliding in
			var png []byte
			capture := chromedp.CaptureScreenshot(&png)
			if full {
				capture = chromedp.FullScreenshot(&png, 90)
			}
			if err := capture.Do(ctx); err != nil {
				return err
			}
			return os.WriteFile(dir+"/"+name, png, 0o644)
		})
	}

	// A phone.
	var button, total, notice string
	var picked int
	if err := chromedp.Run(bctx,
		chromedp.EmulateViewport(390, 844, chromedp.EmulateMobile),
		network.SetCookie("aumkeeper_session", token).WithDomain("127.0.0.1").WithPath("/").WithHTTPOnly(true),
		chromedp.Navigate(base+"/schedule?week=2030-01-07"),
		chromedp.WaitVisible(`#day-2030-01-07 a.rpt`, chromedp.ByQuery),
		shot("repeat-1-week-phone.png", true),
		chromedp.Click(`#day-2030-01-07 a.rpt`, chromedp.ByQuery),
		chromedp.WaitVisible(`#repeat-form [data-pick="week"]`, chromedp.ByQuery),
		chromedp.Click(`#repeat-form [data-pick="week"]`, chromedp.ByQuery),
		chromedp.Evaluate(`document.querySelectorAll('#repeat-form input[name="to"]:checked').length`, &picked),
		chromedp.TextContent("#rp-go", &button, chromedp.ByQuery),
		chromedp.TextContent("#rp-sum", &total, chromedp.ByQuery),
		shot("repeat-2-form-phone.png", false),
		chromedp.Click("#rp-go", chromedp.ByQuery),
		chromedp.WaitVisible(".sc-undo button", chromedp.ByQuery),
		chromedp.TextContent(".alert-notice", &notice, chromedp.ByQuery),
		shot("repeat-3-added-phone.png", true),
	); err != nil {
		t.Fatal(err)
	}
	if picked != 6 || button != "Repeat on 6 days" || !strings.HasPrefix(total, "Adds 24 draft shifts (198 hours) on 6 days.") {
		t.Fatalf("after Whole week the form shows %d days, %q and %q", picked, button, total)
	}
	if n, h := shifts(); n != 28 || h != 231 || !strings.Contains(notice, "Added 24 shifts as drafts on 6 days: 198 hours.") {
		t.Fatalf("after the repeat: %d drafts, %v hours, notice %q", n, h, notice)
	}

	// Back, after the repeat: the sheet must not come back as it was left,
	// with its button switched off and the days still called empty.
	var back string
	if err := chromedp.Run(bctx,
		chromedp.NavigateBack(),
		chromedp.Poll(`(() => { const go = document.querySelector("#rp-go"), day = document.querySelector('#repeat-form input[name="to"]');
			return go && !go.disabled && day && day.disabled ? go.textContent : false })()`, &back, chromedp.WithPollingTimeout(20*time.Second)),
	); err != nil {
		t.Fatalf("after Back the sheet should be loaded afresh: %v", err)
	}
	if back != "Repeat" {
		t.Fatalf("after Back the button reads %q, want Repeat with no day chosen", back)
	}

	var batch, anaMonday string
	if err := pool.QueryRow(ctx, `SELECT max(copy_batch)::text, (SELECT min(id)::text FROM shifts WHERE workspace_id = $1 AND position = 'Cashier')
		FROM shifts WHERE workspace_id = $1`, ws).Scan(&batch, &anaMonday); err != nil {
		t.Fatal(err)
	}

	// A shift's own sheet stays open (it used to leave for the week by
	// itself), and offers to repeat that shift.
	var editing, sheetOpen, oneShift string
	if err := chromedp.Run(bctx,
		chromedp.Navigate(base+"/schedule/shifts/"+anaMonday+"/edit"),
		chromedp.WaitVisible("#shift-sheet a.sc-rep", chromedp.ByQuery),
		chromedp.Sleep(1500*time.Millisecond),
		chromedp.Location(&editing),
		chromedp.Evaluate(`String(document.getElementById("shift-sheet").matches(":modal"))`, &sheetOpen),
		chromedp.Click("#shift-sheet a.sc-rep", chromedp.ByQuery),
		chromedp.WaitVisible("#repeat-title", chromedp.ByQuery),
		chromedp.TextContent("#repeat-title", &oneShift, chromedp.ByQuery),
	); err != nil {
		t.Fatalf("editing a shift, then repeating it: %v", err)
	}
	if !strings.HasSuffix(editing, "/schedule/shifts/"+anaMonday+"/edit") || sheetOpen != "true" || oneShift != "Repeat this shift" {
		t.Fatalf("the edit sheet should stay open on %q (modal %s) and lead to %q", editing, sheetOpen, oneShift)
	}

	// Weekdays, then Weekend, pick the right days and replace each other.
	var weekdays, weekend []string
	read := `Array.from(document.querySelectorAll('#repeat-form input[name="to"]:checked')).map(b => b.value)`
	if err := chromedp.Run(bctx,
		chromedp.Navigate(base+"/schedule?week=2030-01-14&repeat_shift="+anaMonday),
		chromedp.WaitVisible(`#repeat-form [data-pick="weekdays"]`, chromedp.ByQuery),
		chromedp.Click(`#repeat-form [data-pick="weekdays"]`, chromedp.ByQuery),
		chromedp.Evaluate(read, &weekdays),
		chromedp.Click(`#repeat-form [data-pick="weekend"]`, chromedp.ByQuery),
		chromedp.Evaluate(read, &weekend),
	); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(weekdays, " "); got != "2030-01-14 2030-01-15 2030-01-16 2030-01-17 2030-01-18" {
		t.Errorf("Weekdays picked %q", got)
	}
	if got := strings.Join(weekend, " "); got != "2030-01-19 2030-01-20" {
		t.Errorf("Weekend picked %q", got)
	}

	// Undo, then a wide screen: Repeat is in Monday's column heading.
	var heading string
	var tabletFits bool
	if err := chromedp.Run(bctx,
		chromedp.Navigate(base+"/schedule?week=2030-01-07&repeated="+batch+"-0"),
		chromedp.Click(".sc-undo button", chromedp.ByQuery),
		chromedp.WaitNotPresent(".sc-undo", chromedp.ByQuery),
		chromedp.WaitVisible(".alert-notice", chromedp.ByQuery),
		chromedp.TextContent(".alert-notice", &notice, chromedp.ByQuery),
		// A tablet held upright shows the week as a table that fits (#1819).
		chromedp.EmulateViewport(800, 1280, chromedp.EmulateMobile),
		chromedp.Navigate(base+"/schedule?week=2030-01-07"),
		chromedp.WaitVisible(".sc-grid", chromedp.ByQuery),
		chromedp.WaitNotVisible(".sc-days", chromedp.ByQuery),
		chromedp.Evaluate(`(() => { const g = document.querySelector(".sc-grid-wrap"); return g.scrollWidth <= g.clientWidth && document.documentElement.scrollWidth <= innerWidth })()`, &tabletFits),
		shot("repeat-6-week-tablet.png", true),
		chromedp.EmulateViewport(1280, 900),
		chromedp.Navigate(base+"/schedule?week=2030-01-07"),
		chromedp.WaitVisible(".sc-grid thead a.th-rpt", chromedp.ByQuery),
		shot("repeat-4-week-desktop.png", true),
		chromedp.Click(".sc-grid thead a.th-rpt", chromedp.ByQuery),
		chromedp.WaitVisible("#repeat-title", chromedp.ByQuery),
		chromedp.TextContent("#repeat-title", &heading, chromedp.ByQuery),
		chromedp.Click(`#repeat-form [data-pick="week"]`, chromedp.ByQuery),
		shot("repeat-5-form-desktop.png", false),
	); err != nil {
		t.Fatal(err)
	}
	if n, h := shifts(); n != 4 || h != 33 || !strings.Contains(notice, "Undone: 24 shifts removed.") {
		t.Fatalf("after undo: %d drafts, %v hours, notice %q", n, h, notice)
	}
	if !tabletFits {
		t.Fatal("the week table needs sideways scrolling on a tablet")
	}
	if heading != "Repeat Monday, Jan 7" {
		t.Fatalf("the wide screen's Repeat opened %q", heading)
	}

	// Staff on a tablet can read a published shift's note in the table. It
	// stays off the printout (#1819).
	if _, err := pool.Exec(ctx, `UPDATE shifts SET notes = 'Lock the cooler', published_at = now() WHERE workspace_id = $1 AND position = 'Kitchen'`, ws); err != nil {
		t.Fatal(err)
	}
	accounts := repository.NewAccountRepository(repository.New(pool))
	member, err := accounts.UpsertUser(ctx, "tablet-staff@example.test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO workspace_members (workspace_id, user_id, role) VALUES ($1, $2, 'member')`, ws, member.ID); err != nil {
		t.Fatal(err)
	}
	staffToken := strings.Repeat("q", 43)
	if err := accounts.CreateSession(ctx, member.ID, scheduleTokenHash(staffToken), time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	const noteShown = `(() => { const n = document.querySelector(".sc-grid .chip-note"); return !!n && n.textContent === "Lock the cooler" && n.getClientRects().length > 0 && n.scrollWidth <= n.clientWidth })()`
	var onScreen, onPaper, staffFits bool
	var staffChips int
	if err := chromedp.Run(bctx,
		network.SetCookie("aumkeeper_session", staffToken).WithDomain("127.0.0.1").WithPath("/").WithHTTPOnly(true),
		chromedp.EmulateViewport(800, 1280, chromedp.EmulateMobile),
		chromedp.Navigate(base+"/schedule?week=2030-01-07"),
		chromedp.WaitVisible(".sc-grid", chromedp.ByQuery),
		chromedp.Evaluate(noteShown, &onScreen),
		chromedp.Evaluate(`document.querySelectorAll(".sc-grid .chip").length`, &staffChips),
		chromedp.Evaluate(`document.querySelector(".sc-grid-wrap").scrollWidth <= document.querySelector(".sc-grid-wrap").clientWidth`, &staffFits),
		shot("repeat-7-staff-tablet.png", true),
		emulation.SetEmulatedMedia().WithMedia("print"),
		chromedp.Evaluate(noteShown, &onPaper),
	); err != nil {
		t.Fatal(err)
	}
	if !onScreen || onPaper || !staffFits || staffChips != 1 {
		t.Fatalf("staff tablet: note on screen %v, on paper %v, fits %v, %d shifts (want only the published one)", onScreen, onPaper, staffFits, staffChips)
	}
}
