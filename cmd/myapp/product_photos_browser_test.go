package main

import (
	"context"
	"net"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"aumkeeper/db"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"

	"github.com/chromedp/cdproto/network"
	cdpruntime "github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/chromedp"
)

// On a phone-sized screen, an owner chooses several pictures, sees them
// grouped before anything is saved, ticks the confirmation and saves (#1652).
func TestProductPhotosInBrowser(t *testing.T) {
	dbURL, chrome := needBrowser(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	base := "http://" + ln.Addr().String()
	t.Setenv("BASE_URL", base)

	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_photos_browser")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	sessions := seedScreenshotData(t, ctx, pool)
	var ws int
	if err := pool.QueryRow(ctx, `SELECT m.workspace_id FROM workspace_members m JOIN users u ON u.id = m.user_id
		WHERE u.email = 'owner@corner-shop.example'`).Scan(&ws); err != nil {
		t.Fatal(err)
	}
	svc := services.NewProductService(repository.NewProductRepository(repository.New(pool)))
	ids := map[string]int{}
	for _, sku := range []string{"PHOTO-A", "PHOTO-B", "PHOTO-C"} {
		p, err := svc.CreateProduct(ctx, domain.Product{WorkspaceID: ws, Name: "Item " + sku, SKU: sku, Price: 1, Unit: "each", Status: "active"})
		if err != nil {
			t.Fatal(err)
		}
		ids[sku] = p.ID
	}
	kept := pngBytes(t, 9, 9)
	if _, err := svc.SetProductImage(ctx, ws, ids["PHOTO-B"], kept); err != nil {
		t.Fatal(err)
	}

	dir := t.TempDir()
	var paths []string
	for name, data := range map[string][]byte{
		"PHOTO-A.png":     pngBytes(t, 40, 40),
		"PHOTO-A (2).png": pngBytes(t, 41, 41),
		"PHOTO-B.png":     pngBytes(t, 42, 42),
		"PHOTO-C.png":     []byte("not a picture"),
		"nothing.png":     pngBytes(t, 43, 43),
	} {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
		paths = append(paths, path)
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
	var jsErrs []string
	chromedp.ListenTarget(bctx, func(ev any) {
		if e, ok := ev.(*cdpruntime.EventExceptionThrown); ok {
			jsErrs = append(jsErrs, e.ExceptionDetails.Text)
		}
	})

	var before struct {
		Matched, None, Have, Dup int
		Disabled                 bool
		Wide                     bool
		Small                    int
	}
	if err := chromedp.Run(bctx,
		chromedp.EmulateViewport(390, 844, chromedp.EmulateMobile),
		network.SetCookie("aumkeeper_session", sessions["owner"]).WithDomain("127.0.0.1").WithPath("/").WithHTTPOnly(true),
		chromedp.Navigate(base+"/products/photos"),
		chromedp.SetUploadFiles("#files", paths, chromedp.ByQuery),
		chromedp.WaitVisible("#group-matched .row", chromedp.ByQuery),
		chromedp.Evaluate(`(function () {
			var n = function (g) { return document.querySelectorAll("#group-" + g + " .row").length; };
			return { Matched: n("matched"), None: n("none"), Have: n("have"), Dup: n("dup"),
				Disabled: document.getElementById("save").disabled,
				Wide: document.documentElement.scrollWidth > window.innerWidth,
				Small: Array.prototype.filter.call(document.querySelectorAll("#check button, #check label.check, #files"), function (e) {
					return e.offsetParent && e.getBoundingClientRect().height < 44; }).length };
		})()`, &before),
	); err != nil {
		t.Fatal(err)
	}
	if before.Matched != 2 || before.None != 1 || before.Have != 1 || before.Dup != 1 || !before.Disabled || before.Wide || before.Small != 0 {
		t.Fatalf("check page: %+v; want 2 matched, 1 no match, 1 with a picture, 1 duplicate, Save off, no sideways scroll, no small targets", before)
	}
	saved := func() int {
		var n int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM product_images WHERE workspace_id = $1 AND product_id = ANY($2)`,
			ws, []int{ids["PHOTO-A"], ids["PHOTO-C"]}).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if saved() != 0 {
		t.Fatal("a picture was saved before the owner confirmed")
	}

	var summary string
	if err := chromedp.Run(bctx,
		chromedp.Click("#rights", chromedp.ByQuery),
		chromedp.Click("#save", chromedp.ByQuery),
		chromedp.WaitVisible("#summary p", chromedp.ByQuery),
		chromedp.Text("#summary p", &summary, chromedp.ByQuery),
	); err != nil {
		t.Fatal(err)
	}
	if summary != "1 saved, 3 skipped, 1 refused." {
		t.Errorf("summary %q", summary)
	}
	if saved() != 1 {
		t.Error("only PHOTO-A should have a new picture")
	}
	img, err := svc.ProductImage(ctx, ws, ids["PHOTO-A"])
	if err != nil || img.Width != 40 {
		t.Errorf("PHOTO-A should have the plain-named file: width %d, %v", img.Width, err)
	}
	if img, err := svc.ProductImage(ctx, ws, ids["PHOTO-B"]); err != nil || img.Width != 9 {
		t.Errorf("PHOTO-B should keep its picture: width %d, %v", img.Width, err)
	}
	if len(jsErrs) > 0 {
		t.Errorf("script errors: %q", jsErrs)
	}
}
