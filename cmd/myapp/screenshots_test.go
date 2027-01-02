package main

// Repeatable screenshots of AumKeeper's main screens (#390).
//
// The test only runs when SCREENSHOT_DIR is set (and TEST_DATABASE_URL, as
// for the other database tests), so normal test runs skip it:
//
//	SCREENSHOT_DIR=/tmp/aum-screens TEST_DATABASE_URL=... \
//	  go test ./cmd/myapp -run TestScreenshots -count=1
//
// It needs Chrome or Chromium (CHROME_PATH picks a specific binary). It
// seeds a made-up business, serves the real app on a local port, and opens
// each screen at desktop and phone widths, signed in as the right person.
// A screen only counts if the browser ends on the expected path with the
// expected heading, so a redirect or an error page fails the test instead
// of producing a misleading picture. Output: one PNG per screen and width,
// manifest.json and index.html. Everything is synthetic: no real
// customers, and session cookies never leave the browser.

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"html/template"
	"math"
	"net"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"aumkeeper/db"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/rounds"
	"aumkeeper/internal/services"

	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"
	"github.com/jackc/pgx/v5/pgxpool"
)

// screen is one page to capture.
type screen struct {
	Name    string // file name stem, e.g. "owner-dashboard"
	Group   string // public, onboarding, owner, staff, store
	As      string // "", "owner", "empty", "member", "fresh"
	Path    string // where to go
	WantURL string // path the browser must end on (default Path)
	Heading string // text the page's first <h1> must contain
	// Steps run after the page loads, before the check and the picture:
	// filling a form, pressing keys and so on.
	Steps []chromedp.Action
	Note  string // what the picture shows, for reviewers
	// Widths names the widths to capture (see screenshotWidths). Empty means
	// the three default widths; the 1440px width is only taken by screens
	// that list it, which keeps the run short (#700 asks for it on the
	// public pages).
	Widths []string
}

const wideDesktop = "desktop-1440"

// phoneCheckWidths are the extra phone widths #895 checks the store
// catalog at (smallest and largest common phones), light and dark. Like
// wideDesktop, only screens that list them are captured there.
var phoneCheckWidths = []string{"mobile-360", "mobile-360-dark", "mobile-430", "mobile-430-dark"}

// wants reports whether the screen is captured at the named width.
func (s screen) wants(width string) bool {
	if len(s.Widths) == 0 {
		if width == wideDesktop {
			return false
		}
		for _, w := range phoneCheckWidths {
			if w == width {
				return false
			}
		}
		return true
	}
	for _, w := range s.Widths {
		if w == width {
			return true
		}
	}
	return false
}

// publicWidths is every width, for the public marketing pages (#700).
var publicWidths = []string{"desktop", "mobile", "mobile-dark", wideDesktop}

// screenshotCommit is the commit the pictures were made from: GITHUB_SHA in
// CI, "local" otherwise.
func screenshotCommit() string {
	if sha := strings.TrimSpace(os.Getenv("GITHUB_SHA")); sha != "" {
		return sha
	}
	return "local"
}

// shot is one captured picture, as listed in manifest.json (under "shots").
type shot struct {
	Screen  string `json:"screen"`
	Group   string `json:"group"`
	Width   int    `json:"width"`
	Dark    bool   `json:"dark,omitempty"`
	File    string `json:"file"`
	URL     string `json:"url"`
	Heading string `json:"heading"`
	Note    string `json:"note,omitempty"`
}

var screenshotWidths = []struct {
	Name          string
	Width, Height int
	Mobile        bool
	Dark          bool // emulate prefers-color-scheme: dark
}{
	{"desktop", 1280, 900, false, false},
	{"mobile", 390, 844, true, false},
	// Pages with class="dark-ready" switch to the dark tokens (issue 147);
	// the rest stay light, which the pictures make easy to spot.
	{"mobile-dark", 390, 844, true, true},
	// The width #700 audits desktop pages at.
	{wideDesktop, 1440, 900, false, false},
	// Small and large phones for the store catalog's product cards (#895).
	{"mobile-360", 360, 780, true, false},
	{"mobile-360-dark", 360, 780, true, true},
	{"mobile-430", 430, 932, true, false},
	{"mobile-430-dark", 430, 932, true, true},
}

