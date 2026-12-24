package main

import (
	"context"
	"crypto/sha256"
	"fmt"
	"image"
	"image/jpeg"
	"net"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"aumkeeper/db"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"

	"github.com/chromedp/chromedp"
)

// The questionnaire in Chrome at phone size (#1569): an answer saves while it
// is typed and is still there on a fresh page, and a camera-size photo is made
// smaller and added by choosing it.
func TestQuestionnaireOnPhone(t *testing.T) {
	dbURL, chrome := needBrowser(t)
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_questionnaire_phone")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	ws := newAccount(t, ctx, pool, "phone-owner@example.test").Workspace.ID
	if err := repository.SaveStorefront(ctx, pool, ws, repository.Storefront{WorkspaceID: ws, Slug: "phone-kitchen", DisplayName: "Phone Kitchen", PickupAddress: "1 Old Rd", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	token := strings.Repeat("p", 43)
	sum := sha256.Sum256([]byte("questionnaire:" + token))
	if err := repository.NewQuestionnaireRepository(pool).CreateLink(ctx, "staff@example.test", ws, sum[:], time.Now(), time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	photo := filepath.Join(t.TempDir(), "menu.jpg")
	f, err := os.Create(photo)
	if err != nil {
		t.Fatal(err)
	}
	if err := jpeg.Encode(f, image.NewYCbCr(image.Rect(0, 0, 4032, 3024), image.YCbCrSubsampleRatio420), nil); err != nil {
		t.Fatal(err)
	}
	f.Close()

	templates := loadTemplates(t)
	back, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir("../.."); err != nil {
		t.Fatal(err)
	}
	defer os.Chdir(back)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	base := "http://" + ln.Addr().String()
	t.Setenv("BASE_URL", base)
	srv := httptest.NewUnstartedServer(secureHandler(buildRoutes(render.NewRenderer(templates, false), pool), true))
	srv.Listener.Close()
	srv.Listener = ln
	srv.Start()
	defer srv.Close()

	allocCtx, cancelAlloc := chromeAllocator(ctx, chrome)
	defer cancelAlloc()
	bctx, cancel := newChrome(t, allocCtx)
	defer cancel()
	bctx, cancelT := context.WithTimeout(bctx, time.Minute)
	defer cancelT()
	run := func(what string, actions ...chromedp.Action) {
		t.Helper()
		if err := chromedp.Run(bctx, actions...); err != nil {
			var state string
			chromedp.Run(bctx, chromedp.Text("#state", &state, chromedp.ByQuery))
			t.Fatalf("%s: %v (%s)", what, err, state)
		}
	}
	// saved waits until the answer is stored and the page says so.
	saved := func(want string) chromedp.Action {
		return chromedp.ActionFunc(func(c context.Context) error {
			var got string
			for range 100 {
				if err := pool.QueryRow(ctx, `SELECT COALESCE(answers->>'payment', '') FROM owner_questionnaires WHERE workspace_id = $1`, ws).Scan(&got); err != nil {
					return err
				}
				if got == want {
					return chromedp.Poll(`document.getElementById("state").textContent === "Saved"`, nil).Do(c)
				}
				time.Sleep(100 * time.Millisecond)
			}
			return fmt.Errorf("stored %q, want %q", got, want)
		})
	}
	at := base + "/questions?t=" + token
	run("type", chromedp.EmulateViewport(390, 844, chromedp.EmulateMobile), chromedp.Navigate(at),
		chromedp.WaitVisible(`[name=payment]`, chromedp.ByQuery), chromedp.SendKeys(`[name=payment]`, "Cash only", chromedp.ByQuery), saved("Cash only"))
	run("type again after a save", chromedp.SendKeys(`[name=payment]`, " and cards", chromedp.ByQuery), saved("Cash only and cards"))
	run("a photo", chromedp.SetUploadFiles(`#f-menu`, []string{photo}, chromedp.ByQuery), chromedp.WaitVisible(`#q-menu .shots img`, chromedp.ByQuery),
		chromedp.Poll(`document.querySelector("#q-menu .shots img").complete && document.querySelector("#q-menu .shots img").naturalWidth === 2400`, nil))
	var payment string
	var wide bool
	run("a fresh page", chromedp.Navigate(at), chromedp.WaitVisible(`[name=payment]`, chromedp.ByQuery), chromedp.Value(`[name=payment]`, &payment, chromedp.ByQuery),
		chromedp.Evaluate(`[...document.querySelectorAll("input,textarea,button")].some(e => e.getBoundingClientRect().right > 390)`, &wide))
	if payment != "Cash only and cards" {
		t.Errorf("saved %q", payment)
	}
	if wide {
		t.Error("something sticks out past the edge of the phone")
	}
	run("send", chromedp.ScrollIntoView(`button.big`, chromedp.ByQuery), chromedp.Click(`button.big`, chromedp.ByQuery), chromedp.WaitVisible(`main > .card[role=status]`, chromedp.ByQuery))
	var shot []byte
	if dir := os.Getenv("QUESTION_PAGES"); dir != "" {
		run("picture", chromedp.FullScreenshot(&shot, 80))
		os.WriteFile(dir+"/phone.jpg", shot, 0o644)
	}
	var name string
	if err := pool.QueryRow(ctx, `SELECT answers->>'name' || '|' || (submitted_at IS NOT NULL) FROM owner_questionnaires WHERE workspace_id = $1`, ws).Scan(&name); err != nil || name != "Phone Kitchen|true" {
		t.Errorf("sent: %q %v", name, err)
	}
}
