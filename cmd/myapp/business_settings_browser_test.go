package main

import (
	"context"
	"fmt"
	"net"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"aumkeeper/db"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"

	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/chromedp"
)

// Business settings on a phone and a wide screen: nothing overflows, the
// example follows what is typed without saving it, a change to money asks
// first, and New sale then charges what the example said (#1535). Set
// SCREENSHOT_DIR to keep the pictures.
func TestBusinessSettingsInBrowser(t *testing.T) {
	dbURL, chrome := needBrowser(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	base := "http://" + ln.Addr().String()
	t.Setenv("BASE_URL", base)
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_biz_browser")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	repos := repository.New(pool)
	accounts := repository.NewAccountRepository(repos)
	signIn := func(email, country, code, token string) domain.Account {
		t.Helper()
		acct := newAccount(t, ctx, pool, email)
		if _, err := pool.Exec(ctx, `UPDATE workspaces SET country = $2, currency = $3 WHERE id = $1`, acct.Workspace.ID, country, code); err != nil {
			t.Fatal(err)
		}
		if err := accounts.CreateSession(ctx, acct.User.ID, scheduleTokenHash(token), nowPlusHour()); err != nil {
			t.Fatal(err)
		}
		return acct
	}
	npToken, usToken := strings.Repeat("n", 43), strings.Repeat("u", 43)
	np := signIn("asha@biz.test", "NP", "NPR", npToken)
	us := signIn("jane@biz.test", "US", "USD", usToken)
	if _, err := pool.Exec(ctx, `UPDATE workspaces SET sales_tax_rate = 8.25 WHERE id = $1`, us.Workspace.ID); err != nil {
		t.Fatal(err)
	}
	for _, email := range []string{"a.very.long.administrator.address@example-company.test", "bina@biz.test"} {
		u, err := accounts.UpsertUser(ctx, email)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `INSERT INTO workspace_members (workspace_id, user_id, role) VALUES ($1, $2, 'admin')`, np.Workspace.ID, u.ID); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := services.NewProductService(repository.NewProductRepository(repos)).CreateProduct(ctx, domain.Product{WorkspaceID: np.Workspace.ID, SKU: "SHAWL", Name: "Shawl", Price: 199.99, StockQuantity: 9}); err != nil {
		t.Fatal(err)
	}
	r := nprRenderer(t)
	t.Chdir("../..")
	srv := httptest.NewUnstartedServer(secureHandler(buildRoutes(r, pool), true))
	srv.Listener.Close()
	srv.Listener = ln
	srv.Start()
	defer srv.Close()
	allocCtx, cancelAlloc := chromeAllocator(ctx, chrome)
	defer cancelAlloc()
	bctx, cancel := newChrome(t, allocCtx)
	defer cancel()
	bctx, cancelT := context.WithTimeout(bctx, 120*time.Second)
	defer cancelT()

	run := func(what string, actions ...chromedp.Action) {
		t.Helper()
		if err := chromedp.Run(bctx, actions...); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	width := int64(0)
	// look checks that the page fits its screen, and keeps a picture.
	look := func(name string) {
		t.Helper()
		var wide []string
		run(name, chromedp.Evaluate(`(() => {
			const w = document.documentElement.clientWidth, out = [];
			if (document.documentElement.scrollWidth > w) out.push("page " + document.documentElement.scrollWidth);
			for (const e of document.querySelectorAll("main *")) {
				const r = e.getBoundingClientRect();
				if (r.width && r.right > w + 1 && !e.closest(".table-scroll")) out.push(e.tagName + "." + e.className);
			}
			for (const e of document.querySelectorAll("main .table-scroll")) if (e.scrollWidth > e.clientWidth + 1) out.push("table " + e.scrollWidth + ">" + e.clientWidth);
			return out;
		})()`, &wide))
		if len(wide) > 0 {
			t.Errorf("%s at %dpx runs off the screen: %v", name, width, wide)
		}
		if dir := os.Getenv("SCREENSHOT_DIR"); dir != "" {
			var png []byte
			run(name, chromedp.FullScreenshot(&png, 90))
			if err := os.WriteFile(fmt.Sprintf("%s/%s-%d.png", dir, name, width), png, 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	cookie := func(token string) chromedp.Action {
		return network.SetCookie("aumkeeper_session", token).WithDomain("127.0.0.1").WithPath("/").WithHTTPOnly(true)
	}
	openAll := chromedp.Evaluate(`document.querySelectorAll("main details").forEach(d => d.open = true)`, nil)

	for _, width = range []int64{390, 1280} {
		size := chromedp.EmulateViewport(width, 844)
		run("US page", size, cookie(usToken), chromedp.Navigate(base+settingsPath), chromedp.WaitVisible("h1", chromedp.ByQuery))
		look("us-first-look")
		run("Nepal page", cookie(npToken), chromedp.Navigate(base+settingsPath), chromedp.WaitVisible("h1", chromedp.ByQuery))
		look("np-first-look")
		run("everything open", openAll)
		look("np-all-open")
	}

	// On the phone: type a setting, watch the example, save, confirm.
	width = 390
	var example string
	run("typing", chromedp.EmulateViewport(width, 844), chromedp.Navigate(base+settingsPath),
		chromedp.Click("#change > summary", chromedp.ByQuery),
		chromedp.Click(`input[name="registration"][value="registered"]`, chromedp.ByQuery),
		chromedp.Click("#useSuggested", chromedp.ByQuery),
		chromedp.Click(`input[name="inclusive"][value="1"]`, chromedp.ByQuery),
		chromedp.WaitVisible("#noTax", chromedp.ByQuery),
		chromedp.Click(`input[name="no_tax"][value="reduce"]`, chromedp.ByQuery),
		chromedp.Poll(`document.getElementById("bsExamples").textContent.includes("88.50")`, nil, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Text("#bsExamples", &example, chromedp.ByQuery))
	for _, want := range []string{"Rs 100.00", "Rs 11.50", "Rs 88.50", "Rs 90.00"} {
		if !strings.Contains(example, want) {
			t.Errorf("live example %q is missing %q", example, want)
		}
	}
	look("np-typing")
	if got := taxOf(t, pool, np.Workspace.ID); got != "||0.000" {
		t.Fatalf("typing saved %q", got)
	}
	run("asking", chromedp.Click(`#bsForm button[value="save"]`, chromedp.ByQuery), chromedp.WaitVisible("#ask-title", chromedp.ByQuery))
	look("np-asking")
	run("saving", chromedp.Click(`button[value="confirm"]`, chromedp.ByQuery), chromedp.WaitVisible(".alert-notice", chromedp.ByQuery), openAll)
	look("np-saved")
	run("summary", chromedp.Navigate(base+settingsPath+"/summary"), chromedp.WaitVisible("h1", chromedp.ByQuery))
	look("np-summary")

	// New sale works out the same totals as the server: 199.99 less the
	// 23.01 of VAT inside it.
	var label, tax, total string
	run("sale with no VAT", chromedp.EmulateViewport(1280, 900), chromedp.Navigate(base+"/addorder"),
		chromedp.Click(`.tile[data-name="Shawl"]`, chromedp.ByQuery),
		chromedp.Click("#more > summary", chromedp.ByQuery),
		chromedp.Click("#exempt", chromedp.ByQuery),
		chromedp.Text("#lTaxSum", &label, chromedp.ByQuery), chromedp.Text("#sTaxSum", &tax, chromedp.ByQuery), chromedp.Text("#sTotal", &total, chromedp.ByQuery))
	width = 1280
	look("np-new-sale")
	if label != "VAT (removed)" || !strings.HasSuffix(tax, "23.01") || !strings.HasPrefix(tax, "−") || !strings.HasSuffix(total, "176.98") {
		t.Errorf("New sale shows %q %q, total %q", label, tax, total)
	}
	run("charging", chromedp.Click("#charge", chromedp.ByQuery), chromedp.Click("#quick button", chromedp.ByQuery),
		chromedp.Click("#complete", chromedp.ByQuery), chromedp.WaitVisible(".paper", chromedp.ByQuery))
	look("np-receipt")
	var charged, removed float64
	if err := pool.QueryRow(ctx, `SELECT total::float8, tax_removed::float8 FROM orders WHERE workspace_id = $1`, np.Workspace.ID).Scan(&charged, &removed); err != nil || charged != 176.98 || removed != 23.01 {
		t.Errorf("charged %v, removed %v, %v", charged, removed, err)
	}
}