func TestScreenshots(t *testing.T) {
	out := os.Getenv("SCREENSHOT_DIR")
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if out == "" || dbURL == "" {
		t.Skip("set SCREENSHOT_DIR and TEST_DATABASE_URL to capture screenshots")
	}
	out, err := filepath.Abs(out)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(out, 0o755); err != nil {
		t.Fatal(err)
	}

	// The app must know its own address before routes are built: public
	// shop pages only answer on it.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	base := "http://" + ln.Addr().String()
	t.Setenv("BASE_URL", base)
	t.Setenv("STOREFRONT_ORDERS_ENABLED", "true")
	t.Setenv("CHECKOUT_SIGNING_KEY", randomHex(t, 32))

	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_screenshots")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	sessions := seedScreenshotData(t, ctx, pool)
	addLongStoreProduct(t, ctx, pool)

	// Templates are found from this package's folder; stylesheets and
	// pictures are served from the repository root, as in production.
	templates := loadTemplates(t)
	t.Chdir("../..")
	srv := httptest.NewUnstartedServer(secureHandler(buildRoutes(render.NewRenderer(templates, false), pool), true))
	srv.Listener.Close()
	srv.Listener = ln
	srv.Start()
	defer srv.Close()

	allocCtx, cancelAlloc := chromeAllocator(ctx, os.Getenv("CHROME_PATH"), chromedp.Flag("hide-scrollbars", true))
	defer cancelAlloc()

	// The public pages are the audit test's routes (the sitemap and /help),
	// so a page added to the sitemap is photographed without editing this
	// file.
	screens := screenshotScreens(base, publicPageRoutes(t, base))
	var shots []shot
	for _, width := range screenshotWidths {
		for _, sc := range screens {
			if !sc.wants(width.Name) {
				continue
			}
			t.Run(width.Name+"/"+sc.Name, func(t *testing.T) {
				// A fresh browser per screen, so cookies (sign-in, cart)
				// never leak from one screen to the next.
				bctx, cancel := newChrome(t, allocCtx)
				defer cancel()
				bctx, cancelTimeout := context.WithTimeout(bctx, 45*time.Second)
				defer cancelTimeout()
				var png []byte
				var location, heading string
				actions := []chromedp.Action{chromedp.EmulateViewport(int64(width.Width), int64(width.Height), chromedp.EmulateMobile)}
				if !width.Mobile {
					actions[0] = chromedp.EmulateViewport(int64(width.Width), int64(width.Height))
				}
				if width.Dark {
					actions = append(actions, emulation.SetEmulatedMedia().WithFeatures([]*emulation.MediaFeature{{Name: "prefers-color-scheme", Value: "dark"}}))
				}
				if sc.As != "" {
					token, ok := sessions[sc.As]
					if !ok {
						t.Fatalf("no session for %q", sc.As)
					}
					actions = append(actions, network.SetCookie("aumkeeper_session", token).WithDomain("127.0.0.1").WithPath("/").WithHTTPOnly(true))
				}
				actions = append(actions, chromedp.Navigate(base+sc.Path), chromedp.WaitReady("body"))
				actions = append(actions, sc.Steps...)
				actions = append(actions,
					chromedp.WaitReady("body"),
					chromedp.Location(&location),
					chromedp.Evaluate(`(document.querySelector("h1")||{}).innerText||""`, &heading),
				)
				if err := chromedp.Run(bctx, actions...); err != nil {
					t.Fatalf("%s: %v", sc.Path, err)
				}
				want := sc.WantURL
				if want == "" {
					want = sc.Path
				}
				got, _ := url.Parse(location)
				wantU, _ := url.Parse(want)
				if got == nil || got.Path != wantU.Path {
					t.Fatalf("ended on %s, want %s (redirect or error page)", location, want)
				}
				heading = strings.Join(strings.Fields(heading), " ")
				if sc.Heading == "" && heading == "" {
					t.Fatalf("%s has no <h1> (error page?)", sc.Path)
				}
				if !strings.Contains(strings.ToLower(heading), strings.ToLower(sc.Heading)) {
					t.Fatalf("heading %q, want it to contain %q", heading, sc.Heading)
				}
				// Sections that fade in on scroll would stay blank in a
				// full-page picture: show them, then let the fade finish.
				showAll := chromedp.Evaluate(`document.querySelectorAll(".reveal").forEach(e => e.classList.add("in")); true`, nil)
				if err := chromedp.Run(bctx, showAll, chromedp.Sleep(800*time.Millisecond), chromedp.FullScreenshot(&png, 100)); err != nil {
					t.Fatal(err)
				}
				file := fmt.Sprintf("%s-%s.png", sc.Name, width.Name)
				if err := os.WriteFile(filepath.Join(out, file), png, 0o644); err != nil {
					t.Fatal(err)
				}
				shots = append(shots, shot{Screen: sc.Name, Group: sc.Group, Width: width.Width, File: file,
					URL: got.Path, Heading: heading, Note: sc.Note, Dark: width.Dark})
			})
		}
	}
	writeScreenshotIndex(t, out, shots)
}

