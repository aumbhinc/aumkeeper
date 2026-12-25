package main

import (
	"bytes"
	"context"
	"fmt"
	"html"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"

	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/cdproto/network"
	cdpruntime "github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/chromedp"
)

var filterShows = []string{repository.ShowNoPhoto, repository.ShowNoPrice, repository.ShowBelowCost}

// seedFilters gives a large-catalog fixture products that fall under the No
// photo, No price and Below cost filters (#1670), in both businesses.
func seedFilters(t *testing.T, ctx context.Context, s largeCatalog) {
	t.Helper()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := s.pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%v\n%s", err, sql)
		}
	}
	// id % 11: no price; % 13: a cent under cost; % 17: price equals cost,
	// which is not below it; % 19: no recorded cost.
	exec(`UPDATE products SET price = 0 WHERE id % 11 = 0`)
	exec(`UPDATE products SET price = 7.76 WHERE id % 13 = 0 AND id % 11 <> 0`)
	exec(`UPDATE products SET price = 7.77 WHERE id % 17 = 0 AND id % 11 <> 0 AND id % 13 <> 0`)
	exec(`UPDATE products SET cost = 0 WHERE id % 19 = 0`)
	exec(`INSERT INTO product_images (product_id, workspace_id, content_type, data, width, height)
		SELECT id, workspace_id, 'image/png', '\x89504e47'::bytea, 1, 1 FROM products WHERE id % 3 = 0`)
	// The rival has one of each, which must never be counted for the owner.
	exec(`INSERT INTO products (workspace_id, sku, name, price, cost)
		SELECT workspace_id, 'R-LOSS', 'Zebra rival loss', 1, 9 FROM products WHERE id = $1
		UNION ALL SELECT workspace_id, 'R-FREE', 'Zebra rival free', 0, 0 FROM products WHERE id = $1`, s.rival)
}

// wantFilters is each filter's products, by the rule written out in plain SQL.
func wantFilters(t *testing.T, ctx context.Context, s largeCatalog) map[string]int {
	t.Helper()
	var photo, price, below int
	if err := s.pool.QueryRow(ctx, `SELECT
		count(*) FILTER (WHERE NOT EXISTS (SELECT 1 FROM product_images i WHERE i.product_id = p.id)),
		count(*) FILTER (WHERE price = 0),
		count(*) FILTER (WHERE cost > 0 AND price < cost)
		FROM products p WHERE workspace_id = $1 AND status = 'active'`, s.ws).Scan(&photo, &price, &below); err != nil {
		t.Fatal(err)
	}
	if photo == 0 || price == 0 || below == 0 {
		t.Fatalf("no photo %d, no price %d, below cost %d: this test checks nothing", photo, price, below)
	}
	return map[string]int{repository.ShowNoPhoto: photo, repository.ShowNoPrice: price, repository.ShowBelowCost: below}
}

var segLabels = map[string]string{repository.ShowNoPhoto: "No photo", repository.ShowNoPrice: "No price", repository.ShowBelowCost: "Below cost"}

