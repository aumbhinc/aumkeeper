package main

// Browser test (#526): a guest's order status page keeps the last known
// order on screen when a check for updates fails and says it may be out of
// date, shows and announces a new status without a reload, stops checking
// once the order is finished, and gives way to the "find your order" page
// when the link is revoked. Runs when TEST_DATABASE_URL is set and Chrome
// is installed.

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"aumkeeper/api/handlers"
	"aumkeeper/db"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"

	"github.com/chromedp/chromedp"
)

func TestGuestOrderStatusSurvivesFailedChecks(t *testing.T) {
	dbURL, chrome := needBrowser(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	base := "http://" + ln.Addr().String()
	t.Setenv("BASE_URL", base)

	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_order_status_stale")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	owner := newAccount(t, ctx, pool, "stale-status@example.test")
	ws := owner.Workspace.ID
	const slug = "stale-shop"
	if err := repository.SaveStorefront(ctx, pool, ws, repository.Storefront{WorkspaceID: ws, Slug: slug, DisplayName: "Stale Shop", PickupAddress: "12 Main St", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	product, err := repository.NewProductRepository(repository.New(pool)).Create(ctx, domain.Product{
		WorkspaceID: ws, SKU: "TEA", Name: "Green Tea", Category: "Grocery",
		Unit: "each", StockQuantity: 10, Status: domain.ProductStatusActive,
	}, domain.User{})
	if err != nil {
		t.Fatal(err)
	}
	if err := repository.SaveOnlinePublishing(ctx, pool, ws, product.ID, repository.OnlinePublishing{Published: true, PriceCents: 1200, Pickup: true}); err != nil {
		t.Fatal(err)
	}
	place := func(key string) (int, string) {
		t.Helper()
		order, err := repository.CreateGuestPickup(ctx, pool, repository.GuestPickup{
			WorkspaceID: ws, Slug: slug, Name: "Ana Lee", Email: "ana@example.test", Phone: "555-0100",
			Token: strings.Repeat(key, 40), ExpectedCents: 1200, UnitPrices: []int64{1200},
			Items: []domain.OrderItem{{ProductID: product.ID, Quantity: 1}},
		})
		if err != nil {
			t.Fatalf("place pickup order: %v", err)
		}
		token, err := repository.IssuePickupStatusLink(ctx, pool, ws, order.ID, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		return order.ID, handlers.PickupStatusPath(slug, token)
	}
	firstID, firstPath := place("a")
	secondID, secondPath := place("b")

	pickups := repository.NewPickupWorkflowRepository(repository.New(pool))
	step := func(orderID int, a repository.PickupAction) error {
		if err := pool.QueryRow(ctx, `SELECT COALESCE((SELECT version FROM pickup_workflows WHERE order_id = $1), 0)`, orderID).Scan(&a.Version); err != nil {
			return err
		}
		a.EventKey = "status-browser-" + a.Action
		a.Actor = owner.User
		_, err := pickups.Transition(ctx, ws, orderID, a)
		return err
	}

	templates := loadTemplates(t)
	t.Chdir("../..")
	app := secureHandler(buildRoutes(render.NewRenderer(templates, false), pool), true)
	// down drops the connection for status-page requests, as a phone with
	// no signal would see; hits counts those requests.
	var down, hold atomic.Bool
	var hits atomic.Int64
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/shop/"+slug+"/order" {
			hits.Add(1)
			if down.Load() {
				panic(http.ErrAbortHandler)
			}
			if hold.Load() {
				// A stalled connection: no answer until the page gives up.
				select {
				case <-r.Context().Done():
				case <-time.After(30 * time.Second):
				}
				return
			}
		}
		app.ServeHTTP(w, r)
	}))
	srv.Listener.Close()
	srv.Listener = ln
	srv.Start()
	defer srv.Close()

	opts := append(chromedp.DefaultExecAllocatorOptions[:], chromedp.ExecPath(chrome))
	allocCtx, cancelAlloc := chromedp.NewExecAllocator(ctx, opts...)
	defer cancelAlloc()
	bctx, cancel := chromedp.NewContext(allocCtx)
	defer cancel()
	bctx, cancelT := context.WithTimeout(bctx, 90*time.Second)
	defer cancelT()

	// The page checks every minute, and at once when the browser comes
	// back online; the test uses the second so it need not wait.
	checkNow := chromedp.Evaluate(`window.dispatchEvent(new Event("online")); true`, nil)
	do := func(f func() error) chromedp.Action {
		return chromedp.ActionFunc(func(context.Context) error { return f() })
	}
	type shown struct {
		Heading  string `json:"heading"`
		Stale    string `json:"stale"`
		Hidden   bool   `json:"hidden"`
		Announce string `json:"announce"`
		Title    string `json:"title"`
		Text     string `json:"text"`
		Refresh  string `json:"refresh"`
		Reloads  bool   `json:"reloads"`
	}
	const read = `(() => {
	  const main = document.getElementById("order-status"), stale = document.getElementById("order-stale");
	  return {
	    heading: document.querySelector("h1").textContent, stale: stale.textContent, hidden: stale.hidden,
	    announce: document.getElementById("order-announce").textContent, title: document.title,
	    text: main.textContent, refresh: main.getAttribute("data-refresh") || "",
	    reloads: !!document.querySelector("head > meta[http-equiv=refresh]"),
	  };
	})()`
	var start, failed, accepted, hung, recovered, cancelled shown
	var hitsWhenDone int64
	err = chromedp.Run(bctx,
		chromedp.Navigate(base+firstPath),
		chromedp.WaitReady("body"),
		chromedp.Poll(`!!document.getElementById("order-announce")`, nil),
		chromedp.Evaluate(read, &start),

		// The connection fails: the order stays, marked as possibly old.
		do(func() error { down.Store(true); return nil }),
		checkNow,
		chromedp.Poll(`!document.getElementById("order-stale").hidden && document.getElementById("order-stale").textContent !== ""`, nil),
		chromedp.Evaluate(read, &failed),

		// The connection is back and the store accepted the order.
		do(func() error {
			down.Store(false)
			return step(firstID, repository.PickupAction{Action: "accept", EstimateMinutes: 15})
		}),
		checkNow,
		chromedp.Poll(`document.querySelector("h1").textContent === "Accepted" && document.getElementById("order-stale").hidden`, nil),
		chromedp.Evaluate(read, &accepted),

		// A request that hangs: the page gives up on its own (the limit is
		// lowered here from its default of 15 seconds) and says so.
		do(func() error { hold.Store(true); return nil }),
		chromedp.Evaluate(`document.getElementById("order-status").setAttribute("data-timeout", "1500"); true`, nil),
		checkNow,
		chromedp.Poll(`document.getElementById("order-stale").textContent.includes("may be out of date")`, nil),
		chromedp.Evaluate(read, &hung),
		do(func() error { hold.Store(false); return nil }),
		checkNow,
		chromedp.Poll(`document.getElementById("order-stale").hidden`, nil),
		chromedp.Evaluate(read, &recovered),

		// The store declines it: a final state, so checking stops.
		do(func() error {
			return step(firstID, repository.PickupAction{Action: "decline", Reason: "Out of tea today"})
		}),
		checkNow,
		chromedp.Poll(`document.querySelector("h1").textContent === "Cancelled"`, nil),
		chromedp.Evaluate(read, &cancelled),
		do(func() error { hitsWhenDone = hits.Load(); return nil }),
		checkNow,
		checkNow,
		chromedp.Sleep(time.Second),
	)
	if err != nil {
		t.Fatal(err)
	}
	if start.Heading != "Received" || !start.Hidden || start.Refresh != "60" || start.Reloads {
		t.Errorf("fresh page: %+v", start)
	}
	if failed.Heading != "Received" || !strings.Contains(failed.Text, "Green Tea") || !strings.Contains(failed.Text, "ORD-") ||
		!strings.Contains(failed.Stale, "may be out of date") || !strings.Contains(failed.Stale, "Last checked at") {
		t.Errorf("after a failed check the order should stay, marked as possibly out of date: %+v", failed)
	}
	if hung.Hidden || hung.Heading != "Accepted" || !strings.Contains(hung.Text, "Green Tea") || !strings.Contains(hung.Stale, "Last checked at") {
		t.Errorf("a hung check should show the notice and keep the order: %+v", hung)
	}
	if recovered.Stale != "" || recovered.Heading != "Accepted" {
		t.Errorf("a later check should clear the notice: %+v", recovered)
	}
	if accepted.Announce != "Order update: Accepted." || !strings.HasSuffix(accepted.Title, ": Accepted") || accepted.Stale != "" || accepted.Refresh != "60" {
		t.Errorf("after recovery: %+v", accepted)
	}
	if cancelled.Announce != "Order update: Cancelled." || cancelled.Refresh != "" || !strings.Contains(cancelled.Text, "Out of tea today") ||
		strings.Contains(cancelled.Text, "Check for updates") {
		t.Errorf("after the store declined: %+v", cancelled)
	}
	if got := hits.Load(); got != hitsWhenDone {
		t.Errorf("a finished order was checked %d more times", got-hitsWhenDone)
	}
	for _, s := range []shown{start, failed, accepted, cancelled} {
		if strings.Contains(s.Text, "ana@example.test") || strings.Contains(s.Text, "555-0100") {
			t.Errorf("status page shows contact details: %q", s.Heading)
		}
	}

	// A revoked link (say, one that was forwarded) stops showing the order
	// at the next check, and the page offers to email a fresh one.
	var gone string
	err = chromedp.Run(bctx,
		chromedp.Navigate(base+secondPath),
		chromedp.WaitReady("body"),
		chromedp.Poll(`document.querySelector("h1")?.textContent === "Received"`, nil),
		do(func() error { return repository.RevokePickupStatusLink(ctx, pool, ws, secondID, time.Now()) }),
		checkNow,
		chromedp.WaitVisible(`form[action="/shop/`+slug+`/order/recover"]`, chromedp.ByQuery),
		chromedp.Text("body", &gone, chromedp.ByQuery),
	)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(gone, "Green Tea") || !strings.Contains(gone, "isn't working") {
		t.Errorf("after revocation the page still shows the order, or does not explain: %q", gone)
	}
}
