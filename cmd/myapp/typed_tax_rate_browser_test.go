package main

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"aumkeeper/db"
	"aumkeeper/internal/render"

	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/chromedp"
	"github.com/jackc/pgx/v5/pgxpool"
)

// taxSale is New sale in a browser: a shop that charges no sales tax yet, with
// one $2.75 bagel in the sale and the tax box open.
type taxSale struct {
	t     *testing.T
	ctx   context.Context
	pool  *pgxpool.Pool
	seed  int // the newest order before this sale
	phone bool
}

// onEachScreen runs a test on a computer and on a phone. wrap may stand in
// front of the app; each screen gets its own.
func onEachScreen(t *testing.T, schema string, wrap func() func(http.Handler) http.Handler, test func(*taxSale)) {
	for _, screen := range []string{"computer", "phone"} {
		t.Run(screen, func(t *testing.T) {
			dbURL, chrome := needBrowser(t)
			ln, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			base := "http://" + ln.Addr().String()
			t.Setenv("BASE_URL", base)
			ctx := context.Background()
			pool := isolatedPool(t, ctx, dbURL, schema+"_"+screen)
			if err := db.Migrate(ctx, pool); err != nil {
				t.Fatal(err)
			}
			owner := seedScreenshotData(t, ctx, pool)["owner"]
			if _, err := pool.Exec(ctx, `UPDATE workspaces SET sales_tax_rate = 0`); err != nil {
				t.Fatal(err)
			}
			s := &taxSale{t: t, pool: pool, phone: screen == "phone"}
			if err := pool.QueryRow(ctx, `SELECT COALESCE(max(id), 0) FROM orders`).Scan(&s.seed); err != nil {
				t.Fatal(err)
			}
			templates := loadTemplates(t)
			t.Chdir("../..")
			srv := httptest.NewUnstartedServer(wrap()(secureHandler(buildRoutes(render.NewRenderer(templates, false), pool), true)))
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
			s.ctx = bctx

			size := chromedp.EmulateViewport(1280, 900)
			if s.phone {
				size = chromedp.EmulateViewport(390, 844, chromedp.EmulateMobile)
			}
			s.run("open the sale", size,
				// Motion reduced, so the sheet isn't still sliding when it is tapped.
				emulation.SetEmulatedMedia().WithFeatures([]*emulation.MediaFeature{{Name: "prefers-reduced-motion", Value: "reduce"}}),
				network.SetCookie("aumkeeper_session", owner).WithDomain("127.0.0.1").WithPath("/").WithHTTPOnly(true),
				chromedp.Navigate(base+"/addorder"),
				chromedp.Click(`.tile[data-name="Everything bagel"]`, chromedp.ByQuery))
			if s.phone {
				s.run("open the sheet", chromedp.Click("#barInfo", chromedp.ByQuery))
			}
			s.run("open the tax box", s.press("setTaxNow"), chromedp.WaitVisible("#taxRateInput", chromedp.ByQuery))
			test(s)
		})
	}
}

func asIs() func(http.Handler) http.Handler {
	return func(h http.Handler) http.Handler { return h }
}

func (s *taxSale) run(what string, actions ...chromedp.Action) {
	s.t.Helper()
	if err := chromedp.Run(s.ctx, actions...); err != nil {
		s.t.Fatalf("%s: %v", what, err)
	}
}

func (s *taxSale) press(id string) chromedp.Action {
	return chromedp.Evaluate(`document.getElementById("`+id+`").click()`, nil)
}

func (s *taxSale) key(k string) chromedp.Action {
	return chromedp.Evaluate(fmt.Sprintf(`document.getElementById("taxRateInput").dispatchEvent(new KeyboardEvent("keydown", {key: %q, bubbles: true, cancelable: true})); true`, k), nil)
}

// waitSaved waits until the rate is saved: the box closes.
func (s *taxSale) waitSaved() {
	s.t.Helper()
	s.run("wait for the rate", chromedp.Poll(`document.getElementById("taxEdit").hidden`, nil, chromedp.WithPollingTimeout(10*time.Second)))
}