// screenshotScreens lists what to capture, grouped as in the #349 audit.
//
// publicRoutes are the public marketing routes from publicPageRoutes. Those
// without a screen of their own below get one, named after the route, at
// every width.
func screenshotScreens(base string, publicRoutes []string) []screen {
	submit := func(sel string) chromedp.Action {
		return chromedp.ActionFunc(func(ctx context.Context) error {
			return chromedp.Run(ctx, chromedp.Submit(sel, chromedp.ByQuery), chromedp.Sleep(300*time.Millisecond), chromedp.WaitReady("body"))
		})
	}
	screens := []screen{
		// Public site and tools.
		{Name: "home", Group: "public", Path: "/", Heading: "Own your business", Widths: publicWidths},
		{Name: "home-keyboard-focus", Group: "public", Path: "/", Heading: "Own your business",
			Steps: []chromedp.Action{chromedp.KeyEvent(kb.Tab), chromedp.KeyEvent(kb.Tab), chromedp.KeyEvent(kb.Tab)},
			Note:  "after pressing Tab three times: the focused link must be visible"},
		{Name: "help", Group: "public", Path: "/help", Heading: "help", Widths: publicWidths},
		{Name: "about", Group: "public", Path: "/about", Heading: "communities prosper", Widths: publicWidths},
		{Name: "profit-margin-calculator", Group: "public", Path: "/tools/profit-margin-calculator", Heading: "margin", Widths: publicWidths},
		{Name: "business-plan-generator", Group: "public", Path: "/tools/business-plan-generator", Heading: "business idea", Widths: publicWidths},

		// First run: signed in, no business yet.
		{Name: "onboarding", Group: "onboarding", As: "fresh", Path: "/onboarding", Heading: "What's your business called?"},
		{Name: "onboarding-details", Group: "onboarding", As: "fresh", Path: "/onboarding?details=1", Heading: "Set up your business"},

		// Owner, with data.
		{Name: "owner-routines", Group: "owner", As: "owner", Path: "/routines", Heading: "Routines", Note: "A new set waiting for the owner, above the ones running."},
		{Name: "owner-routine-workload", Group: "owner", As: "owner", Path: "/routines/workload?plan=1&c0=1&k0=1&c1=1&k1=1&c2=1", Heading: "Can your crew"},
		{Name: "owner-routine-report", Group: "owner", As: "owner", Path: "/routines/report?range=day", Heading: "Daily summary"},
		{Name: "owner-routine-results", Group: "owner", As: "owner", Path: "/routines/results", Heading: "Before and after"},
		{Name: "owner-routine-week", Group: "owner", As: "owner", Path: "/routines/week", Heading: "Your week"},
		{Name: "owner-round", Group: "owner", As: "owner", Path: "/rounds/9001", Heading: "Hourly chicken"},
		{Name: "owner-dashboard", Group: "owner", As: "owner", Path: "/dashboard", Heading: "Good"},
		{Name: "owner-products", Group: "owner", As: "owner", Path: "/products", Heading: "products"},
		{Name: "owner-orders", Group: "owner", As: "owner", Path: "/orders", Heading: "orders"},
		{Name: "owner-pickup-queue", Group: "owner", As: "owner", Path: "/orders/pickups", Heading: "Pickup queue"},
		{Name: "owner-import-business", Group: "owner", As: "owner", Path: "/data/import", Heading: "Import my business"},
		{Name: "owner-customers", Group: "owner", As: "owner", Path: "/customers", Heading: "customers"},
		{Name: "owner-staff", Group: "owner", As: "owner", Path: "/staffs", Heading: "Staff"},
		{Name: "owner-tasks", Group: "owner", As: "owner", Path: "/tasks", Heading: "Aum To-Do"},
		{Name: "owner-schedule", Group: "owner", As: "owner", Path: "/schedule", Heading: "Schedule"},
		{Name: "owner-schedule-rules", Group: "owner", As: "owner", Path: "/schedule/rules", Heading: "Open hours and rules"},
		{Name: "owner-invoices", Group: "owner", As: "owner", Path: "/invoices", Heading: "invoices"},
		{Name: "owner-new-sale", Group: "owner", As: "owner", Path: "/addorder", Heading: "New sale"},
		{Name: "owner-product", Group: "owner", As: "owner", Path: "/products/1", Heading: "Cold brew"},
		{Name: "owner-catalog", Group: "owner", As: "owner", Path: "/products/catalog", Heading: "Share your catalog"},
		{Name: "owner-timesheet", Group: "owner", As: "owner", Path: "/timesheet", Heading: "Timesheet"},
		{Name: "owner-payroll", Group: "owner", As: "owner", Path: "/payroll", Heading: "Payroll"},
		{Name: "owner-business-summary", Group: "owner", As: "owner", Path: "/executive", Heading: "Business summary"},
		{Name: "owner-ledger", Group: "owner", As: "owner", Path: "/ledger", Heading: "Ledger"},
		{Name: "owner-billing", Group: "owner", As: "owner", Path: "/billing", Heading: "Billing"},
		{Name: "owner-billing-validation", Group: "owner", As: "owner", Path: "/billing", WantURL: "/billing/order", Heading: "Billing",
			Steps: []chromedp.Action{submit(`#order form`)},
			Note:  "pay-in-person order sent without a contact name: the error must say what to fix"},
		{Name: "owner-online-store", Group: "owner", As: "owner", Path: "/online-store", Heading: "online store"},

		// Owner, brand-new business: empty states.
		{Name: "empty-dashboard", Group: "owner", As: "empty", Path: "/dashboard", Heading: "Good"},
		{Name: "empty-products", Group: "owner", As: "empty", Path: "/products", Heading: "products"},
		{Name: "empty-orders", Group: "owner", As: "empty", Path: "/orders", Heading: "orders"},
		{Name: "empty-add-product-from-sale", Group: "owner", As: "empty", Path: "/addproduct?next=order", Heading: "Add product",
			Note: "first product, opened from New sale: name, price, stock and cost first"},
		{Name: "empty-add-product-from-sale-validation", Group: "owner", As: "empty", Path: "/addproduct?next=order", Heading: "Add product",
			Steps: []chromedp.Action{chromedp.SetValue(`#name`, "Breakfast tea", chromedp.ByQuery), submit(`main.product-form form`)},
			Note:  "saved with no price or stock: both errors in the first card, typed name kept"},

		// Staff member.
		{Name: "staff-myday", Group: "staff", As: "member", Path: "/myday", Heading: "My day"},
		{Name: "staff-timeclock", Group: "staff", As: "member", Path: "/timeclock", Heading: "Timeclock"},

		// Online store, as a customer, through pickup checkout.
		{Name: "store-catalog", Group: "store", Path: "/shop/corner-shop", Heading: "corner shop",
			Note:   "Product cards at every phone width (#895): long name and description, no photos, one sold out.",
			Widths: append([]string{"desktop", "mobile", "mobile-dark"}, phoneCheckWidths...)},
		{Name: "store-cart", Group: "store", Path: "/shop/corner-shop", WantURL: "/shop/corner-shop/cart", Heading: "Your cart",
			Steps: []chromedp.Action{chromedp.SetValue(`input[data-cents]`, "2", chromedp.ByQuery), submit(`form.commerce-stack`)},
			Note:  "two of the first product added to the cart"},
		{Name: "store-checkout", Group: "store", Path: "/shop/corner-shop", WantURL: "/shop/corner-shop/cart/checkout", Heading: "Checkout",
			Steps: []chromedp.Action{
				chromedp.SetValue(`input[data-cents]`, "1", chromedp.ByQuery), submit(`form.commerce-stack`),
				chromedp.Navigate(base + "/shop/corner-shop/cart/checkout"), chromedp.WaitReady("body"),
			}},
		{Name: "store-order-placed", Group: "store", Path: "/shop/corner-shop", WantURL: "/shop/corner-shop/cart/checkout", Heading: "Order received",
			Steps: []chromedp.Action{
				chromedp.SetValue(`input[data-cents]`, "1", chromedp.ByQuery), submit(`form.commerce-stack`),
				chromedp.Navigate(base + "/shop/corner-shop/cart/checkout"), chromedp.WaitReady("body"),
				chromedp.SetValue(`input[name=name]`, "Pat Example", chromedp.ByQuery),
				chromedp.SetValue(`input[name=email]`, "pat@example.test", chromedp.ByQuery),
				chromedp.SetValue(`input[name=phone]`, "555-0100", chromedp.ByQuery),
				submit(`form[method=post]`),
			},
			Note: "a synthetic pickup order placed and confirmed"},
	}
	covered := map[string]bool{}
	for _, sc := range screens {
		covered[sc.Path] = true
	}
	for _, route := range publicRoutes {
		if covered[route] {
			continue
		}
		name := "public" + strings.ReplaceAll(strings.TrimSuffix(route, "/"), "/", "-")
		screens = append(screens, screen{Name: name, Group: "public", Path: route, Widths: publicWidths})
	}
	return screens
}