// The counts on the page and what the server lists agree with the rule, for a
// catalog sent whole and for a paged one; a member gets nothing about cost;
// another business is never counted (#1670).
func TestProductFilters(t *testing.T) {
	ctx := context.Background()
	for _, size := range []struct {
		schema string
		n      int
		paged  bool
	}{{"filters_small", 200, false}, {"filters_large", 700, true}} {
		t.Run(size.schema, func(t *testing.T) {
			s := newLargeCatalog(t, ctx, largeCatalogDB(t), size.schema, size.n)
			seedFilters(t, ctx, s)
			want := wantFilters(t, ctx, s)

			page := s.owner.page("/products")
			if strings.Contains(page, "data-found=") != size.paged {
				t.Fatalf("paged is %v, want %v", !size.paged, size.paged)
			}
			for _, show := range filterShows {
				button := fmt.Sprintf(`data-seg="%s" aria-pressed="false">%s<span class="n">%d</span>`, show, segLabels[show], want[show])
				if !strings.Contains(page, button) {
					t.Errorf("/products lacks %s", button)
				}
				seen := map[int]bool{}
				for offset := "0"; offset != "0" || len(seen) == 0; {
					body := s.owner.page("/products/rows?show=" + show + "&offset=" + offset)
					if !strings.Contains(body, fmt.Sprintf(`data-found="%d"`, want[show])) {
						t.Fatalf("%s: want %d found, got %.80s", show, want[show], body)
					}
					for _, id := range itemIDs(body) {
						seen[id] = true
					}
					offset = regexp.MustCompile(`data-next="(\d+)"`).FindStringSubmatch(body)[1]
				}
				if len(seen) != want[show] || seen[s.rival] {
					t.Errorf("%s lists %d products, want %d of this business", show, len(seen), want[show])
				}
			}

			// A product with no recorded cost is never below cost.
			var free int
			if err := s.pool.QueryRow(ctx, `UPDATE products SET cost = 0, price = 0 WHERE id = $1 RETURNING id`, s.zinnia).Scan(&free); err != nil {
				t.Fatal(err)
			}
			row := s.owner.page(fmt.Sprintf("/products/rows?product=%d", free))
			if strings.Contains(row, "data-below") || strings.Contains(row, "Below cost") || strings.Contains(row, "% margin") {
				t.Errorf("a product with no cost has cost figures: %s", row)
			}
			if _, err := s.pool.Exec(ctx, `UPDATE products SET cost = 10, price = 8 WHERE id = $1`, s.zebra); err != nil {
				t.Fatal(err)
			}
			row = s.owner.page(fmt.Sprintf("/products/rows?product=%d", s.zebra))
			for _, w := range []string{`data-margin="-25"`, `data-markup="-20"`, `data-below="1"`, `class="below">Below cost`, `-25% margin`} {
				if !strings.Contains(row, w) {
					t.Errorf("the owner's row below cost lacks %s", w)
				}
			}

			// A member: no cost, margin, markup or below cost in what is sent.
			// 6.43 is a cost that is nobody's price.
			if _, err := s.pool.Exec(ctx, `UPDATE products SET cost = 6.43 WHERE workspace_id = $1 AND cost > 0 AND id <> $2`, s.ws, s.zebra); err != nil {
				t.Fatal(err)
			}
			leak := regexp.MustCompile(`data-below=|data-markup=|data-margin="[^"]|data-cost-text="[^"]|class="below"|class="stock margin"|data-seg="belowcost"|% margin|6\.43`)
			for _, path := range []string{"/products", "/products/rows", "/products/rows?show=nophoto", "/products/rows?show=noprice",
				fmt.Sprintf("/products/rows?product=%d", s.zebra), "/products/photograph"} {
				if m := leak.FindString(s.member.page(path)); m != "" {
					t.Errorf("GET %s sends a member %q", path, m)
				}
			}
			if rec := s.member.do(http.MethodGet, "/products/rows?show=belowcost", nil); rec.Code != http.StatusForbidden {
				t.Errorf("a member asking for the below cost list: %d", rec.Code)
			}
		})
	}
}

// upload posts a picture as the walk and the product sheet do.
func upload(c shopClient, path string, data []byte) *httptest.ResponseRecorder {
	c.t.Helper()
	var body bytes.Buffer
	w := multipart.NewWriter(&body)
	f, err := w.CreateFormFile("image", "photo.png")
	if err != nil {
		c.t.Fatal(err)
	}
	f.Write(data)
	w.Close()
	req := httptest.NewRequest(http.MethodPost, "https://app.test"+path, &body)
	req.AddCookie(&http.Cookie{Name: "aumkeeper_session", Value: c.token})
	req.Header.Set("Content-Type", w.FormDataContentType())
	req.Header.Set("Origin", "https://app.test")
	rec := httptest.NewRecorder()
	c.app.ServeHTTP(rec, req)
	return rec
}

var (
	walkUpload = regexp.MustCompile(`action="([^"]+)" id="walk-form"`)
	walkSkip   = regexp.MustCompile(`id="walk-skip" href="([^"]+)"`)
)

func submatch(t *testing.T, re *regexp.Regexp, body string) string {
	t.Helper()
	m := re.FindStringSubmatch(body)
	if m == nil {
		t.Fatalf("no %s in the page", re)
	}
	return html.UnescapeString(m[1])
}

