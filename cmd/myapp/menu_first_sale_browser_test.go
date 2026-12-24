package main

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"aumkeeper/db"
	"aumkeeper/internal/render"

	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/chromedp"
)

// From an empty business to a receipt with a photographed menu (#1103), in
// Chrome at phone size, as the owner does it: every step is a tap or typing
// on a page they can see. It logs what the journey asks of a person (taps,
// characters, pages) and what the software takes, apart from the model.
//
// The model's answer is scripted and comes after MENU_MODEL_SECONDS (none by
// default), so this proves the path and its cost in taps. How long a real
// reading takes is cmd/menueval's to say, and how long a person takes is
// measured with a person (docs/task-timing.md).
func TestMenuPhotoToFirstSaleInBrowser(t *testing.T) {
	for _, c := range []struct {
		name, truth, file string
		typePrices        bool
	}{
		{"a menu with prices", "sample-photo.json", "sample-menu.jpg", false},
		{"a brand's menu without prices", "krispy-krunchy-web.json", "sample-menu.pdf", true},
	} {
		t.Run(c.name, func(t *testing.T) { menuToFirstSale(t, c.truth, c.file, c.typePrices) })
	}
}

func menuToFirstSale(t *testing.T, truth, file string, typePrices bool) {
	dbURL, chrome := needBrowser(t)
	cases, err := filepath.Abs("../menueval/testdata")
	if err != nil {
		t.Fatal(err)
	}
	answer, products := scriptedMenuAnswer(t, filepath.Join(cases, truth))
	delay := time.Duration(0)
	if n, err := strconv.Atoi(os.Getenv("MENU_MODEL_SECONDS")); err == nil {
		delay = time.Duration(n) * time.Second
	}
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(delay)
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"id": "m", "type": "message", "role": "assistant", "model": "m", "stop_reason": "end_turn",
			"usage": map[string]int{"input_tokens": 1, "output_tokens": 1}, "content": []any{map[string]string{"type": "text", "text": answer}}})
	}))
	defer provider.Close()
	t.Setenv("ANTHROPIC_API_KEY", "test-not-used")
	t.Setenv("ANTHROPIC_BASE_URL", provider.URL)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	base := "http://" + ln.Addr().String()
	t.Setenv("BASE_URL", base)

	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	pool := isolatedPool(t, ctx, dbURL, "e2e_menu_first_sale")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	session := seedScreenshotData(t, ctx, pool)["empty"]
	templates := loadTemplates(t)
	back, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir("../.."); err != nil {
		t.Fatal(err)
	}
	defer os.Chdir(back)
	srv := httptest.NewUnstartedServer(secureHandler(buildRoutes(render.NewRenderer(templates, false), pool), true))
	srv.Listener.Close()
	srv.Listener = ln
	srv.Start()
	defer srv.Close()
	worker := make(chan struct{})
	go func() { // as main starts it
		defer close(worker)
		newProductImports(pool).Run(ctx, 2*time.Second)
	}()
	defer func() { stop(); <-worker }()

	allocCtx, cancelAlloc := chromeAllocator(context.Background(), chrome)
	defer cancelAlloc()
	bctx, cancel := newChrome(t, allocCtx)
	defer cancel()
	bctx, cancelT := context.WithTimeout(bctx, 2*time.Minute+delay)
	defer cancelT()

	taps, typed, waited := 0, 0, time.Duration(0)
	run := func(what string, actions ...chromedp.Action) {
		t.Helper()
		if err := chromedp.Run(bctx, actions...); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	// tap presses something visible and waits for what it leads to.
	tap := func(what, sel, then string) {
		t.Helper()
		taps++
		run(what, chromedp.WaitVisible(sel, chromedp.ByQuery), chromedp.ScrollIntoView(sel, chromedp.ByQuery), chromedp.Click(sel, chromedp.ByQuery))
		began := time.Now()
		run(what+": next", chromedp.WaitVisible(then, chromedp.ByQuery))
		took := time.Since(began)
		waited += took
		t.Logf("%-34s %5.1fs", what, took.Seconds())
	}
	run("open the dashboard",
		chromedp.EmulateViewport(390, 844, chromedp.EmulateMobile),
		// Without animation, so that a tap lands where it is aimed.
		emulation.SetEmulatedMedia().WithFeatures([]*emulation.MediaFeature{{Name: "prefers-reduced-motion", Value: "reduce"}}),
		network.SetCookie("aumkeeper_session", session).WithDomain("127.0.0.1").WithPath("/").WithHTTPOnly(true),
		chromedp.Navigate(base+"/dashboard"),
	)
	tap("Or photograph your menu", `.first-sale a[href="/products/import#menu"]`, `[data-menu-form]`)
	// Opening the camera, the shot and "Use photo" are three taps.
	taps += 3
	run("choose the photo", chromedp.SetUploadFiles(`#menu-file`, []string{filepath.Join(cases, file)}, chromedp.ByQuery))
	tap("Read this menu", `[data-menu-form] button[type=submit]`, `.menu-row`)

	var rows int
	run("count the items", chromedp.Evaluate(`document.querySelectorAll(".menu-row").length`, &rows))
	if rows != products {
		t.Fatalf("%d items to check, want %d", rows, products)
	}
	if typePrices {
		for n := range rows {
			taps++ // into the box
			typed += 4
			run("type a price", chromedp.SendKeys(`[name="price`+strconv.Itoa(n)+`"]`, "4.99", chromedp.ByQuery))
		}
	}
	taps++
	run("the prices are right", chromedp.Click(`[name="confirmed"]`, chromedp.ByQuery))
	tap("Add to my products", `.actions button[value="add"]`, `a.btn-primary[href="/addorder"]`)
	tap("Start a sale", `a.btn-primary[href="/addorder"]`, `.tile`)
	taps++
	run("tap a dish", chromedp.Click(`.tile`, chromedp.ByQuery), chromedp.Poll(`document.getElementById("barCount").textContent !== "Cart is empty"`, nil))
	tap("Charge", `#barCharge`, `#quick button`)
	taps++
	run("exact cash", chromedp.Click(`#quick button`, chromedp.ByQuery), chromedp.Poll(`document.getElementById("complete").getAttribute("aria-disabled") === "false"`, nil))
	taps++
	run("complete the sale", chromedp.Click(`#complete`, chromedp.ByQuery))
	began := time.Now()
	for path := ""; !strings.HasSuffix(path, "/receipt"); {
		if time.Since(began) > 20*time.Second {
			t.Fatalf("no receipt: at %s", path)
		}
		_ = chromedp.Run(bctx, chromedp.Evaluate(`location.pathname`, &path)) // it may be navigating
	}
	waited += time.Since(began)

	var active, online, orders, stock int
	if err := pool.QueryRow(ctx, `SELECT count(*) FILTER (WHERE status = 'active' AND NOT track_stock), count(*) FILTER (WHERE online_published),
		(SELECT count(*) FROM orders o WHERE o.workspace_id = max(p.workspace_id) AND o.status = 'fulfilled'), COALESCE(SUM(abs(stock_quantity)), 0)
		FROM products p JOIN workspace_members m ON m.workspace_id = p.workspace_id JOIN users u ON u.id = m.user_id
		WHERE u.email = 'owner@new-business.example'`).Scan(&active, &online, &orders, &stock); err != nil {
		t.Fatal(err)
	}
	if active != products || online != 0 || orders != 1 || stock != 0 {
		t.Errorf("%d for sale (want %d), %d online, %d sales, %d stock", active, products, online, orders, stock)
	}
	t.Logf("JOURNEY %d products: %d taps, %d characters typed, %.1fs waiting for pages and the import (model answered after %s)", products, taps, typed, (waited - delay).Seconds(), delay)
	if software := waited - delay; software > 40*time.Second {
		t.Errorf("the software alone took %s of the owner's five minutes", software.Round(time.Second))
	}
}

