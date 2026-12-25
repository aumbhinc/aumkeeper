package main

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"

	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/chromedp"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Until someone says what tax the business charges, the payment screen asks,
// and the sale can still be completed (#1618). "None" is an answer, kept once.
func TestNewSaleAsksAboutTaxUntilAnswered(t *testing.T) {
	ctx := context.Background()
	b, acct, pool := currencyOwner(t, ctx, "e2e_ask_tax", "US", "USD")
	ws := acct.Workspace.ID
	// Without a product the page offers to add one instead of the register.
	if _, err := services.NewProductService(repository.NewProductRepository(repository.New(pool))).CreateProduct(ctx, domain.Product{WorkspaceID: ws, SKU: "PIE", Name: "Pie", Price: 100, StockQuantity: 9}); err != nil {
		t.Fatal(err)
	}
	asked := func() bool { return strings.Contains(b.page("/addorder"), `id="taxAsk"`) }
	records := func() (n int) {
		t.Helper()
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM business_finance_changes WHERE workspace_id = $1 AND field = 'tax_rate'`, ws).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if !asked() || records() != 0 {
		t.Fatal("a business that never chose a rate isn't asked, or looking at the page recorded an answer")
	}
	for range 2 { // a double tap
		if rec := b.do(http.MethodPost, "/addorder/tax", url.Values{"rate": {"0"}}); rec.Code != http.StatusSeeOther {
			t.Fatalf("saying none: %d", rec.Code)
		}
	}
	if asked() {
		t.Error("still asked after answering that none is charged")
	}
	if n := records(); n != 1 {
		t.Errorf("%d records of the answer, want 1", n)
	}
	if got := taxOf(t, pool, ws); got != "||0.000" {
		t.Errorf("the answer changed the settings: %q", got)
	}
	if page := b.page("/settings/business"); !strings.Contains(page, "Said no sales tax is charged") {
		t.Error("the history doesn't show the answer")
	}
	// Setting a rate and later none is a choice too: not asked again.
	for _, rate := range []string{"8.25", "0"} {
		b.do(http.MethodPost, "/addorder/tax", url.Values{"rate": {rate}})
		if asked() {
			t.Errorf("asked again after choosing %s%%", rate)
		}
	}
}

// askTaxPhone opens New sale on a phone, as the owner of a business that was
// never asked about tax and sells one $100.00 pie. wrap may stand in front of
// the app.
func askTaxPhone(t *testing.T, name string, wrap func(http.Handler) http.Handler) (context.Context, *pgxpool.Pool, int, string) {
	t.Helper()
	_, chrome := needBrowser(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	base := "http://" + ln.Addr().String()
	t.Setenv("BASE_URL", base)
	ctx := context.Background()
	_, owner, pool := currencyOwner(t, ctx, name, "US", "USD")
	ws := owner.Workspace.ID
	repos := repository.New(pool)
	token := strings.Repeat("q", 43)
	if err := repository.NewAccountRepository(repos).CreateSession(ctx, owner.User.ID, scheduleTokenHash(token), time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := services.NewProductService(repository.NewProductRepository(repos)).CreateProduct(ctx, domain.Product{WorkspaceID: ws, SKU: "PIE", Name: "Pie", Price: 100, StockQuantity: 9}); err != nil {
		t.Fatal(err)
	}
	r := nprRenderer(t)
	t.Chdir("../..")
	srv := httptest.NewUnstartedServer(wrap(secureHandler(buildRoutes(r, pool), true)))
	srv.Listener.Close()
	srv.Listener = ln
	srv.Start()
	t.Cleanup(srv.Close)
	allocCtx, cancelAlloc := chromeAllocator(ctx, chrome)
	t.Cleanup(cancelAlloc)
	bctx, cancel := newChrome(t, allocCtx)
	t.Cleanup(cancel)
	bctx, cancelT := context.WithTimeout(bctx, 60*time.Second)
	t.Cleanup(cancelT)
	if err := chromedp.Run(bctx,
		chromedp.EmulateViewport(360, 740, chromedp.EmulateMobile),
		// Motion reduced, so the sheet isn't still sliding when it is tapped.
		emulation.SetEmulatedMedia().WithFeatures([]*emulation.MediaFeature{{Name: "prefers-reduced-motion", Value: "reduce"}}),
		network.SetCookie("aumkeeper_session", token).WithDomain("127.0.0.1").WithPath("/").WithHTTPOnly(true),
	); err != nil {
		t.Fatal(err)
	}
	return bctx, pool, ws, base
}

// saleTaxes is the tax of each sale recorded, oldest first.
func saleTaxes(t *testing.T, pool *pgxpool.Pool, ws int) (taxes string) {
	t.Helper()
	if err := pool.QueryRow(context.Background(), `SELECT COALESCE(string_agg(tax::text, ' ' ORDER BY id), '') FROM orders WHERE workspace_id = $1`, ws).Scan(&taxes); err != nil {
		t.Fatal(err)
	}
	return taxes
}

// On a phone the question is on the payment screen itself. An empty box is
// no answer, and a rate changes the amount due of the sale in progress.
func TestPaymentScreenAsksAboutTaxOnPhone(t *testing.T) {
	bctx, pool, ws, base := askTaxPhone(t, "e2e_ask_tax_phone", func(h http.Handler) http.Handler { return h })

	var before, empty, after string
	var wide bool
	if err := chromedp.Run(bctx,
		chromedp.Navigate(base+"/addorder"),
		chromedp.Click(`.tile[data-name="Pie"]`, chromedp.ByQuery),
		chromedp.Click("#barCharge", chromedp.ByQuery),
		chromedp.WaitVisible("#taxAsk", chromedp.ByQuery),
		chromedp.Text("#dueAmt", &before, chromedp.ByQuery),
		chromedp.Evaluate(`document.documentElement.scrollWidth > innerWidth`, &wide),
		chromedp.Click("#taxAskSave", chromedp.ByQuery),
		chromedp.Text("#taxAskMsg", &empty, chromedp.ByQuery),
		chromedp.SendKeys("#taxAskRate", "8.25", chromedp.ByQuery),
		chromedp.Click("#taxAskSave", chromedp.ByQuery),
		chromedp.Poll(`document.getElementById("taxAsk").hidden`, nil, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Text("#dueAmt", &after, chromedp.ByQuery),
		chromedp.Click("#quick button", chromedp.ByQuery),
		chromedp.Poll(`document.getElementById("complete").getAttribute("aria-disabled") === "false"`, nil, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Click("#complete", chromedp.ByQuery),
		chromedp.WaitVisible(".paper", chromedp.ByQuery),
	); err != nil {
		t.Fatal(err)
	}
	if before != "$100.00" || !strings.Contains(empty, "Enter your rate") || after != "$108.25" || wide {
		t.Errorf("due %q, empty box %q, due with tax %q, wider than the phone %v", before, empty, after, wide)
	}
	if tax := saleTaxes(t, pool, ws); tax != "8.25" {
		t.Errorf("sale recorded with tax %q, want 8.25", tax)
	}
}

// A rate the owner typed is never dropped (#1618): Complete sale waits until
// it is saved, or the box is emptied.
func TestCompleteSaleWaitsForTypedTaxRate(t *testing.T) {
	bctx, pool, ws, base := askTaxPhone(t, "e2e_tax_typed", func(h http.Handler) http.Handler { return h })
	complete := `document.getElementById("complete").getAttribute("aria-disabled") === "false"`
	held := func(how string) {
		t.Helper()
		var said string
		if err := chromedp.Run(bctx, chromedp.WaitVisible("#taxAskMsg", chromedp.ByQuery), chromedp.Text("#taxAskMsg", &said, chromedp.ByQuery)); err != nil {
			t.Fatalf("%s: %v", how, err)
		}
		if taxes := saleTaxes(t, pool, ws); !strings.Contains(said, "Save this rate first") || taxes != "" {
			t.Fatalf("%s: the page says %q and recorded sales with tax %q", how, said, taxes)
		}
	}
	if err := chromedp.Run(bctx,
		chromedp.Navigate(base+"/addorder"),
		chromedp.Click(`.tile[data-name="Pie"]`, chromedp.ByQuery),
		chromedp.Click("#barCharge", chromedp.ByQuery),
		chromedp.WaitVisible("#taxAsk", chromedp.ByQuery),
		chromedp.SendKeys("#taxAskRate", "8.25", chromedp.ByQuery),
		chromedp.Click("#quick button", chromedp.ByQuery),
		chromedp.Poll(complete, nil, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Click("#complete", chromedp.ByQuery),
	); err != nil {
		t.Fatal(err)
	}
	held("Complete sale")
	if err := chromedp.Run(bctx, chromedp.Evaluate(`document.getElementById("taxAskMsg").textContent = "";
		document.body.dispatchEvent(new KeyboardEvent("keydown", {key: "F9", bubbles: true, cancelable: true})); true`, nil)); err != nil {
		t.Fatal(err)
	}
	held("F9")
	// An empty box is no answer, and the question can be skipped.
	if err := chromedp.Run(bctx,
		chromedp.Evaluate(`document.getElementById("taxAskRate").value = ""; true`, nil),
		chromedp.Click("#complete", chromedp.ByQuery),
		chromedp.WaitVisible(".paper", chromedp.ByQuery),
	); err != nil {
		t.Fatal(err)
	}
	if taxes := saleTaxes(t, pool, ws); taxes != "0.00" {
		t.Errorf("skipping the question recorded sales with tax %q, want one with 0.00", taxes)
	}
}

// On a slow connection the sale waits for the rate that is being saved.
func TestCompleteSaleWaitsForTaxRateBeingSaved(t *testing.T) {
	arrived, release := make(chan struct{}, 1), make(chan struct{})
	bctx, pool, ws, base := askTaxPhone(t, "e2e_tax_saving", func(h http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/addorder/tax" {
				arrived <- struct{}{}
				select {
				case <-release:
				case <-r.Context().Done():
				}
			}
			h.ServeHTTP(w, r)
		})
	})
	if err := chromedp.Run(bctx,
		chromedp.Navigate(base+"/addorder"),
		chromedp.Click(`.tile[data-name="Pie"]`, chromedp.ByQuery),
		chromedp.Click("#barCharge", chromedp.ByQuery),
		chromedp.WaitVisible("#taxAsk", chromedp.ByQuery),
		chromedp.Click("#quick button", chromedp.ByQuery),
		chromedp.SendKeys("#taxAskRate", "8.25", chromedp.ByQuery),
		chromedp.Click("#taxAskSave", chromedp.ByQuery),
	); err != nil {
		t.Fatal(err)
	}
	select {
	case <-arrived:
	case <-time.After(10 * time.Second):
		t.Fatal("the rate was never sent")
	}
	var said, due, typed string
	if err := chromedp.Run(bctx,
		chromedp.SendKeys("#taxAskRate", "9", chromedp.ByQuery), // the box is locked (#1672)
		chromedp.Value("#taxAskRate", &typed, chromedp.ByQuery),
		chromedp.Click("#complete", chromedp.ByQuery),
		chromedp.Text("#toast", &said, chromedp.ByQuery),
	); err != nil {
		t.Fatal(err)
	}
	if taxes := saleTaxes(t, pool, ws); !strings.Contains(said, "Still saving the sales tax rate") || taxes != "" || typed != "8.25" {
		t.Fatalf("the page says %q, holds %q and recorded sales with tax %q", said, typed, taxes)
	}
	close(release)
	if err := chromedp.Run(bctx,
		chromedp.Poll(`document.getElementById("taxAsk").hidden`, nil, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Text("#dueAmt", &due, chromedp.ByQuery),
		chromedp.Click("#quick button", chromedp.ByQuery),
		chromedp.Poll(`document.getElementById("complete").getAttribute("aria-disabled") === "false"`, nil, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Click("#complete", chromedp.ByQuery),
		chromedp.WaitVisible(".paper", chromedp.ByQuery),
	); err != nil {
		t.Fatal(err)
	}
	if taxes := saleTaxes(t, pool, ws); due != "$8.25" || taxes != "8.25" {
		t.Errorf("still to pay %q, recorded sales with tax %q; want $8.25 and 8.25", due, taxes)
	}
}

// When the answer was saved but the reply was cut off, the page can't know the
// rate the sale would get: Complete sale waits until an answer is confirmed,
// also with an empty box (#1672).
func TestCompleteSaleWaitsWhenTheTaxReplyIsLost(t *testing.T) {
	lose := make(chan struct{}, 1)
	lose <- struct{}{}
	bctx, pool, ws, base := askTaxPhone(t, "e2e_ask_tax_lost", func(h http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/addorder/tax" {
				select {
				case <-lose:
					h.ServeHTTP(httptest.NewRecorder(), r) // saved
					w.Header().Set("Content-Type", "application/json")
					w.Header().Set("Content-Length", "99")
					w.Write([]byte(`{"ra`))
					w.(http.Flusher).Flush()
					panic(http.ErrAbortHandler)
				default:
				}
			}
			h.ServeHTTP(w, r)
		})
	})
	var said, due string
	if err := chromedp.Run(bctx,
		chromedp.Navigate(base+"/addorder"),
		chromedp.Click(`.tile[data-name="Pie"]`, chromedp.ByQuery),
		chromedp.Click("#barCharge", chromedp.ByQuery),
		chromedp.WaitVisible("#taxAsk", chromedp.ByQuery),
		chromedp.Click("#quick button", chromedp.ByQuery),
		chromedp.SendKeys("#taxAskRate", "8.25", chromedp.ByQuery),
		chromedp.Click("#taxAskSave", chromedp.ByQuery),
		chromedp.Poll(`document.getElementById("taxAskMsg").textContent.includes("press Save rate again")`, nil, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Evaluate(`document.getElementById("taxAskRate").value = ""; true`, nil),
		chromedp.Click("#complete", chromedp.ByQuery),
		chromedp.Text("#taxAskMsg", &said, chromedp.ByQuery),
	); err != nil {
		t.Fatal(err)
	}
	if taxes := saleTaxes(t, pool, ws); !strings.Contains(said, "couldn't confirm") || taxes != "" {
		t.Fatalf("the page says %q and recorded sales with tax %q", said, taxes)
	}
	if err := chromedp.Run(bctx,
		chromedp.SendKeys("#taxAskRate", "8.25", chromedp.ByQuery),
		chromedp.Click("#taxAskSave", chromedp.ByQuery),
		chromedp.Poll(`document.getElementById("taxAsk").hidden`, nil, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Text("#dueAmt", &due, chromedp.ByQuery),
		chromedp.Click("#quick button", chromedp.ByQuery),
		chromedp.Poll(`document.getElementById("complete").getAttribute("aria-disabled") === "false"`, nil, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Click("#complete", chromedp.ByQuery),
		chromedp.WaitVisible(".paper", chromedp.ByQuery),
	); err != nil {
		t.Fatal(err)
	}
	if taxes := saleTaxes(t, pool, ws); due != "$8.25" || taxes != "8.25" {
		t.Errorf("still to pay %q, recorded sales with tax %q; want $8.25 and 8.25", due, taxes)
	}
}