// held checks that the sale is still open with what was typed, that no order
// was recorded, and that the page says why.
func (s *taxSale) held(how, typed, sel, why string) {
	s.t.Helper()
	var got struct {
		View, Typed, Said string
		Open              bool
	}
	s.run(how, chromedp.Evaluate(`({View: document.getElementById("ticket").dataset.view, Typed: document.getElementById("taxRateInput").value,
		Said: document.querySelector("`+sel+`").textContent, Open: !document.getElementById("taxEdit").hidden})`, &got))
	var orders int
	if err := s.pool.QueryRow(context.Background(), `SELECT count(*) FROM orders WHERE id > $1`, s.seed).Scan(&orders); err != nil {
		s.t.Fatal(err)
	}
	if got.View != "sale" || !got.Open || got.Typed != typed || !strings.Contains(got.Said, why) || orders != 0 {
		s.t.Fatalf("%s: %+v and %d orders; want the sale open, %q kept, %q said and no order", how, got, orders, typed, why)
	}
}

// payAndCheck pays in cash and checks the tax to the cent, on the payment
// screen, on the receipt and in the books: 8.25% of $2.75 is $0.23.
func (s *taxSale) payAndCheck() {
	s.t.Helper()
	var due, receipt string
	s.run("pay",
		s.press("charge"),
		chromedp.WaitVisible("#complete", chromedp.ByQuery),
		chromedp.Text("#dueAmt", &due, chromedp.ByQuery),
		chromedp.Click("#quick button", chromedp.ByQuery),
		chromedp.Poll(`document.getElementById("complete").getAttribute("aria-disabled") === "false"`, nil, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Click("#complete", chromedp.ByQuery),
		chromedp.WaitVisible(".paper", chromedp.ByQuery),
		chromedp.Evaluate(`[...document.querySelectorAll(".paper .tot .r")].map(r => [...r.children].map(c => c.textContent.trim()).join(" ")).join("|")`, &receipt))
	if due != "$2.98" {
		s.t.Errorf("to pay %q, want $2.98", due)
	}
	if want := "Subtotal $2.75|Sales tax (8.25%) $0.23|Total $2.98|"; !strings.HasPrefix(receipt, want) {
		s.t.Errorf("receipt says %q, want it to start with %q", receipt, want)
	}
	var recorded string
	if err := s.pool.QueryRow(context.Background(), `SELECT string_agg(concat_ws(' ', w.sales_tax_rate::float8, o.tax_rate::float8, o.tax::numeric(12,2)), '|')
		FROM orders o JOIN workspaces w ON w.id = o.workspace_id WHERE o.id > $1`, s.seed).Scan(&recorded); err != nil {
		s.t.Fatal(err)
	}
	if recorded != "8.25 8.25 0.23" {
		s.t.Errorf("business rate, sale rate and sale tax are %q, want one sale with 8.25 8.25 0.23", recorded)
	}
}

// #1672: a sales tax rate typed on New sale but not saved was dropped, and the
// sale went out with $0.00 tax. Charging now waits for it, both Set rate
// buttons keep it, and it reaches the receipt.
func TestTypedTaxRateIsNotDroppedFromTheSale(t *testing.T) {
	onEachScreen(t, "e2e_typed_tax", asIs, func(s *taxSale) {
		s.run("charge with a typed rate", chromedp.SendKeys("#taxRateInput", "8.25", chromedp.ByQuery), s.press("charge"))
		s.held("charge with a typed rate", "8.25", "#taxMsg", "Save this rate first")
		s.run("Set rate beside the total", s.press("setTaxNow"))
		s.held("Set rate beside the total", "8.25", "#taxMsg", "")
		// The other button used to close the box and forget the rate.
		s.run("Set rate", s.press("editTax"))
		s.waitSaved()
		s.payAndCheck()
	})
}

// On a slow connection the box is locked while the rate is being saved: no
// button, key or typing changes it or closes it, and the sale waits.
func TestTaxBoxIsLockedWhileTheRateIsSaved(t *testing.T) {
	var arrived, release chan struct{}
	slow := func() func(http.Handler) http.Handler {
		arrived, release = make(chan struct{}, 9), make(chan struct{})
		in, out := arrived, release
		return func(h http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/addorder/tax" {
					in <- struct{}{}
					select {
					case <-out:
					case <-r.Context().Done():
					}
				}
				h.ServeHTTP(w, r)
			})
		}
	}
	onEachScreen(t, "e2e_slow_tax", slow, func(s *taxSale) {
		s.run("save", chromedp.SendKeys("#taxRateInput", "8.25", chromedp.ByQuery), s.press("taxSave"))
		select {
		case <-arrived:
		case <-time.After(10 * time.Second):
			s.t.Fatal("the rate was never sent")
		}
		s.run("type over it", chromedp.SendKeys("#taxRateInput", "9", chromedp.ByQuery))
		s.held("type over it", "8.25", "#taxMsg", "")
		for what, press := range map[string]chromedp.Action{
			"Set rate": s.press("editTax"), "Set rate beside the total": s.press("setTaxNow"), "Save rate again": s.press("taxSave"),
			"Escape": s.key("Escape"), "Enter": s.key("Enter"),
		} {
			s.run(what, press)
			s.held(what, "8.25", "#taxMsg", "")
		}
		s.run("charge", s.press("charge"))
		s.held("charge", "8.25", "#toast", "Still saving the sales tax rate")
		close(release)
		s.waitSaved()
		if n := len(arrived); n != 0 {
			s.t.Errorf("the rate was sent %d more times while it was being saved", n)
		}
		s.payAndCheck()
	})
}

