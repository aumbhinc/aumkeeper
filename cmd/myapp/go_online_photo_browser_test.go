package main

import (
	"context"
	"image"
	"image/color"
	"image/jpeg"
	"net"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"aumkeeper/db"
	"aumkeeper/internal/render"

	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/chromedp"
)

// #1349: a phone photo the server would refuse (here wider than 8000
// pixels, as a 48-megapixel photo is) is made smaller in the browser, so
// the new owner reaches the review step. A file that is no picture still
// gets the server's message.
func TestGoOnlineShrinksLargePhotoInBrowser(t *testing.T) {
	dbURL, chrome := needBrowser(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	base := "http://" + ln.Addr().String()
	t.Setenv("BASE_URL", base)
	t.Setenv("ANTHROPIC_API_KEY", "")

	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_go_online_photo")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	owner := seedScreenshotData(t, ctx, pool)["owner"]
	templates := loadTemplates(t)
	t.Chdir("../..")
	srv := httptest.NewUnstartedServer(secureHandler(buildRoutes(render.NewRenderer(templates, false), pool), true))
	srv.Listener.Close()
	srv.Listener = ln
	srv.Start()
	defer srv.Close()

	dir := t.TempDir()
	wide := filepath.Join(dir, "IMG_0001.jpg")
	img := image.NewRGBA(image.Rect(0, 0, 8064, 120))
	for x := range 8064 {
		for y := range 120 {
			img.Set(x, y, color.RGBA{uint8(x), uint8(y), 90, 255})
		}
	}
	f, err := os.Create(wide)
	if err != nil {
		t.Fatal(err)
	}
	if err := jpeg.Encode(f, img, nil); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	text := filepath.Join(dir, "notes.jpg")
	if err := os.WriteFile(text, []byte("not a picture"), 0o600); err != nil {
		t.Fatal(err)
	}

	allocCtx, cancelAlloc := chromeAllocator(ctx, chrome)
	defer cancelAlloc()
	bctx, cancel := newChrome(t, allocCtx)
	defer cancel()
	bctx, cancelT := context.WithTimeout(bctx, 60*time.Second)
	defer cancelT()

	var where, message string
	if err := chromedp.Run(bctx,
		network.SetCookie("aumkeeper_session", owner).WithDomain("127.0.0.1").WithPath("/").WithHTTPOnly(true),
		chromedp.EmulateViewport(390, 844, chromedp.EmulateMobile),
		chromedp.Navigate(base+"/start/photo"),
		chromedp.SetUploadFiles("[data-go-photo] input[type=file]", []string{text}, chromedp.ByQuery),
		chromedp.WaitVisible(".commerce-error", chromedp.ByQuery),
		chromedp.Text(".commerce-error", &message, chromedp.ByQuery),
		chromedp.Navigate(base+"/start/photo"),
		chromedp.SetUploadFiles("[data-go-photo] input[type=file]", []string{wide}, chromedp.ByQuery),
		chromedp.WaitVisible(`form[action="/start/review"], .commerce-error`, chromedp.ByQuery),
		chromedp.Evaluate(`location.pathname`, &where),
	); err != nil {
		t.Fatal(err)
	}
	if message == "" {
		t.Error("a file that is no picture got no message")
	}
	if where != "/start/review" {
		t.Fatalf("the large photo ended at %s, want /start/review", where)
	}
	var width int
	if err := pool.QueryRow(ctx, `SELECT width FROM product_images ORDER BY updated_at DESC LIMIT 1`).Scan(&width); err != nil {
		t.Fatal(err)
	}
	if width != 2000 {
		t.Errorf("stored photo is %d pixels wide, want 2000", width)
	}
}
