package main

import (
	"context"
	"fmt"
	"net"
	"net/http"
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

// On a phone, an owner records a five-line invoice (#1733), and an invoice
// Aum read opens the same form filled in. The time logged is the page's and
// the script's, not a person's typing. Set SCREENSHOT_DIR to keep pictures.
func TestPurchaseInOneStepInBrowser(t *testing.T) {
	dbURL, chrome := needBrowser(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	base := "http://" + ln.Addr().String()
	t.Setenv("BASE_URL", base)
	t.Setenv("ANTHROPIC_API_KEY", "test-not-used")
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_buy_browser")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	acct := newAccount(t, ctx, pool, "allnight@buy.test")
	products := repository.NewProductRepository(repository.New(pool))
	names := []string{"Beef jerky", "Burger buns", "Fryer oil", "Cola 20oz", "Motor oil"}
	var first int
	for i, name := range names {
		p, err := products.Create(ctx, domain.Product{WorkspaceID: acct.Workspace.ID, SKU: fmt.Sprintf("GAS-%d", i), Name: name, Unit: "each", Price: 5, Cost: 1, StockQuantity: 3, Status: domain.ProductStatusActive}, acct.User)
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			first = p.ID
		}
	}
	token := strings.Repeat("g", 43)
	if err := repository.NewAccountRepository(repository.New(pool)).CreateSession(ctx, acct.User.ID, scheduleTokenHash(token), nowPlusHour()); err != nil {
		t.Fatal(err)
	}
	r := render.NewRenderer(loadTemplates(t), true)
	t.Chdir("../..")
	routes := buildRoutes(r, pool)
	// Aum's answer to a command, as the router gives it for an invoice.
	answer := fmt.Sprintf(`{"kind":"invoice_draft","message":"Check these invoice lines.","invoice":{"supplier":"Night Owl Foods","unresolved":1,"lines":[
		{"description":"JERKY CS12","quantity":2,"unit_cost":25,"units_per_case":12,"status":"matched","match":{"product_id":%d,"name":"Beef jerky","units":24,"price":5,"new_unit_cost":2.0833}},
		{"description":"9912345 JERKY CASE","quantity":2,"unit_cost":25,"status":"matched","match":{"product_id":%d,"name":"Beef jerky","units":2,"price":5,"new_unit_cost":25,"flags":["margin_drop","below_cost"]}},
		{"description":"MYSTERY BOX","quantity":1,"unit_cost":4,"status":"unmatched"}]}}`, first, first)
	photo := `{"message":"Check these lines.","draft":{"supplier":"Night Owl Foods","invoice_number":"NO-77","subtotal":5400,"total":5400,"uncertain":[],"problems":[],"lines":[
		{"description":"JERKY CS12","quantity":2,"pack_size":12,"unit_cost":2500,"uncertain":[]}]}}`
	srv := httptest.NewUnstartedServer(secureHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/assistant/command" {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, answer)
			return
		}
		if r.URL.Path == "/assistant/invoice-photo" {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, photo)
			return
		}
		routes.ServeHTTP(w, r)
	}), true))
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
	look := func(name string) {
		t.Helper()
		var over int64
		run(name, chromedp.Evaluate(`document.documentElement.scrollWidth - document.documentElement.clientWidth`, &over))
		if over > 0 {
			t.Errorf("%s runs %dpx off the screen", name, over)
		}
		if dir := os.Getenv("SCREENSHOT_DIR"); dir != "" {
			var png []byte
			run(name, chromedp.FullScreenshot(&png, 90))
			if err := os.WriteFile(fmt.Sprintf("%s/%s-390.png", dir, name), png, 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}

	run("open", chromedp.EmulateViewport(390, 844),
		network.SetCookie("aumkeeper_session", token).WithDomain("127.0.0.1").WithPath("/").WithHTTPOnly(true),
		chromedp.Navigate(base+"/purchasing/buy"), chromedp.WaitVisible("#pb-form", chromedp.ByQuery))
	start := time.Now()
	run("supplier", chromedp.SendKeys(`input[name="supplierName"]`, "Night Owl Foods", chromedp.ByQuery))
	for i, name := range names {
		row := fmt.Sprintf(".pb-row:nth-child(%d) ", i+1)
		run(name, chromedp.SendKeys(row+`[name="item"]`, name, chromedp.ByQuery), chromedp.SendKeys(row+`[name="units"]`, "12", chromedp.ByQuery),
			chromedp.SendKeys(row+`[name="cost"]`, "1.10", chromedp.ByQuery))
	}
	var total, sum, focused string
	run("total", chromedp.Value(`input[name="total"]`, &total, chromedp.ByQuery), chromedp.Text("#pb-sum", &sum, chromedp.ByQuery), chromedp.SendKeys(`input[name="invoice"]`, "NO-1\r", chromedp.ByQuery),
		chromedp.Evaluate(`document.activeElement.name`, &focused))
	if total != "" || !strings.Contains(sum, "The lines add up to $66.00.") || focused != "total" {
		t.Errorf("total %q beside %q, focus on %q after Enter; want it empty beside $66.00, and total", total, sum, focused)
	}
	look("buy-form")
	run("check", chromedp.SendKeys(`input[name="total"]`, "66", chromedp.ByQuery), chromedp.SetValue(`select[name="pay"]`, "owed", chromedp.ByQuery), chromedp.Click("#pb-check", chromedp.ByQuery), chromedp.WaitVisible("#pb-record", chromedp.ByQuery))
	look("buy-check")
	run("confirm", chromedp.Click(`button[value="confirm"]`, chromedp.ByQuery), chromedp.WaitVisible(".pu-banner.ok", chromedp.ByQuery))
	t.Logf("five lines, entered, checked and confirmed by script in %s", time.Since(start).Round(time.Millisecond))
	look("buy-recorded")

	// From an invoice in Ask Aum.
	var item, units, size, cost, left, second string
	run("Aum", chromedp.Navigate(base+"/dashboard"), chromedp.WaitVisible("#ak-ask-text", chromedp.ByQuery),
		chromedp.SetValue("#ak-ask-text", "the invoice", chromedp.ByQuery), chromedp.Click(".ak-ask-form .ak-send", chromedp.ByQuery),
		chromedp.WaitVisible(`form[action$="/purchasing/buy"] button`, chromedp.ByQuery))
	look("buy-aum-card")
	run("Aum's form", chromedp.Click(`form[action$="/purchasing/buy"] button`, chromedp.ByQuery), chromedp.WaitVisible("#pb-form", chromedp.ByQuery),
		chromedp.Value(`.pb-row [name="item"]`, &item, chromedp.ByQuery), chromedp.Value(`.pb-row [name="cost"]`, &cost, chromedp.ByQuery),
		chromedp.Value(`.pb-row [name="units"]`, &units, chromedp.ByQuery), chromedp.Value(`.pb-row [name="caseUnits"]`, &size, chromedp.ByQuery), chromedp.Text(".pb-banner", &left, chromedp.ByQuery),
		chromedp.Value(`.pb-row:nth-child(2) [name="item"]`, &second, chromedp.ByQuery))
	if second != "" || !strings.Contains(left, "9912345 JERKY CASE") {
		t.Errorf("a case read as units: row 2 %q, left out %q", second, left)
	}
	// The case as the invoice has it (#1743), not 24 units at a rounded 2.08.
	if item != "Beef jerky (GAS-0)" || units != "2" || size != "12" || cost != "25.00" || !strings.Contains(left, "MYSTERY BOX") {
		t.Errorf("from Aum: %q, %q cases of %q at %q, left out: %q", item, units, size, cost, left)
	}
	look("buy-from-aum")

	// Typed on the phone: 2 cases of 12 and 3 single units.
	run("a case line", chromedp.Navigate(base+"/purchasing/buy"), chromedp.WaitVisible("#pb-form", chromedp.ByQuery),
		chromedp.SendKeys(`input[name="supplierName"]`, "Corner Wholesale", chromedp.ByQuery))
	for i, l := range [][4]string{{"Cola 20oz", "2", "12", "25.00"}, {"Motor oil", "3", "", "1.00"}} {
		row := fmt.Sprintf(".pb-row:nth-child(%d) ", i+1)
		for j, name := range []string{"item", "units", "caseUnits", "cost"} {
			run(l[0], chromedp.SendKeys(row+`[name="`+name+`"]`, l[j], chromedp.ByQuery))
		}
	}
	run("the sum", chromedp.Text("#pb-sum", &sum, chromedp.ByQuery))
	if !strings.Contains(sum, "The lines add up to $53.00.") {
		t.Errorf("2 cases at $25.00 and 3 units at $1.00: %q", sum)
	}
	look("buy-case-form")
	var checked string
	run("check the case", chromedp.SendKeys(`input[name="total"]`, "53", chromedp.ByQuery), chromedp.SetValue(`select[name="pay"]`, "owed", chromedp.ByQuery), chromedp.Click("#pb-check", chromedp.ByQuery),
		chromedp.WaitVisible("#pb-record", chromedp.ByQuery), chromedp.Text("main", &checked, chromedp.ByQuery))
	if !strings.Contains(checked, "2 cases of 12 (24 units) at $25.00 a case, $2.0833 a unit") || strings.Contains(checked, "more than the products") {
		t.Errorf("check screen: %s", checked)
	}
	look("buy-case-check")
	run("confirm the case", chromedp.Click(`button[value="confirm"]`, chromedp.ByQuery), chromedp.WaitVisible(".pu-banner.ok", chromedp.ByQuery))
	look("buy-case-recorded")
	run("the order form", chromedp.Navigate(base+"/purchasing"), chromedp.WaitVisible("#pu-orders", chromedp.ByQuery), chromedp.Evaluate(`document.querySelectorAll("details").forEach(function (d) { d.open = true; })`, nil))
	look("order-form")

	// From a photo, the invoice's number and printed total come along.
	picture := t.TempDir() + "/invoice.png"
	if err := os.WriteFile(picture, []byte("not read by the stand-in"), 0o600); err != nil {
		t.Fatal(err)
	}
	var number string
	run("photo", chromedp.Navigate(base+"/dashboard"), chromedp.WaitVisible("#ak-ask-text", chromedp.ByQuery),
		chromedp.SetUploadFiles(".ak-photo-file", []string{picture}, chromedp.ByQuery),
		chromedp.WaitVisible(".ak-photo-form button[type=submit]", chromedp.ByQuery), chromedp.Click(".ak-photo-form button[type=submit]", chromedp.ByQuery),
		chromedp.WaitVisible(`form[action$="/purchasing/buy"] button`, chromedp.ByQuery), chromedp.Click(`form[action$="/purchasing/buy"] button`, chromedp.ByQuery),
		chromedp.WaitVisible("#pb-form", chromedp.ByQuery), chromedp.Value(`input[name="invoice"]`, &number, chromedp.ByQuery), chromedp.Value(`input[name="total"]`, &total, chromedp.ByQuery))
	if number != "NO-77" || total != "54.00" {
		t.Errorf("from a photo: invoice %q, total %q", number, total)
	}
}