// When the server saved the rate but its answer was cut off, the page can't
// know which rate the sale would get. What was typed stays, and the sale waits
// until a save is confirmed, also when the box is closed or emptied.
func TestSaleWaitsWhenTheTaxAnswerIsLost(t *testing.T) {
	cutOff := func() func(http.Handler) http.Handler {
		lose := make(chan struct{}, 1)
		lose <- struct{}{}
		return func(h http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/addorder/tax" {
					select {
					case <-lose:
						h.ServeHTTP(httptest.NewRecorder(), r) // saved
						w.Header().Set("Content-Type", "application/json")
						w.Header().Set("Content-Length", "99")
						fmt.Fprint(w, `{"ra`)
						w.(http.Flusher).Flush()
						panic(http.ErrAbortHandler)
					default:
					}
				}
				h.ServeHTTP(w, r)
			})
		}
	}
	onEachScreen(t, "e2e_lost_tax", cutOff, func(s *taxSale) {
		s.run("save", chromedp.SendKeys("#taxRateInput", "8.25", chromedp.ByQuery), s.press("taxSave"),
			chromedp.Poll(`document.getElementById("taxMsg").textContent.includes("press Save rate again")`, nil, chromedp.WithPollingTimeout(10*time.Second)))
		s.held("after the failure", "8.25", "#taxMsg", "Couldn't reach AumKeeper")
		s.run("charge", s.press("charge"))
		s.held("charge", "8.25", "#taxMsg", "couldn't confirm")
		s.run("close the box, then charge", s.key("Escape"), s.press("charge"))
		s.held("close the box, then charge", "8.25", "#taxMsg", "couldn't confirm")
		s.run("empty the box, then charge", chromedp.Evaluate(`document.getElementById("taxRateInput").value = ""; true`, nil), s.press("charge"))
		s.held("empty the box, then charge", "", "#taxMsg", "couldn't confirm")
		s.run("save again", chromedp.SendKeys("#taxRateInput", "8.25", chromedp.ByQuery), s.press("taxSave"))
		s.waitSaved()
		s.payAndCheck()
	})
}