// seedScreenshotData creates the made-up businesses and returns a session
// token per role: "owner" (a stocked corner shop with a live online store),
// "empty" (a brand-new business), "member" (a staff member of the corner
// shop) and "fresh" (signed in, no business yet).
func seedScreenshotData(t *testing.T, ctx context.Context, pool *pgxpool.Pool) map[string]string {
	t.Helper()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	accounts := repository.NewAccountRepository(repository.New(pool))
	sessions := map[string]string{}
	signIn := func(role string, u domain.User) {
		t.Helper()
		// Same shape as the app's own tokens: 32 random bytes, URL-safe.
		raw := make([]byte, 32)
		if _, err := rand.Read(raw); err != nil {
			t.Fatal(err)
		}
		token := base64.RawURLEncoding.EncodeToString(raw)
		sum := sha256.Sum256([]byte(token))
		if err := accounts.CreateSession(ctx, u.ID, sum[:], time.Now().Add(2*time.Hour)); err != nil {
			t.Fatal(err)
		}
		sessions[role] = token
	}

	// The corner shop: products, a customer, a staff member, a live store
	// and one online order. No sales tax, so totals are round.
	owner := newAccount(t, ctx, pool, "owner@corner-shop.example")
	ws := owner.Workspace.ID
	exec(`UPDATE workspaces SET name = 'Corner Shop', sales_tax_rate = 0 WHERE id = $1`, ws)
	products := repository.NewProductRepository(repository.New(pool))
	var first int
	for i, item := range []struct {
		name, category string
		price, cost    float64
		stock          int
	}{
		{"Cold brew coffee", "Drinks", 4.50, 1.20, 24},
		{"Everything bagel", "Bakery", 2.75, 0.60, 3},
		{"Local honey 12 oz", "Pantry", 11.00, 5.50, 12},
		{"Oat milk 1 L", "Dairy", 5.25, 2.40, 0},
	} {
		p, err := products.Create(ctx, domain.Product{WorkspaceID: ws, SKU: fmt.Sprintf("CS-%03d", i+1), Name: item.name,
			Category: item.category, Unit: "each", Price: item.price, Cost: item.cost, StockQuantity: item.stock,
			Status: domain.ProductStatusActive}, owner.User)
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			first = p.ID
		}
		if err := repository.SaveOnlinePublishing(ctx, pool, ws, p.ID, repository.OnlinePublishing{
			Published: i < 3, PriceCents: int64(item.price*100 + 0.5), Pickup: true}); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO customers (workspace_id, first_name, last_name, email, phone_number, status, price_level)
		VALUES ($1, 'Jordan', 'Rivera', 'jordan@example.test', '555-0142', 'active', 'retail')`, ws)
	if err := repository.SaveStorefront(ctx, pool, ws, repository.Storefront{WorkspaceID: ws, Slug: "corner-shop",
		DisplayName: "Corner Shop", Description: "Coffee, bagels and pantry basics on Main Street.",
		ContactEmail: "hello@corner-shop.example", PickupAddress: "12 Main St", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := repository.CreateGuestPickup(ctx, pool, repository.GuestPickup{WorkspaceID: ws, Slug: "corner-shop",
		Name: "Sam Example", Email: "sam@example.test", Phone: "555-0199", Token: randomHex(t, 16),
		ExpectedCents: 450, UnitPrices: []int64{450}, Items: []domain.OrderItem{{ProductID: first, Quantity: 1}}}); err != nil {
		t.Fatal(err)
	}
	member, err := accounts.UpsertUser(ctx, "alex@corner-shop.example")
	if err != nil {
		t.Fatal(err)
	}
	exec(`INSERT INTO workspace_members (workspace_id, user_id, role) VALUES ($1, $2, 'member')`, ws, member.ID)
	seedRoutines(t, ctx, pool, owner)
	signIn("owner", owner.User)
	signIn("member", member)

	// A brand-new business with nothing in it, and a person who has
	// signed in but not set up a business yet.
	empty := newAccount(t, ctx, pool, "owner@new-business.example")
	signIn("empty", empty.User)
	fresh, err := accounts.UpsertUser(ctx, "first-visit@example.test")
	if err != nil {
		t.Fatal(err)
	}
	signIn("fresh", fresh)
	return sessions
}

// seedRoutines runs a kitchen store for a few hours: one round done with a
// low reading, some missed, the rest due now, and one new set to review.
func seedRoutines(t *testing.T, ctx context.Context, pool *pgxpool.Pool, owner domain.Account) {
	t.Helper()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	owner.Role = domain.RoleOwner
	now := time.Now().Truncate(time.Hour).Add(-3 * time.Hour)
	clock := func() time.Time { return now }
	repos := repository.New(pool)
	repo := repository.NewRoutineRepository(repos)
	svc := services.NewRoutineService(repo, services.NewTaskService(repository.NewTaskRepository(repos)), nil).WithClock(clock)
	must(svc.SaveSettings(ctx, owner, "06:00, 14:00, 22:00", "00:00", "00:00", false))
	must(svc.SaveSite(ctx, owner, "us-la", "night_two", []string{"kitchen", "fryer", "hood", "cold_food", "fuel", "tanks", "tobacco"}))
	_, err := svc.StagePackage(ctx, owner, "restaurant")
	must(err)
	setup, err := svc.Setup(ctx, owner)
	must(err)
	_, err = svc.Approve(ctx, owner, math.MaxInt32, setup.DraftPrint)
	must(err)
	w := &rounds.Worker{Repo: repo, Loc: time.UTC, Now: clock}
	for i := range 3 {
		now = now.Add(time.Hour)
		_, err = w.RunOnce(ctx)
		must(err)
		if i != 1 {
			continue
		}
		var id int
		must(pool.QueryRow(ctx, `SELECT id FROM routine_rounds WHERE title LIKE 'Hourly chicken%' AND status = 'open'`).Scan(&id))
		_, err = svc.Finish(ctx, owner, id, services.RoundInput{Values: []string{"158.5"}, Broken: "Left fryer is slow to heat"})
		must(err)
	}
	// A fixed address for the picture of one round.
	_, err = pool.Exec(ctx, `UPDATE routine_rounds SET id = 9001 WHERE title LIKE 'Hourly chicken%' AND status = 'open'`)
	must(err)
	_, err = svc.StagePackage(ctx, owner, "gas-station-24h")
	must(err)
}

func randomHex(t *testing.T, n int) string {
	t.Helper()
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(b)
}

var screenshotIndex = template.Must(template.New("index").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><title>AumKeeper screens</title>
<style>body{font:14px system-ui,sans-serif;margin:24px}h2{margin-top:32px}
.row{display:flex;gap:16px;align-items:flex-start;margin:12px 0 28px}
figure{margin:0}figcaption{color:#555;margin-bottom:6px}
img{border:1px solid #ccc;max-width:100%}.desktop img{width:640px}.mobile img{width:195px}</style></head>
<body><h1>AumKeeper screens</h1>
<p>Synthetic data only. Commit {{ .Commit }}, generated {{ .When }}. Screen inventory: issue #349.</p>
{{ range .Screens }}<h2 id="{{ .Name }}">{{ .Name }} <small>({{ .Group }})</small></h2>
<p><code>{{ .URL }}</code> · heading: “{{ .Heading }}”{{ with .Note }} · {{ . }}{{ end }}</p>
<div class="row">{{ range .Shots }}<figure class="{{ .Kind }}"><figcaption>{{ .Width }}px</figcaption>
<a href="{{ .File }}"><img src="{{ .File }}" alt="{{ $.Alt }}" loading="lazy"></a></figure>{{ end }}</div>
{{ end }}</body></html>`))