// scriptedMenuAnswer is a perfect reading of a menueval case.
func scriptedMenuAnswer(t *testing.T, path string) (string, int) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var c struct{ Items []string }
	if err := json.Unmarshal(raw, &c); err != nil {
		t.Fatal(err)
	}
	type variant struct {
		Name  string `json:"name"`
		Price string `json:"price"`
	}
	type item struct {
		Name        string    `json:"name"`
		Category    string    `json:"category"`
		Price       string    `json:"price"`
		Description string    `json:"description"`
		Variants    []variant `json:"variants"`
	}
	var items []*item
	for _, line := range c.Items {
		p := append(strings.Split(line, "|"), "", "")
		name, size, price := strings.TrimSpace(p[0]), strings.TrimSpace(p[1]), strings.TrimSpace(p[2])
		if len(items) == 0 || items[len(items)-1].Name != name {
			items = append(items, &item{Name: name, Category: "Menu", Variants: []variant{}})
		}
		if last := items[len(items)-1]; size != "" {
			last.Variants = append(last.Variants, variant{size, price})
		} else {
			last.Price = price
		}
	}
	out, err := json.Marshal(map[string]any{"currency": "", "has_choices": false, "items": items})
	if err != nil {
		t.Fatal(err)
	}
	return string(out), len(c.Items)
}