// The walk goes through products without a photo in name order, past an
// upload and past a skip, stays on a product whose picture is refused, keeps
// the search and category it began with, and is one business's only (#1670).
func TestPhotographWalk(t *testing.T) {
	ctx := context.Background()
	s := newLargeCatalog(t, ctx, largeCatalogDB(t), "photo_walk", 0)
	add := func(name, category string) int {
		t.Helper()
		var id int
		if err := s.pool.QueryRow(ctx, `INSERT INTO products (workspace_id, sku, name, category, price) VALUES ($1, $2, $2, $3, 1) RETURNING id`,
			s.ws, name, category).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	apple, banana, cherry := add("Apple", "Fruit"), add("banana", "Fruit"), add("Cherry", "Other")
	heading := func(body string) string {
		return submatch(t, regexp.MustCompile(`id="walk-name">([^<]*)<`), body)
	}

	body := s.owner.page("/products/photograph")
	// Apple, banana, Cherry, Zebra ginger beer, Zinnia seeds; not the retired one.
	if heading(body) != "Apple" || !strings.Contains(body, "5 left without a photo") || !strings.Contains(body, "All active products") {
		t.Fatalf("the walk starts wrong:\n%s", body)
	}

	// A refused picture: say why, same product.
	rec := upload(s.owner, submatch(t, walkUpload, body), []byte("not a picture"))
	back := s.owner.page(rec.Header().Get("Location"))
	if heading(back) != "Apple" || !strings.Contains(back, "Choose a JPEG, PNG, GIF or WebP picture") {
		t.Fatalf("after a refused picture: %s", rec.Header().Get("Location"))
	}

	rec = upload(s.owner, submatch(t, walkUpload, body), pngBytes(t, 40, 30))
	if rec.Code != http.StatusSeeOther || !strings.HasPrefix(rec.Header().Get("Location"), "/products/photograph?saved=1") {
		t.Fatalf("upload: %d to %q", rec.Code, rec.Header().Get("Location"))
	}
	body = s.owner.page(rec.Header().Get("Location"))
	if heading(body) != "banana" || !strings.Contains(body, "4 left without a photo") || !strings.Contains(body, "Photo saved.") {
		t.Fatalf("after the upload:\n%s", body)
	}

	body = s.owner.page(submatch(t, walkSkip, body))
	if heading(body) != "Cherry" || !strings.Contains(body, "4 left without a photo") {
		t.Fatalf("after the skip:\n%s", body)
	}
	// An upload after a skip does not go back to the skipped one.
	rec = upload(s.owner, submatch(t, walkUpload, body), pngBytes(t, 40, 30))
	body = s.owner.page(rec.Header().Get("Location"))
	if heading(body) != "Zebra ginger beer" || !strings.Contains(body, "Barcode 049000099991") {
		t.Fatalf("after uploading past a skip:\n%s", body)
	}
	body = s.owner.page(submatch(t, walkSkip, body))
	end := s.owner.page(submatch(t, walkSkip, body))
	if !strings.Contains(end, "That was the last one") || !strings.Contains(end, "3 products still have no photo") {
		t.Fatalf("the end:\n%s", end)
	}

	// Narrowed by category and search, through an upload.
	body = s.owner.page("/products/photograph?category=fruit&q=ban")
	if heading(body) != "banana" || !strings.Contains(body, "1 left without a photo") {
		t.Fatalf("narrowed walk:\n%s", body)
	}
	rec = upload(s.owner, submatch(t, walkUpload, body), pngBytes(t, 40, 30))
	if got := rec.Header().Get("Location"); got != "/products/photograph?category=fruit&q=ban&saved=1" {
		t.Fatalf("narrowed upload goes to %q", got)
	}
	if body = s.owner.page(rec.Header().Get("Location")); !strings.Contains(body, "No products left to photograph") {
		t.Fatalf("narrowed walk did not finish:\n%s", body)
	}

	// Another business: its own walk only, and no way into this one's.
	rival := signInRival(t, ctx, s)
	for _, path := range []string{"/products/photograph", fmt.Sprintf("/products/photograph?after=%d", cherry), "/products/photograph?q=Apple"} {
		got := rival.page(path)
		for _, name := range []string{"Apple", "banana", "Cherry", "Zebra ginger beer", "Zinnia"} {
			if strings.Contains(got, `id="walk-name">`+name) {
				t.Errorf("GET %s shows another business %q", path, name)
			}
		}
	}
	if !strings.Contains(rival.page("/products/photograph"), "1 left without a photo") {
		t.Error("the rival's count includes another business's products")
	}
	if got := s.owner.page(fmt.Sprintf("/products/photograph?after=%d", s.rival)); heading(got) != "Zebra ginger beer" {
		t.Errorf("skipping past another business's product starts at %q", heading(got))
	}
	if rec := upload(rival, fmt.Sprintf("/products/%d/image?from=photograph", s.zinnia), pngBytes(t, 4, 4)); rec.Code != http.StatusNotFound {
		t.Errorf("another business added a picture: %d", rec.Code)
	}
	var pictures []int
	rows, err := s.pool.Query(ctx, `SELECT product_id FROM product_images WHERE workspace_id = $1 ORDER BY 1`, s.ws)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var id int
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		pictures = append(pictures, id)
	}
	want := []int{apple, banana, cherry}
	slices.Sort(want)
	if !slices.Equal(pictures, want) {
		t.Errorf("pictures on %v, want %v", pictures, want)
	}
}