func writeScreenshotIndex(t *testing.T, out string, shots []shot) {
	t.Helper()
	b, err := json.MarshalIndent(struct {
		Commit    string `json:"commit"`
		Generated string `json:"generated"`
		Shots     []shot `json:"shots"`
	}{screenshotCommit(), time.Now().UTC().Format(time.RFC3339), shots}, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(out, "manifest.json"), append(b, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
	type pic struct {
		File, Kind string
		Width      int
	}
	type group struct {
		Name, Group, URL, Heading, Note string
		Shots                           []pic
	}
	var order []string
	byName := map[string]*group{}
	for _, s := range shots {
		g, ok := byName[s.Screen]
		if !ok {
			g = &group{Name: s.Screen, Group: s.Group, URL: s.URL, Heading: s.Heading, Note: s.Note}
			byName[s.Screen] = g
			order = append(order, s.Screen)
		}
		kind := "desktop"
		if s.Width < 600 {
			kind = "mobile"
		}
		if s.Dark {
			kind += " dark"
		}
		g.Shots = append(g.Shots, pic{File: s.File, Kind: kind, Width: s.Width})
	}
	view := struct {
		When    string
		Commit  string
		Alt     string
		Screens []*group
	}{When: time.Now().UTC().Format(time.RFC3339), Commit: screenshotCommit(), Alt: "screenshot"}
	for _, n := range order {
		view.Screens = append(view.Screens, byName[n])
	}
	f, err := os.Create(filepath.Join(out, "index.html"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := screenshotIndex.Execute(f, view); err != nil {
		t.Fatal(err)
	}
	t.Logf("%d screenshots in %s (open index.html)", len(shots), out)
}

// addLongStoreProduct puts a sold-out product with a long name and
// description, and no photo, in the corner shop's online store, so the
// catalog pictures show how product cards cope on small phones (#895). Only
// the screenshots use it; other tests share seedScreenshotData and count
// its products.
func addLongStoreProduct(t *testing.T, ctx context.Context, pool *pgxpool.Pool) {
	t.Helper()
	var ws, ownerID int
	if err := pool.QueryRow(ctx, `SELECT s.workspace_id, m.user_id FROM storefronts s
		JOIN workspace_members m ON m.workspace_id = s.workspace_id AND m.role = 'owner' WHERE s.slug = 'corner-shop'`).Scan(&ws, &ownerID); err != nil {
		t.Fatal(err)
	}
	p, err := repository.NewProductRepository(repository.New(pool)).Create(ctx, domain.Product{WorkspaceID: ws, SKU: "CS-LONG",
		Name:        "Extra-large wildflower honey and Sicilian lemon sparkling water, twelve-pack",
		Description: "Lightly sweetened with raw wildflower honey from a family apiary two counties over, with real Sicilian lemon juice. Twelve 12 oz cans; keep cold.",
		Category:    "Drinks", Unit: "each", Price: 18.99, Cost: 9, StockQuantity: 0, Status: domain.ProductStatusActive},
		domain.User{ID: ownerID})
	if err != nil {
		t.Fatal(err)
	}
	if err := repository.SaveOnlinePublishing(ctx, pool, ws, p.ID, repository.OnlinePublishing{Published: true, PriceCents: 1899, Pickup: true}); err != nil {
		t.Fatal(err)
	}
}