func signInRival(t *testing.T, ctx context.Context, s largeCatalog) shopClient {
	t.Helper()
	var userID int
	if err := s.pool.QueryRow(ctx, `SELECT id FROM users WHERE email = 'rival@large.example'`).Scan(&userID); err != nil {
		t.Fatal(err)
	}
	tok := strings.Repeat("r", 43)
	if err := repository.NewAccountRepository(repository.New(s.pool)).CreateSession(ctx, userID, scheduleTokenHash(tok), time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	return shopClient{t: t, app: s.app, token: tok}
}

// On a phone: the filter bar's own filtering agrees with the server's counts,
// and the walk takes photos one product after another, staying put when a
// save fails (#1670). The times logged are a script's, not a person's.
func TestProductFiltersAndWalkInBrowser(t *testing.T) {
	dbURL, chrome := needBrowser(t)
	ctx := context.Background()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	base := "http://" + ln.Addr().String()
	t.Setenv("BASE_URL", base)
	s := newLargeCatalog(t, ctx, dbURL, "e2e_filters", 60)
	seedFilters(t, ctx, s)
	want := wantFilters(t, ctx, s)
	photo := filepath.Join(t.TempDir(), "photo.png")
	if err := os.WriteFile(photo, pngBytes(t, 1200, 900), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir("../..")
	var down atomic.Bool
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if down.Load() && r.Method == http.MethodPost {
			panic(http.ErrAbortHandler) // the connection drops
		}
		s.app.ServeHTTP(w, r)
	}))
	srv.Listener.Close()
	srv.Listener = ln
	srv.Start()
	t.Cleanup(srv.Close)
	allocCtx, cancelAlloc := chromeAllocator(ctx, chrome)
	t.Cleanup(cancelAlloc)
	bctx, cancel := newChrome(t, allocCtx)
	t.Cleanup(cancel)
	bctx, cancelT := context.WithTimeout(bctx, 120*time.Second)
	t.Cleanup(cancelT)
	chromedp.ListenTarget(bctx, func(ev any) {
		if e, ok := ev.(*cdpruntime.EventExceptionThrown); ok {
			t.Errorf("script error: %s", e.ExceptionDetails.Error())
		}
	})
	run := func(what string, actions ...chromedp.Action) {
		t.Helper()
		if err := chromedp.Run(bctx, actions...); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	// wait looks until expr is true, across the walk's page loads.
	wait := func(what, expr string) {
		t.Helper()
		for end := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
			var ok bool
			err := chromedp.Run(bctx, chromedp.Evaluate("!!("+expr+")", &ok))
			if ok {
				return
			}
			if time.Now().After(end) {
				t.Fatalf("%s: still not true (%v)", what, err)
			}
		}
	}
	eval := func(expr string, out any) { t.Helper(); run(expr, chromedp.Evaluate(expr, out)) }
	run("sign in", chromedp.EmulateViewport(390, 844, chromedp.EmulateMobile, chromedp.EmulateTouch),
		emulation.SetFocusEmulationEnabled(true),
		network.SetCookie("aumkeeper_session", s.owner.token).WithDomain("127.0.0.1").WithPath("/").WithHTTPOnly(true))

	// The filtering done in the browser lists as many as the server counts.
	run("products", chromedp.Navigate(base+"/products"), chromedp.WaitVisible(`[data-seg="nophoto"]`, chromedp.ByQuery))
	for _, show := range filterShows {
		var shown int
		run(show, chromedp.Evaluate(`document.querySelector('[data-seg="`+show+`"]').click()`, nil),
			chromedp.Evaluate(`document.querySelectorAll("#list .item:not([hidden])").length`, &shown))
		_, served, err := services.NewProductService(repository.NewProductRepository(repository.New(s.pool))).
			SearchProducts(ctx, s.ws, repository.ProductQuery{Show: show})
		if err != nil {
			t.Fatal(err)
		}
		if shown != want[show] || served != want[show] {
			t.Errorf("%s: browser shows %d, server finds %d, want %d", show, shown, served, want[show])
		}
	}

	// Six filters on the narrowest phone: the bar scrolls, the page does not.
	run("360", chromedp.EmulateViewport(360, 740, chromedp.EmulateMobile, chromedp.EmulateTouch),
		chromedp.Navigate(base+"/products?show=belowcost"), chromedp.WaitVisible(`[data-seg="belowcost"]`, chromedp.ByQuery))
	var layout struct {
		Page, Low float64
		InSight   bool
	}
	eval(`(() => { const bar = document.querySelector(".segmented"), b = bar.querySelector('[aria-pressed="true"]').getBoundingClientRect(), r = bar.getBoundingClientRect();
		return {Page: document.documentElement.scrollWidth, Low: Math.min(...[...bar.querySelectorAll("button")].map(x => x.offsetHeight)),
			InSight: b.left >= r.left - 1 && b.right <= r.right + 1} })()`, &layout)
	if layout.Page > 360 || layout.Low < 44 || !layout.InSight {
		t.Errorf("at 360 px: page %v wide, smallest filter %v high, chosen one in sight %v", layout.Page, layout.Low, layout.InSight)
	}

	run("390", chromedp.EmulateViewport(390, 844, chromedp.EmulateMobile, chromedp.EmulateTouch),
		chromedp.Navigate(base+"/products?show=nophoto"),
		chromedp.WaitVisible(`#photograph`, chromedp.ByQuery), chromedp.Click(`#photograph`, chromedp.ByQuery),
		chromedp.WaitVisible(`#walk-name`, chromedp.ByQuery))
	var camera struct {
		Capture string
		Height  float64
	}
	eval(`(() => { const i = document.getElementById("walk-camera"); return {Capture: i.getAttribute("capture"), Height: i.parentElement.offsetHeight} })()`, &camera)
	if camera.Capture != "environment" || camera.Height < 120 {
		t.Errorf("the camera button: %+v", camera)
	}
	current := func() (name string, left int) {
		t.Helper()
		var text string
		run("read", chromedp.Text(`#walk-name`, &name, chromedp.ByQuery), chromedp.Text(`#walk-left`, &text, chromedp.ByQuery))
		left, _ = strconv.Atoi(strings.Fields(text)[0])
		return name, left
	}
	moved := func(from string) string {
		return fmt.Sprintf(`document.getElementById("walk-name") && document.getElementById("walk-name").textContent !== %q`, from)
	}

	for i := range 3 {
		name, left := current()
		start := time.Now()
		run("photo", chromedp.SetUploadFiles(`#walk-camera`, []string{photo}, chromedp.ByQuery))
		wait("the next product", moved(name))
		t.Logf("product %d: %v from picture chosen to next product on screen (a script's time, not a person's)", i+1, time.Since(start).Round(time.Millisecond))
		if _, now := current(); now != left-1 {
			t.Errorf("%d left after %d", now, left)
		}
	}

	name, left := current()
	run("skip", chromedp.Click(`#walk-skip`, chromedp.ByQuery))
	wait("after skip", moved(name))
	if _, now := current(); now != left {
		t.Errorf("a skip changed the count from %d to %d", left, now)
	}

	name, left = current()
	down.Store(true)
	run("photo with no connection", chromedp.SetUploadFiles(`#walk-camera`, []string{photo}, chromedp.ByQuery))
	wait("the failure", `!document.getElementById("walk-error").hidden`)
	var said string
	run("why", chromedp.Text(`#walk-error`, &said, chromedp.ByQuery))
	if now, _ := current(); now != name || !strings.Contains(said, "wasn’t saved") {
		t.Errorf("after a failed save: on %q, saying %q", now, said)
	}
	down.Store(false)
	run("try again", chromedp.Click(`#walk-retry`, chromedp.ByQuery))
	wait("saved on retry", moved(name))
	if _, now := current(); now != left-1 {
		t.Errorf("%d left after a retry from %d", now, left)
	}
}
