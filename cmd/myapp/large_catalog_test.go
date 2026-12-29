package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"aumkeeper/db"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"

	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/cdproto/page"
	cdpruntime "github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/chromedp"
	"github.com/jackc/pgx/v5/pgxpool"
)

// largeCatalog is a business with n+3 products (issue 1391): n ordinary ones,
// then three that come last by name, so they are never on a first page, and
// another business with products that match the same searches.
type largeCatalog struct {
	pool          *pgxpool.Pool
	app           http.Handler
	owner, member shopClient
	ws            int
	zebra, zinnia int // "Zebra ginger beer" (has a case) and "Zinnia seeds"
	rival         int // the other business's zebra
}

func newLargeCatalog(t *testing.T, ctx context.Context, dbURL, schema string, n int) largeCatalog {
	t.Helper()
	pool := isolatedPool(t, ctx, dbURL, schema)
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	s := largeCatalog{pool: pool, app: secureHandler(buildRoutes(render.NewRenderer(loadTemplates(t), false), pool), true)}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%v\n%s", err, sql)
		}
	}
	accounts := repository.NewAccountRepository(repository.New(pool))
	signIn := func(userID int, tok string) shopClient {
		t.Helper()
		if err := accounts.CreateSession(ctx, userID, scheduleTokenHash(tok), time.Now().Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
		return shopClient{t: t, app: s.app, token: tok}
	}
	owner := newAccount(t, ctx, pool, "owner@large.example")
	s.ws, s.owner = owner.Workspace.ID, signIn(owner.User.ID, strings.Repeat("o", 43))
	clerk, err := accounts.UpsertUser(ctx, "clerk@large.example")
	if err != nil {
		t.Fatal(err)
	}
	exec(`INSERT INTO workspace_members (workspace_id, user_id, role) VALUES ($1, $2, 'member')`, s.ws, clerk.ID)
	s.member = signIn(clerk.ID, strings.Repeat("m", 43))

	// Every 7th is out of stock or low, every 50th is not for sale. Half of
	// those at 0 were counted; the rest never were (#1650).
	exec(`INSERT INTO products (workspace_id, sku, name, category, unit, price, cost, stock_quantity, reorder_level, status)
		SELECT $1, 'S-' || g, 'Convenience product number ' || lpad(g::text, 5, '0'), 'Cat ' || (g % 40), 'each',
		       9.99, 7.77, CASE WHEN g % 14 = 0 THEN 0 WHEN g % 7 = 0 THEN 2 ELSE 12 END, CASE WHEN g % 3 = 0 THEN 0 ELSE 5 END,
		       CASE WHEN g % 50 = 0 THEN 'inactive' ELSE 'active' END
		FROM generate_series(1, $2) g`, s.ws, n)
	exec(`WITH c AS (INSERT INTO stock_counts (workspace_id, status, created_email, posted_at) VALUES ($1, 'posted', 'owner@large.example', NOW()) RETURNING id)
		INSERT INTO stock_count_lines (count_id, product_id, expected, counted, applied_change)
		SELECT c.id, p.id, 0, 0, 0 FROM c, products p WHERE p.workspace_id = $1 AND p.stock_quantity = 0 AND substr(p.sku, 3)::int % 28 = 0`, s.ws)
	exec(`INSERT INTO product_codes (workspace_id, product_id, kind, code)
		SELECT workspace_id, id, 'barcode', (100000000000 + id)::text FROM products`)
	add := func(ws int, sku, name, category, status, code string, price float64) int {
		t.Helper()
		var id int
		if err := pool.QueryRow(ctx, `INSERT INTO products (workspace_id, sku, name, category, unit, price, cost, stock_quantity, status)
			VALUES ($1, $2, $3, $4, 'each', $5, 7.77, 40, $6) RETURNING id`, ws, sku, name, category, price, status).Scan(&id); err != nil {
			t.Fatal(err)
		}
		exec(`INSERT INTO product_codes (workspace_id, product_id, kind, code) VALUES ($1, $2, 'barcode', $3)`, ws, id, code)
		return id
	}
	s.zebra = add(s.ws, "ZGB-1", "Zebra ginger beer", "Soda", "active", "049000099991", 12.5)
	s.zinnia = add(s.ws, "ZIN-1", "Zinnia seeds", "Garden", "active", "049000099992", 20)
	add(s.ws, "ZOLD-1", "Zebra retired", "Soda", "inactive", "049000099993", 1)
	pack := func(name string, units int, price float64, active bool, code string) {
		t.Helper()
		var id int
		if err := pool.QueryRow(ctx, `INSERT INTO product_packs (workspace_id, product_id, name, units, price, active)
			VALUES ($1, $2, $3, $4, $5, $6) RETURNING id`, s.ws, s.zebra, name, units, price, active).Scan(&id); err != nil {
			t.Fatal(err)
		}
		exec(`INSERT INTO product_codes (workspace_id, product_id, pack_id, kind, code) VALUES ($1, $2, $3, 'barcode', $4)`, s.ws, s.zebra, id, code)
	}
	pack("Case of 12", 12, 100, true, "049000099994")
	pack("Old crate", 24, 150, false, "049000099995")

	other := newAccount(t, ctx, pool, "rival@large.example")
	s.rival = add(other.Workspace.ID, "ZGB-1", "Zebra rival brew", "Soda", "active", "049000099996", 3)
	exec(`ANALYZE`)
	return s
}

func (s largeCatalog) addVariant(t *testing.T, ctx context.Context, name, variant, code string) int {
	t.Helper()
	var id int
	if err := s.pool.QueryRow(ctx, `WITH f AS (INSERT INTO product_families (workspace_id, name) VALUES ($1, $2)
			ON CONFLICT (workspace_id, lower(name)) DO UPDATE SET name = EXCLUDED.name RETURNING id),
		p AS (INSERT INTO products (workspace_id, sku, name, price, stock_quantity, family_id, variant)
			SELECT $1, 'V-' || $4::text, $2, 5, 9, f.id, $3 FROM f RETURNING id)
		INSERT INTO product_codes (workspace_id, product_id, kind, code) SELECT $1, p.id, 'barcode', $4 FROM p RETURNING product_id`,
		s.ws, name, variant, code).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

var itemID = regexp.MustCompile(`class="(?:item|tile)[^"]*"\s+data-id="(\d+)"`)

func itemIDs(html string) []int {
	var out []int
	for _, m := range itemID.FindAllStringSubmatch(html, -1) {
		id, _ := strconv.Atoi(m[1])
		out = append(out, id)
	}
	return out
}

func largeCatalogDB(t *testing.T) string {
	t.Helper()
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	return dbURL
}

// With 10,000 products the products and New sale pages stay small, and every
// product is still found by name, SKU or barcode: only this business's, and
// never with a cost for a member (issue 1391).
func TestLargeCatalogPages(t *testing.T) {
	ctx := context.Background()
	s := newLargeCatalog(t, ctx, largeCatalogDB(t), "large_catalog", 10000)
	products := services.NewProductService(repository.NewProductRepository(repository.New(s.pool)))
	all, err := products.ListProducts(ctx, s.ws)
	if err != nil {
		t.Fatal(err)
	}

	t.Run("under 1 MB", func(t *testing.T) {
		for _, path := range []string{"/products", "/addorder", "/products/rows", "/addorder/products"} {
			start := time.Now()
			body := s.owner.page(path)
			t.Logf("%s: %d KB in %v", path, len(body)/1000, time.Since(start).Round(time.Millisecond))
			if len(body) >= 1_000_000 {
				t.Errorf("GET %s sends %.1f MB; want under 1 MB", path, float64(len(body))/1e6)
			}
			if n := len(itemIDs(body)); n != services.ProductPage {
				t.Errorf("GET %s shows %d products, want a page of %d", path, n, services.ProductPage)
			}
		}
	})

	t.Run("finds any product", func(t *testing.T) {
		for _, q := range []string{"zebra ginger", "ZEBRA GINGER", "zgb-1", "049000099991", "9000099991"} {
			for _, path := range []string{"/products/rows", "/addorder/products"} {
				if got := itemIDs(s.owner.page(path + "?q=" + url.QueryEscape(q))); !slices.Equal(got, []int{s.zebra}) {
					t.Errorf("%s: %q found %v, want only %d", path, q, got, s.zebra)
				}
			}
		}
		if body := s.owner.page("/addorder/products?q=nothing+like+this"); !strings.Contains(body, `data-found="0"`) {
			t.Errorf("a search with no match does not say so: %.200s", body)
		}
		// An exact code leads, however many products contain it.
		if got := itemIDs(s.owner.page("/addorder/products?q=s-1")); len(got) != services.ProductPage || got[0] != skuID(all, "S-1") {
			t.Errorf("S-1 is not first of its matches: %v", got[:min(3, len(got))])
		}
		// Not for sale, or a pack no longer sold: not on the sale page.
		for _, code := range []string{"049000099993", "049000099995"} {
			if got := itemIDs(s.owner.page("/addorder/products?q=" + code)); len(got) != 0 {
				t.Errorf("the sale page offers %v for %s, which isn't sold", got, code)
			}
			if got := itemIDs(s.owner.page("/products/rows?q=" + code)); len(got) != 1 {
				t.Errorf("the products page finds %v for %s, want its product", got, code)
			}
		}
		// Text Postgres can't store is a search with no match, not an error.
		s.owner.page("/products/rows?q=%00%ff")
	})

	t.Run("only this business", func(t *testing.T) {
		paths := []string{"/products", "/addorder", fmt.Sprintf("/addorder?product=%d", s.rival)}
		for _, q := range []string{"q=zebra", "q=049000099996", "q=rival", "category=Soda",
			fmt.Sprintf("product=%d", s.rival), fmt.Sprintf("ids=%d,%d", s.zebra, s.rival)} {
			paths = append(paths, "/products/rows?"+q, "/addorder/products?"+q)
		}
		for _, path := range paths {
			if body := s.owner.page(path); strings.Contains(body, "rival brew") || slices.Contains(itemIDs(body), s.rival) {
				t.Errorf("GET %s shows another business's product", path)
			}
		}
		if rec := (shopClient{t: t, app: s.app, token: "none"}).do(http.MethodGet, "/addorder/products?q=zebra", nil); rec.Code == http.StatusOK {
			t.Error("the products are served without signing in")
		}
	})

	t.Run("a member never gets cost or margin", func(t *testing.T) {
		if body := s.owner.page("/products/rows?q=zebra+ginger"); !strings.Contains(body, `data-cost-text="$7.77"`) || !strings.Contains(body, `data-margin="38"`) {
			t.Error("the owner's rows have no cost or margin, so this test checks nothing")
		}
		for _, path := range []string{"/products", "/products/rows", "/products/rows?q=zebra", fmt.Sprintf("/products/rows?product=%d", s.zebra),
			"/addorder", "/addorder/products", "/addorder/products?q=zebra", fmt.Sprintf("/addorder/products?ids=%d", s.zebra)} {
			body := s.member.page(path)
			if len(itemIDs(body)) == 0 {
				t.Errorf("GET %s shows the member no products", path)
			}
			if regexp.MustCompile(`7\.77|:777\b|data-margin="[^"]`).MatchString(body) {
				t.Errorf("GET %s sends a member cost or margin", path)
			}
		}
	})

	t.Run("counts, tabs and sorts cover the whole catalog", func(t *testing.T) {
		count := func(ok func(domain.Product) bool) (n int) {
			for _, p := range all {
				if ok(p) {
					n++
				}
			}
			return n
		}
		active := count(func(p domain.Product) bool { return p.Status == domain.ProductStatusActive })
		restock := count(domain.Product.OnReorderList)
		uncounted := count(func(p domain.Product) bool { return p.Status == domain.ProductStatusActive && p.NotCounted })
		if uncounted == 0 || restock == 0 {
			t.Fatalf("%d not counted and %d to restock, so this test checks nothing", uncounted, restock)
		}
		page := s.owner.page("/products")
		for _, want := range []string{
			fmt.Sprintf(`Active<span class="n">%d</span>`, active),
			fmt.Sprintf(`Restock<span class="n">%d</span>`, restock),
			fmt.Sprintf(`Not counted<span class="n">%d</span>`, uncounted),
			fmt.Sprintf(`Not for sale<span class="n">%d</span>`, len(all)-active),
			`data-cat="Garden"`, `data-cat="Cat 39"`,
		} {
			if !strings.Contains(page, want) {
				t.Errorf("/products lacks %s", want)
			}
		}
		if sale := s.owner.page("/addorder"); !strings.Contains(sale, `data-cat="Garden"`) {
			t.Error("the sale page lacks a category that isn't on its first page")
		}
		for q, want := range map[string]int{
			"show=active": active, "show=restock": restock, "show=uncounted": uncounted, "show=inactive": len(all) - active,
			"show=active&category=cat+3": count(func(p domain.Product) bool { return p.Status == "active" && p.Category == "Cat 3" }),
		} {
			if body := s.owner.page("/products/rows?" + q); !strings.Contains(body, fmt.Sprintf(`data-found="%d"`, want)) {
				t.Errorf("?%s: want %d found, got %.60s", q, want, body)
			}
		}
		if got := itemIDs(s.owner.page("/products/rows?show=active&sort=price-desc")); got[0] != s.zinnia || got[1] != s.zebra {
			t.Errorf("price, high to low, starts %v", got[:2])
		}
		// Paging through a tab shows each of its products once.
		seen := map[int]bool{}
		for offset := "0"; offset != ""; {
			body := s.owner.page("/products/rows?show=restock&sort=stock-asc&offset=" + offset)
			for _, id := range itemIDs(body) {
				if seen[id] {
					t.Fatalf("product %d is on two pages", id)
				}
				seen[id] = true
			}
			offset = regexp.MustCompile(`data-next="(\d+)"`).FindStringSubmatch(body)[1]
			if offset == "0" {
				offset = ""
			}
		}
		if len(seen) != restock {
			t.Errorf("paging shows %d products to restock, want %d", len(seen), restock)
		}
	})

	t.Run("lines keep their product after a form error", func(t *testing.T) {
		rec := s.owner.do(http.MethodPost, "/addorder", url.Values{
			"customer": {"walkin"}, "token": {"t1"}, "product": {strconv.Itoa(s.zebra)}, "quantity": {"two"}, "pack": {"0"}, "discount": {""},
		})
		body := rec.Body.String()
		if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(body, fmt.Sprintf(`<option value="%d" data-price="12.5" selected>`, s.zebra)) {
			t.Errorf("status %d; the line lost its product", rec.Code)
		}
		if !slices.Contains(itemIDs(body), s.zebra) {
			t.Error("the page has no tile for the line's product, so its script would drop the line")
		}
		if len(body) >= 1_000_000 {
			t.Errorf("the form error page is %d bytes", len(body))
		}
	})

	t.Run("a product just added is offered first", func(t *testing.T) {
		if got := itemIDs(s.owner.page(fmt.Sprintf("/addorder?product=%d", s.zinnia))); got[0] != s.zinnia {
			t.Errorf("first tile is %d, want %d", got[0], s.zinnia)
		}
	})

	t.Run("a variant is found by the name its tile shows", func(t *testing.T) {
		large := s.addVariant(t, ctx, "Zinnia seeds", "Large", "049000099981")
		s.addVariant(t, ctx, "Zinnia seeds", "Larger", "049000099982")
		if got := itemIDs(s.owner.page("/addorder/products?q=" + url.QueryEscape("zinnia seeds · Large"))); len(got) != 2 || got[0] != large {
			t.Errorf("found %v, want %d first of two", got, large)
		}
		if got := itemIDs(s.owner.page("/addorder/products?q=" + url.QueryEscape("beer ·"))); len(got) != 0 {
			t.Errorf("a product without a variant is found by a dot its tile doesn't show: %v", got)
		}
	})

	t.Run("bad requests", func(t *testing.T) {
		for _, path := range []string{"/addorder/products?ids=", "/addorder/products?ids=1,x", "/addorder/products?ids=1" + strings.Repeat(",1", services.ProductPage)} {
			if rec := s.owner.do(http.MethodGet, path, nil); rec.Code != http.StatusBadRequest {
				t.Errorf("GET %.40s: status %d, want 400", path, rec.Code)
			}
		}
	})
}

func skuID(all []domain.Product, sku string) int {
	for _, p := range all {
		if p.SKU == sku {
			return p.ID
		}
	}
	return 0
}

// At the threshold the pages still send every product, with no paging; one
// product more starts it.
func TestSmallCatalogIsSentWhole(t *testing.T) {
	ctx := context.Background()
	s := newLargeCatalog(t, ctx, largeCatalogDB(t), "small_catalog", services.SmallCatalog-3)
	const paging = `data-found=`
	body := s.owner.page("/products")
	if n := len(itemIDs(body)); n != services.SmallCatalog || strings.Contains(body, paging) {
		t.Errorf("/products shows %d of %d products (paged: %v)", n, services.SmallCatalog, strings.Contains(body, paging))
	}
	var active int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM products WHERE workspace_id = $1 AND status = 'active'`, s.ws).Scan(&active); err != nil {
		t.Fatal(err)
	}
	body = s.owner.page("/addorder")
	if n := len(itemIDs(body)); n != active || strings.Contains(body, paging) {
		t.Errorf("/addorder shows %d of %d products (paged: %v)", n, active, strings.Contains(body, paging))
	}
	if n := strings.Count(body, `<option value="`+strconv.Itoa(s.zebra)+`"`); n != 3 {
		t.Errorf("the plain form offers a product on %d of its 3 lines", n)
	}

	if _, err := s.pool.Exec(ctx, `INSERT INTO products (workspace_id, sku, name, price) VALUES ($1, 'ONE-MORE', 'One more', 1)`, s.ws); err != nil {
		t.Fatal(err)
	}
	if body := s.owner.page("/products"); !strings.Contains(body, paging) || len(itemIDs(body)) != services.ProductPage {
		t.Error("/products is not paged past the threshold")
	}
}

// largeCatalogTill is a browser signed in to a large catalog's owner.
type largeCatalogTill struct {
	largeCatalog
	t    *testing.T
	base string
	ctx  context.Context // the browser's
	// down fails the new endpoints, as a lost connection would; delay holds
	// them up by that long, so a scanner is ahead of the answers.
	down  atomic.Bool
	delay atomic.Int64
	// noPlaced fails the check whether a sale was recorded, and lostAnswer
	// records a charge but answers 502.
	noPlaced, lostAnswer atomic.Bool
	// lostPark parks and resumes sales but answers 502. lateCharge answers a
	// charge with 502 and leaves it in late, to be recorded when called.
	lostPark, lateCharge atomic.Bool
	// lostStartOver starts a sale over but answers 502. oldServer answers as
	// the release before one-time sale keys did, during a deploy.
	// blocked turns saving away, as a sign-in or plan check would.
	// failPark answers 502 to a park without parking.
	lostStartOver, oldServer, blocked, failPark atomic.Bool
	late                                        chan func()
}

func newLargeCatalogTill(t *testing.T, schema string, n int, viewport chromedp.Action) *largeCatalogTill {
	t.Helper()
	dbURL, chrome := needBrowser(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	b := &largeCatalogTill{t: t, late: make(chan func(), 1), base: "http://" + ln.Addr().String()}
	t.Setenv("BASE_URL", b.base)
	b.largeCatalog = newLargeCatalog(t, context.Background(), dbURL, schema, n)
	t.Chdir("../..")
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/products/rows" || r.URL.Path == "/addorder/products" || r.URL.Path == "/products/counts/rows" {
			if b.down.Load() {
				http.Error(w, "down", http.StatusBadGateway)
				return
			}
			time.Sleep(time.Duration(b.delay.Load()))
		}
		if r.URL.Path == "/addorder/placed" && b.noPlaced.Load() {
			http.Error(w, "down", http.StatusBadGateway)
			return
		}
		if r.URL.Path == "/addorder" && r.Method == http.MethodPost && b.lateCharge.Load() {
			body, _ := io.ReadAll(r.Body)
			req := r.Clone(context.Background())
			req.Body = io.NopCloser(bytes.NewReader(body))
			b.late <- func() { b.app.ServeHTTP(httptest.NewRecorder(), req) }
			http.Error(w, "lost", http.StatusBadGateway)
			return
		}
		if b.blocked.Load() && r.Method == http.MethodPost {
			http.Redirect(w, r, "/dashboard?plan=ended", http.StatusSeeOther)
			return
		}
		if b.failPark.Load() && r.Method == http.MethodPost && r.URL.Path == "/addorder/parked" {
			http.Error(w, "down", http.StatusBadGateway)
			return
		}
		if b.oldServer.Load() && r.Method == http.MethodPost {
			switch {
			case r.URL.Path == "/addorder/parked": // it refuses fields it doesn't know
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadRequest)
				_, _ = io.WriteString(w, `{"message":"That sale was not readable. Try again."}`)
				return
			case r.URL.Path == "/addorder/startover", strings.HasSuffix(r.URL.Path, "/open"):
				http.NotFound(w, r)
				return
			}
		}
		lost := strings.HasPrefix(r.URL.Path, "/addorder/parked") && b.lostPark.Load() || r.URL.Path == "/addorder/startover" && b.lostStartOver.Load() || r.URL.Path == "/addorder" && b.lostAnswer.Load()
		if r.Method == http.MethodPost && lost {
			b.app.ServeHTTP(httptest.NewRecorder(), r)
			http.Error(w, "lost", http.StatusBadGateway)
			return
		}
		b.app.ServeHTTP(w, r)
	}))
	srv.Listener.Close()
	srv.Listener = ln
	srv.Start()
	t.Cleanup(srv.Close)

	allocCtx, cancelAlloc := chromeAllocator(context.Background(), chrome)
	t.Cleanup(cancelAlloc)
	bctx, cancel := newChrome(t, allocCtx)
	t.Cleanup(cancel)
	bctx, cancelT := context.WithTimeout(bctx, 180*time.Second)
	t.Cleanup(cancelT)
	b.ctx = bctx
	chromedp.ListenTarget(bctx, func(ev any) {
		if e, ok := ev.(*cdpruntime.EventExceptionThrown); ok {
			t.Errorf("script error: %s", e.ExceptionDetails.Error())
		}
	})
	b.run(t, "sign in", viewport,
		network.SetCookie("aumkeeper_session", b.owner.token).WithDomain("127.0.0.1").WithPath("/").WithHTTPOnly(true))
	return b
}

func (b *largeCatalogTill) run(t *testing.T, what string, actions ...chromedp.Action) {
	t.Helper()
	if err := chromedp.Run(b.ctx, actions...); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
}

func (b *largeCatalogTill) wait(t *testing.T, what, expr string) {
	t.Helper()
	if err := chromedp.Run(b.ctx, chromedp.Poll(expr, nil, chromedp.WithPollingTimeout(10*time.Second))); err != nil {
		var state string
		_ = chromedp.Run(b.ctx, chromedp.Evaluate(`location.pathname + "\n" + document.querySelector("main").innerText.slice(0, 1500)`, &state))
		t.Fatalf("%s: %v\n%s", what, err, state)
	}
}

// scan types into the product box, as a scanner does when text ends in \r.
func scan(text string) chromedp.Action {
	return chromedp.SendKeys("#prodSearch", text, chromedp.ByQuery)
}

// cart is the sale's lines as "name=quantity", in order.
const cart = `[...document.querySelectorAll("#cart .line")].map(l => l.querySelector(".t").textContent + "=" + l.querySelector("input").value).join("|")`

// On a phone with 10,000 products: scan, search, reload and park a sale of
// products that aren't on the page, lose the connection, and take payment;
// then find, page and open products on the products page.
func TestLargeCatalogInBrowser(t *testing.T) {
	s := newLargeCatalogTill(t, "e2e_large_catalog", 10000, chromedp.EmulateViewport(390, 844, chromedp.EmulateMobile))
	ctx, base, down := context.Background(), s.base, &s.down
	run := func(what string, actions ...chromedp.Action) { t.Helper(); s.run(t, what, actions...) }
	wait := func(what, expr string) { t.Helper(); s.wait(t, what, expr) }
	keys := scan

	run("open the sale page",
		chromedp.Navigate(base+"/addorder"),
		chromedp.WaitVisible(`.tile`, chromedp.ByQuery))
	wait("the first page of tiles", `document.querySelectorAll(".tile").length === 100 && !document.querySelector('.tile[data-name^="Zebra"]')`)

	// Three scans typed without waiting for an answer: a case, the bottle,
	// and another product. Then the same bottle again.
	s.delay.Store(int64(400 * time.Millisecond))
	run("scan", keys("049000099994\r"), keys("049000099991\r"), keys("049000099992\r"))
	wait("no charge while a scan is looked up", `document.getElementById("barCharge").getAttribute("aria-disabled") === "true"`)
	wait("every scan is in the sale", cart+` === "Zebra ginger beer · Case of 12=1|Zebra ginger beer=1|Zinnia seeds=1"`)
	s.delay.Store(0)
	run("scan a known product", keys("049000099991\r"))
	wait("the scan adds one more", cart+` === "Zebra ginger beer · Case of 12=1|Zebra ginger beer=2|Zinnia seeds=1"`)

	run("scan an unknown code", keys("5555555\r"))
	wait("it says so", `document.getElementById("toast").textContent.includes("Nothing matches")`)

	// The code is left selected, so typing replaces it.
	run("the scan was not added: nothing is paid until that is settled", chromedp.Evaluate(`document.getElementById("barCharge").click()`, nil))
	wait("it is shown", `document.getElementById("ticket").dataset.view === "sale" && document.activeElement.id === "missedAgain" && document.getElementById("prodError").innerText.includes("5555555")`)
	run("dismiss it", chromedp.Click("#missedOK", chromedp.ByQuery))
	run("search by name", chromedp.Evaluate(`document.getElementById("prodSearch").select()`, nil), keys("number 0999"))
	wait("the matches", `document.querySelectorAll(".tile").length === 10 && document.querySelector(".tile").dataset.name === "Convenience product number 09990"
		&& document.getElementById("tilesCount").textContent === "Showing 10 of 10 products"`)
	run("add one", chromedp.Click(`.tile[data-name="Convenience product number 09993"]`, chromedp.ByQuery))
	const full = "Zebra ginger beer · Case of 12=1|Zebra ginger beer=2|Zinnia seeds=1|Convenience product number 09993=1"
	wait("it is in the sale", cart+` === "`+full+`"`)

	// The connection fails: the scan is named as not added, and a reload
	// keeps the sale until its products can be loaded.
	down.Store(true)
	run("scan offline", chromedp.Click(".catalog .search .clear", chromedp.ByQuery), keys("100000000501\r"))
	wait("the missed scan is named", `!document.getElementById("prodError").hidden && document.getElementById("prodError").innerText.includes("100000000501")`)
	down.Store(false)
	run("try again", chromedp.Click("#prodError button", chromedp.ByQuery))
	wait("the missed scan is added", cart+`.startsWith("`+full+`|") && document.getElementById("prodError").hidden`)
	run("take it out again", chromedp.Evaluate(`document.querySelector("#cart .line:last-child [data-k=rm]").click()`, nil))

	down.Store(true)
	run("reload offline", chromedp.Reload())
	wait("the kept sale is said to be saved", `!document.getElementById("verifyDraft").hidden && document.getElementById("restored").innerText.includes("still saved")`)
	down.Store(false)
	run("check again", chromedp.Click("#verifyDraft", chromedp.ByQuery))
	wait("the kept sale is back", cart+` === "`+full+`" && !document.getElementById("orderForm").inert`)

	// Park it, and pick it up on a page that doesn't have its products.
	run("park", chromedp.Evaluate(`document.getElementById("parkSale").click(); document.getElementById("parkGo").click()`, nil))
	wait("parked", `document.querySelectorAll("#parkedList li").length === 1 && !document.querySelector("#cart .line")`)
	run("reload", chromedp.Reload())
	wait("the parked sale is listed", `document.querySelectorAll("#parkedList li").length === 1`)
	down.Store(true)
	run("resume offline", chromedp.Evaluate(`document.querySelector("#parkedList button").click()`, nil))
	wait("it stays parked", `document.getElementById("parkStatus").textContent.includes("didn't go through")`)
	down.Store(false)
	run("resume", chromedp.Evaluate(`document.querySelector("#parkedList button").click()`, nil))
	wait("the parked sale is back", cart+` === "`+full+`"`)

	run("pay", chromedp.Click("#barCharge", chromedp.ByQuery), chromedp.WaitVisible("#quick button", chromedp.ByQuery),
		chromedp.Evaluate(`document.querySelector("#quick button").click(); document.getElementById("complete").click()`, nil))
	run("the receipt", chromedp.WaitVisible("#print", chromedp.ByQuery))
	var lines, zebraStock int
	if err := s.pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM order_items i JOIN orders o ON o.id = i.order_id WHERE o.workspace_id = $1),
		(SELECT stock_quantity FROM products WHERE id = $2)`, s.ws, s.zebra).Scan(&lines, &zebraStock); err != nil {
		t.Fatal(err)
	}
	if lines != 4 || zebraStock != 40-12-2 {
		t.Errorf("the sale has %d lines and leaves %d zebra; want 4 and 26", lines, zebraStock)
	}

	run("the products not counted yet", chromedp.Navigate(base+"/products?show=uncounted"))
	wait("only they are listed, and where to count them", `document.querySelectorAll(".item").length === 100 &&
		[...document.querySelectorAll(".item")].every(function (el) { return el.innerText.includes("Not counted yet"); }) &&
		document.querySelector('#uncounted-note a[href="/products/counts"]').offsetHeight > 0`)
	run("open the products page", chromedp.Navigate(base+"/products"), chromedp.WaitVisible(".item", chromedp.ByQuery))
	run("show more", chromedp.Evaluate(`document.getElementById("rows-more").click()`, nil))
	wait("two pages", `document.querySelectorAll(".item").length === 200`)
	run("search", chromedp.SendKeys("#q", "049000099994", chromedp.ByQuery))
	wait("the one match", `document.querySelectorAll(".item").length === 1 && document.querySelector(".item").dataset.name === "Zebra ginger beer"`)
	run("open it", chromedp.Click(".item", chromedp.ByQuery))
	wait("its sheet", `document.getElementById("sheet").open && document.getElementById("s-cost").textContent === "$7.77"`)
	run("a link to one product and the restock tab", chromedp.Navigate(fmt.Sprintf("%s/products?show=restock&product=%d", base, s.zinnia)))
	wait("both", `document.getElementById("s-name").textContent === "Zinnia seeds" && document.querySelector(".item").dataset.stock === "0"`)
	down.Store(true)
	run("filter offline", chromedp.Evaluate(`document.querySelector('[data-seg=active]').click()`, nil))
	wait("it says the list didn't load", `!document.getElementById("rows-error").hidden && !document.querySelector(".item")`)
	down.Store(false)
	run("try again", chromedp.Evaluate(`document.getElementById("rows-more").click()`, nil))
	wait("the list is back", `document.getElementById("rows-error").hidden && document.querySelectorAll(".item").length === 100`)
}

// What a cashier may do while a scan is still being looked up, or after a
// lookup failed (the review of issue 1391).
func TestLargeCatalogPendingScansInBrowser(t *testing.T) {
	ctx := context.Background()
	s := newLargeCatalogTill(t, "e2e_large_pending", 400, chromedp.EmulateViewport(1280, 900))
	s.addVariant(t, ctx, "Zinnia seeds", "Large", "049000099981")
	s.addVariant(t, ctx, "Zinnia seeds", "Larger", "049000099982")
	const (
		zebra, zinnia = "049000099991", "049000099992"
		first         = `document.querySelector('.tile[data-sku="S-1"]').click();`
		firstLine     = "Convenience product number 00001=1"
		refused       = `document.getElementById("toast").textContent.includes("is being")`
		moreOff       = `document.getElementById("tilesMore").disabled`
	)
	js := func(t *testing.T, what, script string) {
		t.Helper()
		s.run(t, what, chromedp.Evaluate(`(() => { `+script+` })()`, nil))
	}
	check := func(t *testing.T, what, expr string) {
		t.Helper()
		var ok bool
		s.run(t, what, chromedp.Evaluate(expr, &ok))
		if !ok {
			t.Errorf("not so: %s", what)
		}
	}
	// fresh opens an empty sale; lookups then take as long as delay.
	fresh := func(t *testing.T, delay time.Duration) {
		t.Helper()
		s.down.Store(false)
		s.noPlaced.Store(false)
		s.lostAnswer.Store(false)
		s.delay.Store(0)
		s.run(t, "open the sale page", chromedp.Navigate(s.base+"/orders"), chromedp.Evaluate(`localStorage.clear()`, nil),
			chromedp.Navigate(s.base+"/addorder"), chromedp.WaitVisible(".tile", chromedp.ByQuery))
		s.delay.Store(int64(delay))
	}
	orders := func(t *testing.T) (n int) {
		t.Helper()
		if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM orders WHERE workspace_id = $1`, s.ws).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	// The answer to a scan made just before is in by now, wanted or not.
	const slow = 1200 * time.Millisecond
	answered := chromedp.Sleep(slow + 600*time.Millisecond)

	t.Run("a paid sale can't be completed until the scan is in it", func(t *testing.T) {
		fresh(t, 2*time.Second)
		js(t, "pay the first product", first+`document.getElementById("charge").click(); document.querySelector("#quick button").click();`)
		s.run(t, "scan", scan(zinnia+"\r"))
		js(t, "try every way to complete", `const c = document.getElementById("complete"); c.click();
			c.setAttribute("aria-disabled", "false"); c.click();
			for (const o of [{ key: "F9" }, { key: "Enter", ctrlKey: true }]) document.body.dispatchEvent(new KeyboardEvent("keydown", { ...o, bubbles: true, cancelable: true }));`)
		s.wait(t, "the scan is added and more is due", cart+` === "`+firstLine+`|Zinnia seeds=1" && document.getElementById("dueLabel").textContent === "Still to pay"
			&& document.getElementById("complete").getAttribute("aria-disabled") === "true"`)
		if n := orders(t); n != 0 {
			t.Fatalf("%d orders were recorded without the scanned product", n)
		}
		js(t, "pay the rest", `document.querySelector("#quick button").click(); document.getElementById("complete").click();`)
		s.run(t, "the receipt", chromedp.WaitVisible("#print", chromedp.ByQuery))
		var lines int
		if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM order_items i JOIN orders o ON o.id = i.order_id WHERE o.workspace_id = $1`, s.ws).Scan(&lines); err != nil {
			t.Fatal(err)
		}
		if lines != 2 {
			t.Errorf("the sale has %d lines, want 2", lines)
		}
	})

	t.Run("Clear drops a pending scan", func(t *testing.T) {
		fresh(t, slow)
		js(t, "add one", first)
		s.run(t, "scan", scan(zinnia+"\r"))
		js(t, "clear", `const c = document.getElementById("clearSale"); c.click(); c.click();`)
		s.run(t, "wait for the answer", answered)
		check(t, "the next sale is empty, and so is the box", cart+` === "" && document.getElementById("prodSearch").value === ""`)
		s.delay.Store(0)
		s.run(t, "scan for the next customer", scan(zebra+"\r"))
		s.wait(t, "only their product", cart+` === "Zebra ginger beer=1"`)
	})

	t.Run("a parked sale is not resumed into a pending scan", func(t *testing.T) {
		fresh(t, 0)
		js(t, "park one", first+`document.getElementById("parkSale").click(); document.getElementById("parkGo").click();`)
		s.wait(t, "parked", `document.querySelectorAll("#parkedList li").length === 1 && !document.querySelector("#cart .line")`)
		s.delay.Store(int64(slow))
		s.run(t, "scan", scan(zinnia+"\r"))
		js(t, "resume", `document.querySelector("#parkedList button").click();`)
		s.run(t, "wait for the answer", answered)
		check(t, "the scan is its own sale and the other stays parked", cart+` === "Zinnia seeds=1" && document.querySelectorAll("#parkedList li").length === 1`)

		// A scan or tap while the resume is on its way is refused, not lost.
		fresh(t, slow)
		s.wait(t, "listed", `document.querySelectorAll("#parkedList li").length === 1`)
		js(t, "hold the resume", `const f = window.fetch; window.fetch = async (u, o) => { if (String(u).endsWith("/open")) await new Promise(r => setTimeout(r, 700)); return f(u, o); };
			document.querySelector("#parkedList button").click();`)
		s.run(t, "scan", scan(zinnia+"\r"))
		check(t, "the scan is refused and still in the box", refused+` && document.getElementById("prodSearch").value === "`+zinnia+`"`)
		s.run(t, "wait for the answer", answered)
		check(t, "the resumed sale is as it was parked", cart+` === "`+firstLine+`"`)
		s.run(t, "scan it again", chromedp.SendKeys("#prodSearch", "\r", chromedp.ByQuery))
		s.wait(t, "now it is added", cart+` === "`+firstLine+`|Zinnia seeds=1"`)
	})

	t.Run("nothing is added to a sale being parked", func(t *testing.T) {
		fresh(t, 0)
		s.run(t, "scan", scan(zebra+"\r"))
		s.wait(t, "one line", cart+` === "Zebra ginger beer=1"`)
		hold := func(result string) string {
			return `const f = window.fetch; window.fetch = async (u, o) => { if (String(u) === "/addorder/parked" && o.method === "POST") { window.fetch = f;
				await new Promise(r => { window.answer = r; }); ` + result + ` } return f(u, o); };
				document.getElementById("parkGo").click(); document.getElementById("toast").textContent = "";`
		}
		again := `document.getElementById("toast").textContent = "";`
		// It can't be parked: the sale stays and can be added to again.
		js(t, "park, to be refused", hold(`return new Response(JSON.stringify({ message: "Too many parked sales." }), { status: 422 });`))
		js(t, "tap a product", first)
		check(t, "the tap is refused", refused+` && `+cart+` === "Zebra ginger beer=1"`)
		js(t, "forget the message", again)
		s.run(t, "scan a known product", scan(zebra+"\r"))
		check(t, "the known scan is refused", refused+` && `+cart+` === "Zebra ginger beer=1"`)
		js(t, "forget the message", again)
		s.run(t, "scan an unknown product", scan(zinnia+"\r"))
		check(t, "the unknown scan is refused", refused+` && `+cart+` === "Zebra ginger beer=1"`)
		js(t, "forget the message, then charge", again+`document.getElementById("charge").click();`)
		check(t, "the sale can't be charged as well", refused+` && document.getElementById("ticket").dataset.view === "sale"`)
		js(t, "it is refused", `window.answer();`)
		s.wait(t, "it says so", `document.getElementById("parkStatus").textContent.includes("Too many")`)
		js(t, "tap a product", first)
		check(t, "adding works again", cart+` === "Zebra ginger beer=1|`+firstLine+`"`)

		// The scans refused meanwhile are settled before it is parked.
		js(t, "park with refused scans left", `document.getElementById("parkGo").click();`)
		check(t, "they come first", `!document.getElementById("ticket").inert && document.activeElement.id === "missedAgain"`)
		js(t, "dismiss them", `document.getElementById("missedOK").click();`)
		check(t, "the search is empty again", `document.getElementById("prodSearch").value === ""`)
		s.wait(t, "every product is offered again", `document.querySelector('.tile[data-sku="S-1"]')`)
		js(t, "park for real", hold(``))
		js(t, "tap a product", first)
		check(t, "the tap is refused", refused)
		js(t, "it is parked", `window.answer();`)
		s.wait(t, "an empty sale", `!document.querySelector("#cart .line") && !document.getElementById("parkNote").hidden`)
		js(t, "tap for the next customer", first)
		check(t, "adding works again", cart+` === "`+firstLine+`"`)
		var items int
		if err := s.pool.QueryRow(ctx, `SELECT jsonb_array_length(payload->'lines') FROM parked_sales WHERE workspace_id = $1 ORDER BY id DESC LIMIT 1`, s.ws).Scan(&items); err != nil {
			t.Fatal(err)
		}
		if items != 2 {
			t.Errorf("the parked sale has %d lines, want 2", items)
		}
	})

	t.Run("a pack made since the page loaded is added as that pack", func(t *testing.T) {
		fresh(t, 0)
		s.run(t, "scan the bottle", scan(zebra+"\r"))
		s.wait(t, "the bottle", cart+` === "Zebra ginger beer=1"`)
		if _, err := s.pool.Exec(ctx, `WITH k AS (INSERT INTO product_packs (workspace_id, product_id, name, units, price, active)
				VALUES ($1, $2, 'Six-pack', 6, 60, true) RETURNING id)
			INSERT INTO product_codes (workspace_id, product_id, pack_id, kind, code) SELECT $1, $2, k.id, 'barcode', '049000099971' FROM k`, s.ws, s.zebra); err != nil {
			t.Fatal(err)
		}
		s.run(t, "scan the new pack", scan("049000099971\r"))
		s.wait(t, "the pack is its own line", cart+` === "Zebra ginger beer=1|Zebra ginger beer · Six-pack=1" && document.getElementById("sTotal").textContent === "$72.50"`)
	})

	t.Run("a variant's shown name is found", func(t *testing.T) {
		fresh(t, 0)
		s.run(t, "type it", scan("Zinnia seeds · Large\r"))
		s.wait(t, "that variant", cart+` === "Zinnia seeds · Large=1"`)
	})

	t.Run("scans are added in order", func(t *testing.T) {
		fresh(t, slow)
		s.run(t, "scan an unknown and a known product", scan(zinnia+"\r"), scan("S-1\r"))
		s.wait(t, "both, in order", cart+`.split("|").length === 2`)
		check(t, "the order scanned", cart+` === "Zinnia seeds=1|`+firstLine+`"`)
	})

	t.Run("Show more can't cancel a search", func(t *testing.T) {
		fresh(t, 0)
		js(t, "type and tap Show more at once", `const q = document.getElementById("prodSearch"); q.value = "zebra"; q.dispatchEvent(new Event("input"));
			window.wasOff = `+moreOff+`; document.getElementById("tilesMore").click();`)
		check(t, "Show more is off while the search waits", `window.wasOff`)
		s.wait(t, "the search is shown", `document.querySelectorAll(".tile").length === 1 && document.querySelector(".tile").dataset.name === "Zebra ginger beer"`)
		js(t, "clear the search", `document.querySelector(".catalog .search .clear").click();`)
		s.wait(t, "the first page, and Show more is back", `document.querySelectorAll(".tile").length === 100 && !`+moreOff)
		js(t, "show more", `document.getElementById("tilesMore").click();`)
		s.wait(t, "two pages", `document.querySelectorAll(".tile").length === 200`)
	})

	t.Run("a kept sale that can't be opened can be left", func(t *testing.T) {
		fresh(t, 0)
		s.run(t, "scan", scan(zinnia+"\r"))
		s.wait(t, "in the sale", cart+` === "Zinnia seeds=1"`)
		s.down.Store(true)
		s.run(t, "reload offline", chromedp.Reload())
		s.wait(t, "it says so", `!document.getElementById("verifyDraft").hidden`)
		s.run(t, "start over", chromedp.Click("#discardDraft", chromedp.ByQuery))
		s.wait(t, "the form works", `!document.getElementById("orderForm").inert && document.getElementById("restored").hidden`)
		js(t, "sell something", first)
		s.wait(t, "a new sale", cart+` === "`+firstLine+`"`)
		s.down.Store(false)
		s.run(t, "reload", chromedp.Reload())
		s.wait(t, "the new sale is the one kept", cart+` === "`+firstLine+`"`)
	})

	t.Run("a kept sale that was recorded is never offered again", func(t *testing.T) {
		const offered = `!document.getElementById("discardDraft").hidden`
		fresh(t, 0)
		s.run(t, "scan", scan(zinnia+"\r"))
		s.wait(t, "in the sale", cart+` === "Zinnia seeds=1"`)
		before := orders(t)
		s.lostAnswer.Store(true)
		js(t, "charge it", `document.getElementById("charge").click(); document.querySelector("#quick button").click(); document.getElementById("complete").click();`)
		for i := 0; orders(t) != before+1; i++ {
			if i == 50 {
				t.Fatal("the sale was not recorded")
			}
			time.Sleep(100 * time.Millisecond)
		}
		s.lostAnswer.Store(false)
		s.run(t, "the failed page", chromedp.WaitVisible("pre", chromedp.ByQuery))

		// Neither the products nor the check answer: only Check again.
		s.down.Store(true)
		s.noPlaced.Store(true)
		s.run(t, "open the page again", chromedp.Navigate(s.base+"/addorder"))
		s.wait(t, "it can only be checked", `!document.getElementById("verifyDraft").hidden`)
		check(t, "it warns, and doesn't offer Start over", `document.getElementById("restored").innerText.includes("may already have been recorded") && !(`+offered+`) && document.getElementById("orderForm").inert`)

		// The check answers, the products still don't: the receipt.
		s.noPlaced.Store(false)
		s.run(t, "check again", chromedp.Click("#verifyDraft", chromedp.ByQuery))
		s.wait(t, "the receipt is offered", `!document.getElementById("recoveredReceipt").hidden && document.getElementById("restored").innerText.includes("was recorded")`)
		check(t, "no Start over, an empty sale and a form that works", `!(`+offered+`) && !document.querySelector("#cart .line") && !document.getElementById("orderForm").inert
			&& !Object.keys(localStorage).some(k => k.startsWith("aumkeeper.pos.draft"))`)
		if n := orders(t); n != before+1 {
			t.Errorf("%d orders were recorded, want 1", n-before)
		}
	})
}

// A sale's one-time key is used up once: by an order, by parking the sale or
// by starting it over, whichever the server gets to first. So an answer that
// was lost, or a charge that comes in late, never leaves a sale twice.
func TestSaleKeyIsUsedOnce(t *testing.T) {
	ctx := context.Background()
	s := newLargeCatalog(t, ctx, largeCatalogDB(t), "sale_key", 5)
	var product, user int
	if err := s.pool.QueryRow(ctx, `UPDATE products SET stock_quantity = 1000 WHERE id = $1 RETURNING id`, s.zinnia).Scan(&product); err != nil {
		t.Fatal(err)
	}
	if err := s.pool.QueryRow(ctx, `SELECT created_by FROM workspaces WHERE id = $1`, s.ws).Scan(&user); err != nil {
		t.Fatal(err)
	}
	by := domain.User{ID: user}
	parked := &services.ParkedSales{Store: repository.NewParkedSales(repository.New(s.pool)),
		Products: services.NewProductService(repository.NewProductRepository(repository.New(s.pool)))}
	park := func(key string) (services.ParkedSummary, error) {
		return parked.Park(ctx, s.ws, by, "", services.ParkedCart{WalkIn: true, Token: key, Lines: []services.ParkedLine{{ProductID: product, Qty: 1}}})
	}
	charge := func(key string) *httptest.ResponseRecorder {
		return s.owner.do(http.MethodPost, "/addorder", url.Values{"customer": {"walkin"}, "token": {key}, "product": {strconv.Itoa(product)}, "quantity": {"1"},
			"action": {"charge"}, "payMethod": {"card"}, "payAmount": {"20.00"}})
	}
	startOver := func(key string) string {
		t.Helper()
		rec := s.owner.do(http.MethodPost, "/addorder/startover", url.Values{"token": {key}})
		if rec.Code != http.StatusOK {
			t.Fatalf("start over: status %d", rec.Code)
		}
		return rec.Body.String()
	}
	orders := func(key string) (n int) {
		t.Helper()
		if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM orders WHERE workspace_id = $1 AND client_token = $2`, s.ws, key).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	// Parked several times at once: one parked sale, which can't be charged
	// with the same key, and reads as closed.
	ids := make([]int, 6)
	var wg sync.WaitGroup
	for i := range ids {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if sum, err := park("parked"); err == nil {
				ids[i] = sum.ID
			}
		}()
	}
	wg.Wait()
	if ids[0] == 0 || len(slices.Compact(slices.Clone(ids))) != 1 {
		t.Errorf("one key was parked as %v", ids)
	}
	if rec := charge("parked"); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "already parked or started over") || !strings.Contains(rec.Body.String(), `data-key-used="1"`) || orders("parked") != 0 {
		t.Errorf("a parked sale was charged as well: status %d", rec.Code)
	}
	if body := s.owner.page("/addorder/placed?token=parked"); !strings.Contains(body, `"closed":true`) {
		t.Errorf("a parked key reads as %s", body)
	}

	// Resumed twice with one key: the same sale; with another key: refused.
	first, err := parked.Resume(ctx, s.ws, ids[0], by, "till")
	if err != nil {
		t.Fatal(err)
	}
	if again, err := parked.Resume(ctx, s.ws, ids[0], by, "till"); err != nil || len(again.Cart.Lines) != len(first.Cart.Lines) || again.Cart.Token != "" {
		t.Errorf("asking again: %+v, %v", again.Cart, err)
	}
	for _, key := range []string{"other", ""} {
		if _, err := parked.Resume(ctx, s.ws, ids[0], by, key); err == nil {
			t.Errorf("key %q resumed a sale already resumed", key)
		}
	}

	// Started over: a late charge or park is refused, and it is on no list.
	if body := startOver("over"); !strings.Contains(body, `"closed":true`) {
		t.Errorf("start over answered %s", body)
	}
	if charge("over"); orders("over") != 0 {
		t.Error("a sale started over was charged")
	}
	if _, err := park("over"); err == nil {
		t.Error("a sale started over was parked")
	}
	if list, _ := parked.List(ctx, s.ws); len(list) != 0 {
		t.Errorf("parked sales: %v, want none", list)
	}

	// Charged first: starting over or parking says so instead.
	charge("charged")
	if body := startOver("charged"); strings.Contains(body, `"id":0`) || !strings.Contains(body, "ORD-") {
		t.Errorf("starting over a recorded sale answered %s", body)
	}
	if _, err := park("charged"); err == nil {
		t.Error("a recorded sale was parked")
	}
	// Another business using the same keys is not affected.
	var rival int
	if err := s.pool.QueryRow(ctx, `SELECT workspace_id FROM products WHERE id = $1`, s.rival).Scan(&rival); err != nil {
		t.Fatal(err)
	}
	repo := repository.NewOrderRepository(repository.New(s.pool))
	for _, key := range []string{"parked", "over", "charged"} {
		if closed, err := repo.KeyClosed(ctx, rival, key); err != nil || closed {
			t.Errorf("%s is closed for another business too (%v)", key, err)
		}
	}
	if id, err := repo.CloseKey(ctx, rival, 0, "charged"); err != nil || id != 0 {
		t.Errorf("another business was told of order %d (%v)", id, err)
	}

	// At the same moment: whatever starting over answers stays true.
	for i := range 15 {
		key := fmt.Sprintf("race-%d", i)
		wg.Add(1)
		go func() { defer wg.Done(); charge(key) }()
		body := startOver(key)
		wg.Wait()
		if n := orders(key); (n == 1) == strings.Contains(body, `"id":0`) {
			t.Errorf("start over answered %s but %d orders were recorded", body, n)
		}
	}
}

// Answers lost or late, at a till with a small catalog and with a large one.
func TestSaleLostAnswersInBrowser(t *testing.T) {
	for _, c := range []struct {
		name string
		n    int
	}{{"small", 20}, {"large", 400}} {
		t.Run(c.name, func(t *testing.T) { testSaleLostAnswers(t, "e2e_lost_"+c.name, c.n) })
	}
}

func testSaleLostAnswers(t *testing.T, schema string, n int) {
	ctx := context.Background()
	s := newLargeCatalogTill(t, schema, n, chromedp.EmulateViewport(390, 844, chromedp.EmulateMobile))
	const (
		zinnia    = "049000099992"
		cartIs    = cart + ` === "Zinnia seeds=1"`
		cartEmpty = `!document.querySelector("#cart .line")`
		again     = `!document.getElementById("parkAgain").hidden`
		locked    = `document.getElementById("ticket").inert`
		notice    = `document.getElementById("prodError")`
	)
	js := func(what, script string) {
		t.Helper()
		s.run(t, what, chromedp.Evaluate(`(() => { `+script+` })()`, nil))
	}
	check := func(what, expr string) {
		t.Helper()
		var ok bool
		s.run(t, what, chromedp.Evaluate(expr, &ok))
		if !ok {
			t.Errorf("not so: %s", what)
		}
	}
	count := func(sql string) (n int) {
		t.Helper()
		if err := s.pool.QueryRow(ctx, sql, s.ws).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	orders := func() int { t.Helper(); return count(`SELECT count(*) FROM orders WHERE workspace_id = $1`) }
	open := func() int {
		t.Helper()
		return count(`SELECT count(*) FROM parked_sales WHERE workspace_id = $1 AND status = 'parked'`)
	}
	load := func() {
		t.Helper()
		s.run(t, "open the sale page", chromedp.Navigate(s.base+"/addorder"), chromedp.WaitVisible(".tile", chromedp.ByQuery))
	}
	ring := func() {
		t.Helper()
		s.run(t, "scan", scan(zinnia+"\r"))
		s.wait(t, "in the sale", cartIs)
	}
	const tapPark = `document.getElementById("parkSale").click(); document.getElementById("parkGo").click();`
	const tapCharge = `document.getElementById("barCharge").click(); document.querySelector("#quick button").click(); document.getElementById("complete").click();`

	// Parked, but the answer is lost: the sale is locked until it is known.
	load()
	ring()
	s.lostPark.Store(true)
	js("park", tapPark)
	s.wait(t, "it asks to check again", again)
	check("the sale is locked", locked+` && `+cartIs)
	js("charge all the same", `document.getElementById("barCharge").click();`)
	check("it can't be charged", `document.getElementById("ticket").dataset.view === "sale"`)
	s.run(t, "scan meanwhile", scan(zinnia+"\r"))
	check("the refused scan is listed", `!`+notice+`.hidden && `+notice+`.innerText.includes("`+zinnia+`")`)
	s.lostPark.Store(false)
	s.run(t, "check again", chromedp.Click("#parkAgain", chromedp.ByQuery))
	s.wait(t, "it is parked", cartEmpty+` && !`+locked+` && document.querySelectorAll("#parkedList li").length === 1`)
	if n := open(); n != 1 {
		t.Errorf("%d sales are parked, want 1", n)
	}
	// The refused scan is still on show, and one tap adds it.
	s.run(t, "let the toast go", chromedp.Sleep(3500*time.Millisecond))
	check("the refused scan is still listed", `!`+notice+`.hidden && `+notice+`.innerText.includes("`+zinnia+`")`)
	s.run(t, "try again", chromedp.Click("#missedAgain", chromedp.ByQuery))
	s.wait(t, "it is added", cartIs+` && `+notice+`.hidden`)

	// Parked, and the page reloaded instead: the sale is not brought back.
	s.lostPark.Store(true)
	js("park", tapPark)
	s.wait(t, "it asks to check again", again)
	s.lostPark.Store(false)
	load()
	s.wait(t, "it says the sale was parked", cartEmpty+` && !`+locked+` && document.getElementById("parkStatus").textContent.includes("Sale parked")`)
	s.wait(t, "both are listed", `document.querySelectorAll("#parkedList li").length === 2`)

	// Opened, but the answer is lost; the page is closed before it is known.
	s.lostPark.Store(true)
	js("resume", `document.querySelector("#parkedList button").click();`)
	s.wait(t, "it asks to check again", again)
	check("nothing can be added", locked)
	if n := open(); n != 1 {
		t.Errorf("%d sales are still parked, want 1", n)
	}
	load()
	s.wait(t, "it asks again by itself", again)
	s.lostPark.Store(false)
	s.run(t, "check again", chromedp.Click("#parkAgain", chromedp.ByQuery))
	s.wait(t, "the sale is here", cartIs+` && !`+locked+` && document.querySelectorAll("#parkedList li").length === 1`)

	// While a sale is being parked, its note, discount and customer are locked.
	js("hold the answer", `const f = window.fetch; window.fetch = async (u, o) => { if (o && o.method === "POST") { window.fetch = f; await new Promise(r => { window.answer = r; });
		return new Response(JSON.stringify({ message: "Not now." }), { status: 422 }); } return f(u, o); }; `+tapPark)
	check("they are locked", locked+` && ["noteInput", "orderDiscInput", "custNow"].every(id => document.getElementById(id).closest("[inert]"))`)
	js("refused", `window.answer();`)
	s.wait(t, "unlocked again", `!document.getElementById("noteInput").closest("[inert]") && `+cartIs)

	// The charge is still on its way when the sale is started over.
	s.lateCharge.Store(true)
	js("charge", tapCharge)
	late := <-s.late
	s.lateCharge.Store(false)
	s.run(t, "the failed page", chromedp.WaitVisible("pre", chromedp.ByQuery))
	load()
	s.wait(t, "nothing was recorded yet", cartIs+` && !document.getElementById("discardDraft").hidden && !document.getElementById("orderForm").inert`)
	s.run(t, "start over", chromedp.Click("#discardDraft", chromedp.ByQuery))
	s.wait(t, "an empty sale", cartEmpty+` && document.getElementById("restored").hidden`)
	late()
	if n := orders(); n != 0 {
		t.Errorf("the late charge was recorded after starting over")
	}
	ring()
	js("charge it again", tapCharge)
	s.run(t, "the receipt", chromedp.WaitVisible("#print", chromedp.ByQuery))
	if n := orders(); n != 1 {
		t.Errorf("%d orders were recorded, want 1", n)
	}

	// Clear does the same for a kept sale.
	load()
	ring()
	s.lateCharge.Store(true)
	js("charge", tapCharge)
	late = <-s.late
	s.lateCharge.Store(false)
	s.run(t, "the failed page", chromedp.WaitVisible("pre", chromedp.ByQuery))
	load()
	s.wait(t, "the sale is back", cartIs+` && !document.getElementById("orderForm").inert`)
	js("clear", `const c = document.getElementById("clearSale"); c.click(); c.click();`)
	s.wait(t, "an empty sale", cartEmpty)
	s.wait(t, "and a form that works", `!document.getElementById("orderForm").inert`)
	late()
	if n := orders(); n != 1 {
		t.Errorf("the late charge was recorded after Clear")
	}
}

// Parking again with a used-up key is the same request only when the cart is
// the same and the sale still waits; else the cart was not parked (#1413).
func TestParkAgainComparesTheCart(t *testing.T) {
	ctx := context.Background()
	s := newLargeCatalog(t, ctx, largeCatalogDB(t), "park_again", 5)
	repos := repository.New(s.pool)
	parked := &services.ParkedSales{Store: repository.NewParkedSales(repos), Products: services.NewProductService(repository.NewProductRepository(repos))}
	var by domain.User
	if err := s.pool.QueryRow(ctx, `SELECT created_by FROM workspaces WHERE id = $1`, s.ws).Scan(&by.ID); err != nil {
		t.Fatal(err)
	}
	cart := func(key string) services.ParkedCart {
		return services.ParkedCart{WalkIn: true, Level: "retail", Token: key, Note: "blue bag", OrderDisc: "5%",
			Lines: []services.ParkedLine{{ProductID: s.zinnia, Qty: 2, Disc: "1"}}}
	}
	park := func(c services.ParkedCart) (services.ParkedSummary, error) { return parked.Park(ctx, s.ws, by, "", c) }
	first, err := park(cart("a"))
	if err != nil {
		t.Fatal(err)
	}
	same := cart("a")
	same.Note, same.Level = " blue bag ", "" // what the page may send differently
	if again, err := park(same); err != nil || again.ID != first.ID {
		t.Errorf("the same cart: %+v, %v; want sale %d again", again, err, first.ID)
	}
	used := func(what string, c services.ParkedCart, says string) {
		t.Helper()
		_, err := park(c)
		var pe *services.ParkError
		if !errors.As(err, &pe) || !pe.Used || !strings.Contains(pe.Message, says) {
			t.Errorf("%s: %v; want it kept, saying %q", what, err, says)
		}
	}
	for what, change := range map[string]func(*services.ParkedCart){
		"another line": func(c *services.ParkedCart) {
			c.Lines = append(c.Lines, services.ParkedLine{ProductID: s.zebra, Qty: 1})
		},
		"another quantity": func(c *services.ParkedCart) { c.Lines[0].Qty = 3 },
		"a line discount":  func(c *services.ParkedCart) { c.Lines[0].Disc = "2" },
		"a sale discount":  func(c *services.ParkedCart) { c.OrderDisc = "" },
		"another note":     func(c *services.ParkedCart) { c.Note = "red bag" },
		"another customer": func(c *services.ParkedCart) { c.WalkIn, c.CustomerID = false, 7 },
		"another date":     func(c *services.ParkedCart) { c.Date = "2026-01-02" },
	} {
		c := cart("a")
		change(&c)
		used(what, c, "Another version of this sale, with 2 items")
	}
	if _, err := parked.Resume(ctx, s.ws, first.ID, by, "till"); err != nil {
		t.Fatal(err)
	}
	used("resumed", cart("a"), "picked it up")
	second, err := park(cart("b"))
	if err != nil {
		t.Fatal(err)
	}
	if err := parked.Discard(ctx, s.ws, second.ID, by); err != nil {
		t.Fatal(err)
	}
	used("discarded", cart("b"), "discarded it")
	if _, err := park(cart("c")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `UPDATE parked_sales SET expires_at = NOW() WHERE payload->>'token' = 'c'`); err != nil {
		t.Fatal(err)
	}
	used("expired", cart("c"), "expired")

	// Starting over: a real key only, and not without end.
	for _, key := range []string{"", "a b", strings.Repeat("x", 65), "\x00"} {
		if rec := s.owner.do(http.MethodPost, "/addorder/startover", url.Values{"token": {key}}); rec.Code != http.StatusBadRequest {
			t.Errorf("start over with key %q: status %d, want 400", key, rec.Code)
		}
	}
	over := func(c shopClient, key string) int {
		return c.do(http.MethodPost, "/addorder/startover", url.Values{"token": {key}}).Code
	}
	rows := func() (n int) {
		if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM parked_sales WHERE payload ? 'started_over'`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	for i := range 60 {
		if code := over(s.owner, fmt.Sprintf("over-%d", i)); code != http.StatusOK {
			t.Fatalf("start over %d: status %d", i, code)
		}
	}
	if code := over(s.owner, "over-60"); code != http.StatusTooManyRequests || rows() != 60 {
		t.Errorf("start over 61: status %d with %d rows, want 429 and 60", code, rows())
	}
	if code := over(s.owner, "over-1"); code != http.StatusOK {
		t.Errorf("a key already closed: status %d, want 200", code)
	}
	if code := over(s.member, "theirs"); code != http.StatusOK {
		t.Errorf("a colleague is held to the same count: status %d", code)
	}
	if _, err := s.pool.Exec(ctx, `UPDATE parked_sales SET created_at = NOW() - INTERVAL '9 days'`); err != nil {
		t.Fatal(err)
	}
	if code := over(s.owner, "later"); code != http.StatusOK || rows() != 2 {
		t.Errorf("status %d with %d rows kept; want the owner's old ones gone (2 left)", code, rows())
	}
	if n := 0; s.pool.QueryRow(ctx, `SELECT count(*) FROM parked_sales WHERE NOT payload ? 'started_over'`).Scan(&n) != nil || n != 3 {
		t.Errorf("%d real parked sales are kept, want 3", n)
	}
}

// Two tabs, failures that go on, and a deploy half done: nothing in the cart
// is lost, nothing is sold twice, and the till always has a way on (#1413).
func TestSaleKeyConflictsInBrowser(t *testing.T) {
	ctx := context.Background()
	s := newLargeCatalogTill(t, "e2e_sale_key", 20, chromedp.EmulateViewport(390, 844, chromedp.EmulateMobile))
	const (
		zinnia, zebra = "049000099992", "049000099991"
		empty         = `!document.querySelector("#cart .line")`
		locked        = `document.getElementById("ticket").inert`
		one, two      = cart + ` === "Zinnia seeds=1"`, cart + ` === "Zinnia seeds=1|Zebra ginger beer=1"`
		tapPark       = `document.getElementById("parkSale").click(); document.getElementById("parkGo").click();`
		tapCharge     = `document.getElementById("barCharge").click(); document.querySelector("#quick button").click(); document.getElementById("complete").click();`
	)
	shown := func(id string) string {
		return `(() => { const b = document.getElementById("` + id + `"); return !b.closest("[hidden]") && !b.disabled; })()`
	}
	says := func(text string) string {
		return `document.getElementById("parkStatus").textContent.includes("` + text + `")`
	}
	js := func(t *testing.T, what, script string) {
		t.Helper()
		s.run(t, what, chromedp.Evaluate(`(() => { `+script+` })()`, nil))
	}
	tap := func(t *testing.T, id string) {
		t.Helper()
		s.wait(t, id+" can be tapped", shown(id))
		s.run(t, "tap "+id, chromedp.Click("#"+id, chromedp.ByQuery))
	}
	check := func(t *testing.T, what, expr string) {
		t.Helper()
		var ok bool
		s.run(t, what, chromedp.Evaluate(expr, &ok))
		if !ok {
			t.Errorf("not so: %s", what)
		}
	}
	count := func(t *testing.T, sql string) (n int) {
		t.Helper()
		if err := s.pool.QueryRow(ctx, sql, s.ws).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	const ordersSQL = `SELECT count(*) FROM orders WHERE workspace_id = $1`
	const openSQL = `SELECT count(*) FROM parked_sales WHERE workspace_id = $1 AND status = 'parked'`
	load := func(t *testing.T) {
		t.Helper()
		s.run(t, "open the sale page", chromedp.Navigate(s.base+"/addorder"), chromedp.WaitVisible(".tile", chromedp.ByQuery))
	}
	fresh := func(t *testing.T) {
		t.Helper()
		for _, f := range []*atomic.Bool{&s.lostPark, &s.lostStartOver, &s.oldServer, &s.blocked, &s.failPark, &s.noPlaced, &s.lostAnswer} {
			f.Store(false)
		}
		if _, err := s.pool.Exec(ctx, `DELETE FROM parked_sales`); err != nil {
			t.Fatal(err)
		}
		s.run(t, "forget the till", chromedp.Navigate(s.base+"/orders"), chromedp.Evaluate(`localStorage.clear()`, nil))
		load(t)
	}
	ring := func(t *testing.T, code, want string) {
		t.Helper()
		s.run(t, "scan", scan(code+"\r"))
		s.wait(t, "in the sale", want)
	}
	charged := func(t *testing.T, before int) {
		t.Helper()
		s.run(t, "the receipt", chromedp.WaitVisible("#print", chromedp.ByQuery))
		if n := count(t, ordersSQL); n != before+1 {
			t.Errorf("%d orders were recorded, want 1", n-before)
		}
	}
	// otherTab restores the kept sale in a second tab and does something there.
	// done is a condition, or "#id" when it ends on another page.
	otherTab := func(t *testing.T, script, done string) {
		t.Helper()
		tab, cancel := chromedp.NewContext(s.ctx)
		defer cancel()
		ended := chromedp.Poll(done, nil, chromedp.WithPollingInterval(100*time.Millisecond), chromedp.WithPollingTimeout(10*time.Second))
		if strings.HasPrefix(done, "#") {
			ended = chromedp.WaitReady(done, chromedp.ByQuery)
		}
		if err := chromedp.Run(tab, chromedp.Navigate(s.base+"/addorder"),
			chromedp.Poll(one+` && !document.getElementById("orderForm").inert`, nil, chromedp.WithPollingInterval(100*time.Millisecond), chromedp.WithPollingTimeout(10*time.Second)),
			chromedp.Evaluate(`(() => { `+script+` })()`, nil), ended); err != nil {
			t.Fatalf("other tab: %v", err)
		}
		cancel()
		s.run(t, "back to the first tab", page.BringToFront())
	}

	t.Run("another tab parked an earlier version", func(t *testing.T) {
		fresh(t)
		before := count(t, ordersSQL)
		ring(t, zinnia, one)
		otherTab(t, tapPark, empty)
		ring(t, zebra, two)
		js(t, "park", tapPark)
		s.wait(t, "it asks", shown("parkKeep")+` && `+says("Another version of this sale, with 1 item"))
		check(t, "nothing is lost, and nothing can be charged yet", two+` && `+locked)
		load(t)
		s.wait(t, "it asks again after a reload", two+` && `+locked+` && `+shown("parkKeep"))
		tap(t, "parkKeep")
		s.wait(t, "the sale goes on", two+` && !`+locked)
		js(t, "charge", tapCharge)
		charged(t, before)
		if n := count(t, openSQL); n != 1 {
			t.Errorf("%d sales are parked, want the first version", n)
		}
	})

	t.Run("another tab parked it and it was picked up", func(t *testing.T) {
		fresh(t)
		ring(t, zinnia, one)
		otherTab(t, tapPark, empty)
		if _, err := s.pool.Exec(ctx, `UPDATE parked_sales SET status = 'resumed', closed_at = NOW()`); err != nil {
			t.Fatal(err)
		}
		js(t, "park", tapPark)
		s.wait(t, "it asks", one+` && `+says("picked it up"))
		tap(t, "parkClear")
		s.wait(t, "an empty sale", empty+` && !`+locked)
	})

	t.Run("a charge refused because another tab parked the sale", func(t *testing.T) {
		fresh(t)
		before := count(t, ordersSQL)
		ring(t, zinnia, one)
		otherTab(t, tapPark, empty)
		ring(t, zebra, two)
		js(t, "charge", tapCharge)
		s.run(t, "the refusal", chromedp.WaitVisible("#orderForm[data-key-used]", chromedp.ByQuery))
		s.wait(t, "the sale is still here", two+` && `+shown("parkKeep"))
		tap(t, "parkKeep")
		js(t, "charge it", tapCharge)
		charged(t, before)
	})

	t.Run("the sale starts over but the answer is lost", func(t *testing.T) {
		fresh(t)
		before := count(t, ordersSQL)
		ring(t, zinnia, one)
		load(t)
		s.wait(t, "the kept sale", one+` && !document.getElementById("orderForm").inert`)
		s.lostStartOver.Store(true)
		tap(t, "discardDraft")
		s.wait(t, "it says so", `document.getElementById("restored").innerText.includes("couldn’t start over yet") && !document.getElementById("orderForm").inert`)
		js(t, "charge it after all", tapCharge)
		s.run(t, "the refusal", chromedp.WaitVisible("#orderForm[data-key-used]", chromedp.ByQuery))
		s.wait(t, "refused, with the sale still here", one+` && `+says("started over")+` && `+shown("parkKeep"))
		if n := count(t, ordersSQL); n != before {
			t.Error("a sale was recorded with a used-up key")
		}
		tap(t, "parkKeep")
		js(t, "charge it", tapCharge)
		charged(t, before)
	})

	t.Run("the parked list can't take Check again away", func(t *testing.T) {
		fresh(t)
		ring(t, zinnia, one)
		js(t, "park one", tapPark)
		s.wait(t, "listed", empty+` && document.querySelectorAll("#parkedList li").length === 1`)
		ring(t, zebra, cart+` === "Zebra ginger beer=1"`)
		s.lostPark.Store(true)
		js(t, "park another", tapPark)
		s.wait(t, "Check again", shown("parkAgain"))
		js(t, "tap everything in the list", `document.querySelectorAll("#parkedList button").forEach(b => { b.click(); b.click(); });`)
		s.run(t, "let any answer come", chromedp.Sleep(500*time.Millisecond))
		check(t, "Check again is still there", locked+` && `+shown("parkAgain"))
		if n := count(t, openSQL); n != 2 {
			t.Errorf("%d sales are parked, want 2: the list worked while the till was locked", n)
		}
		s.lostPark.Store(false)
		tap(t, "parkAgain")
		s.wait(t, "both parked", empty+` && !`+locked+` && document.querySelectorAll("#parkedList li").length === 2`)

		// Nor can a Discard whose answer comes in once the till is locked.
		ring(t, zinnia, one)
		js(t, "discard one, slowly", `const f = window.fetch; window.fetch = async (u, o) => { if (!String(u).endsWith("/discard")) return f(u, o);
			await new Promise(r => { window.answer = r; }); return f(u, o); };
			const b = document.querySelector("#parkedList .danger"); b.click(); b.click();`)
		s.lostPark.Store(true)
		js(t, "park", tapPark)
		s.wait(t, "Check again", shown("parkAgain"))
		js(t, "the discard answers", `window.answer();`)
		s.run(t, "let it come", chromedp.Sleep(500*time.Millisecond))
		check(t, "Check again is still there", locked+` && `+shown("parkAgain")+` && `+says("couldn’t confirm"))
	})

	t.Run("opening a parked sale keeps failing", func(t *testing.T) {
		fresh(t)
		before := count(t, ordersSQL)
		ring(t, zinnia, one)
		js(t, "park", tapPark)
		s.wait(t, "listed", empty+` && document.querySelectorAll("#parkedList li").length === 1`)
		s.lostPark.Store(true)
		js(t, "resume", `document.querySelector("#parkedList button").click();`)
		s.wait(t, "Check again", shown("parkAgain"))
		load(t)
		tap(t, "parkAgain")
		tap(t, "parkLater")
		s.wait(t, "the till works", `!`+locked)
		ring(t, zebra, cart+` === "Zebra ginger beer=1"`)
		js(t, "charge", tapCharge)
		charged(t, before)
		s.lostPark.Store(false)
		load(t)
		s.wait(t, "the sale put off is listed, and the till is not locked", `document.getElementById("parkedList").textContent.includes("still to be opened") && !`+locked)
		js(t, "open it", `document.querySelector("#parkedList button").click();`)
		s.wait(t, "it is here", one+` && document.getElementById("parkedBar").hidden`)
		js(t, "charge it", tapCharge)
		charged(t, before+1)
	})

	t.Run("an older server during a deploy", func(t *testing.T) {
		fresh(t)
		ring(t, zinnia, one)
		js(t, "park one", tapPark)
		s.wait(t, "listed", empty+` && document.querySelectorAll("#parkedList li").length === 1`)
		s.oldServer.Store(true)
		js(t, "resume", `document.querySelector("#parkedList button").click();`)
		s.wait(t, "it stays parked", says("being updated")+` && !`+locked)
		if n := count(t, openSQL); n != 1 {
			t.Errorf("%d sales are parked, want 1", n)
		}
		ring(t, zebra, cart+` === "Zebra ginger beer=1"`)
		js(t, "park", tapPark)
		s.wait(t, "the sale is still here and works", says("being updated")+` && !`+locked+` && `+cart+` === "Zebra ginger beer=1"`)
		load(t)
		s.wait(t, "the kept sale", `!document.getElementById("discardDraft").hidden`)
		tap(t, "discardDraft")
		s.wait(t, "it is still here", `document.getElementById("restored").innerText.includes("being updated") && `+cart+` === "Zebra ginger beer=1"`)
	})

	t.Run("a scan nothing matched stops the payment, also after a reload", func(t *testing.T) {
		fresh(t)
		before := count(t, ordersSQL)
		ring(t, zinnia, one)
		s.run(t, "scan an unknown code", scan("5555555\r"))
		load(t)
		s.wait(t, "the kept sale", one+` && !document.getElementById("orderForm").inert && `+shown("missedOK"))
		js(t, "try to pay", `document.getElementById("barCharge").click();`)
		check(t, "not yet", `document.getElementById("ticket").dataset.view === "sale" && document.activeElement.id === "missedAgain" && !document.body.classList.contains("sheet")`)
		tap(t, "missedOK")
		js(t, "pay", tapCharge)
		charged(t, before)
	})

	t.Run("a sale is not parked with a scan or a payment left behind", func(t *testing.T) {
		fresh(t)
		ring(t, zinnia, one)
		s.run(t, "scan an unknown code", scan("5555555\r"))
		s.wait(t, "not added", shown("missedOK"))
		js(t, "park", tapPark)
		s.run(t, "let an answer come", chromedp.Sleep(400*time.Millisecond))
		check(t, "the scan comes first", one+` && !`+locked+` && document.activeElement.id === "missedAgain" && document.getElementById("prodError").innerText.includes("5555555")`)
		js(t, "save for later", `document.getElementById("saveLater").click();`)
		check(t, "nor saved for later", one+` && document.activeElement.id === "missedAgain" && document.getElementById("custPick").hidden`)
		tap(t, "missedOK")

		js(t, "enter a payment, then park", `document.getElementById("barCharge").click(); document.querySelector("#quick button").click(); document.getElementById("backToSale").click(); `+tapPark)
		s.run(t, "let an answer come", chromedp.Sleep(400*time.Millisecond))
		check(t, "the payment comes first", one+` && !`+locked+` && document.getElementById("toast").textContent.includes("Remove the added payments") && !!document.querySelector("#tenders .tline")`)
		if n := count(t, openSQL); n != 0 {
			t.Fatalf("%d sales were parked", n)
		}
		js(t, "remove it, then park", `document.querySelector("#tenders .tline button").click(); `+tapPark)
		s.wait(t, "parked", empty+` && `+says("Sale parked"))
	})

	t.Run("no answer to Park is not called a no", func(t *testing.T) {
		fresh(t)
		ring(t, zinnia, one)
		s.failPark.Store(true)
		js(t, "park", tapPark)
		s.wait(t, "the sale goes on here", one+` && !`+locked+` && `+says("has not been parked so far"))
		check(t, "it doesn't say it never will be", `!`+says("was not parked"))
	})

	t.Run("another tab charged the sale before items were added", func(t *testing.T) {
		fresh(t)
		before := count(t, ordersSQL)
		ring(t, zinnia, one)
		otherTab(t, `document.getElementById("barCharge").click(); document.querySelector("#quick button").click();
			setTimeout(() => document.getElementById("complete").click(), 50);`, "#print")
		ring(t, zebra, two)
		js(t, "charge", tapCharge)
		charged(t, before)
		check(t, "it warns, with the recorded total", `(() => { const w = document.getElementById("not-recorded"); return !!w && w.getAttribute("role") === "alert" && w.innerText.includes("was not recorded")
			&& w.innerText.includes("Cash, $20.00") && w.innerText.includes("Check the amount you took") && document.activeElement === w && !document.body.innerText.includes("nothing was charged again"); })()`)
		s.run(t, "Enter, as a scanner sends", chromedp.KeyEvent("\r"), chromedp.Sleep(300*time.Millisecond))
		check(t, "it doesn't skip the warning", `location.pathname.endsWith("/receipt")`)
	})

	t.Run("saving is turned away", func(t *testing.T) {
		fresh(t)
		ring(t, zinnia, one)
		js(t, "park one", tapPark)
		s.wait(t, "listed", empty+` && document.querySelectorAll("#parkedList li").length === 1`)
		s.blocked.Store(true)
		js(t, "resume", `document.querySelector("#parkedList button").click();`)
		s.wait(t, "it stays parked, and says why", says("your plan may have ended")+` && !`+locked)
		ring(t, zebra, cart+` === "Zebra ginger beer=1"`)
		js(t, "park", tapPark)
		s.wait(t, "the sale is still here", says("your plan may have ended")+` && !`+locked+` && `+cart+` === "Zebra ginger beer=1"`)
		load(t)
		s.wait(t, "the kept sale", `!document.getElementById("discardDraft").hidden`)
		tap(t, "discardDraft")
		s.wait(t, "start over says why", `document.getElementById("restored").innerText.includes("your plan may have ended") && `+cart+` === "Zebra ginger beer=1"`)
	})

	// A lapsed business is on Free, which keeps selling (#730).
	t.Run("a business whose plan ended", func(t *testing.T) {
		fresh(t)
		before := count(t, ordersSQL)
		if _, err := s.pool.Exec(ctx, `UPDATE subscriptions SET status = 'canceled', trial_ends_at = NOW() - INTERVAL '90 days' WHERE workspace_id = $1`, s.ws); err != nil {
			t.Fatal(err)
		}
		ring(t, zinnia, one)
		js(t, "park", tapPark)
		s.wait(t, "listed", empty+` && document.querySelectorAll("#parkedList li").length === 1`)
		js(t, "resume", `document.querySelector("#parkedList button").click();`)
		s.wait(t, "back", one+` && !`+locked)
		load(t)
		s.wait(t, "the kept sale", `!document.getElementById("discardDraft").hidden`)
		tap(t, "discardDraft")
		s.wait(t, "started over", empty+` && document.getElementById("restored").hidden`)
		ring(t, zinnia, one)
		js(t, "charge", tapCharge)
		charged(t, before)
	})
}

// A sale sent again shows the receipt of the first, and warns when, and only
// when, it was not the same: each warning says what is recorded and what to do
// about that difference (the second review of #1413).
func TestReceiptWarnsOfWhatDiffers(t *testing.T) {
	ctx := context.Background()
	s := newLargeCatalog(t, ctx, largeCatalogDB(t), "receipt_warns", 5)
	type pay struct{ method, amount string }
	type sent struct {
		action   string
		items    map[int]string // quantity by product
		pays     []pay
		tendered string
	}
	send := func(c shopClient, key string, v sent) string {
		t.Helper()
		form := url.Values{"customer": {"walkin"}, "token": {key}, "action": {v.action}, "tendered": {v.tendered}}
		for id, qty := range v.items {
			form.Add("product", strconv.Itoa(id))
			form.Add("quantity", qty)
		}
		for _, p := range v.pays {
			form.Add("payMethod", p.method)
			form.Add("payAmount", p.amount)
		}
		rec := c.do(http.MethodPost, "/addorder", form)
		if rec.Code != http.StatusSeeOther {
			t.Fatalf("%s: status %d", key, rec.Code)
		}
		return rec.Header().Get("Location")
	}
	text := func(html string) string { // the warning, as read
		_, after, ok := strings.Cut(html, `id="not-recorded"`)
		if !ok {
			return ""
		}
		_, after, _ = strings.Cut(after, ">")
		after, _, _ = strings.Cut(after, "</div>")
		return strings.Join(strings.Fields(regexp.MustCompile(`<[^>]*>`).ReplaceAllString(after, " ")), " ")
	}
	one, two := map[int]string{s.zinnia: "1"}, map[int]string{s.zinnia: "1", s.zebra: "1"} // $20.00 and $32.50
	other := map[int]string{s.zebra: "1"}
	cash, card, split := []pay{{"cash", "20.00"}}, []pay{{"card", "20.00"}}, []pay{{"cash", "5.00"}, {"card", "15.00"}}
	const ringUp, refund = "Ring up what is missing", "refund what they are not taking below with “Put returned items back in stock” ticked"
	for i, c := range []struct {
		name          string
		first, second sent
		says, not     []string // says empty: no warning
	}{
		{"double tap", sent{"charge", one, cash, ""}, sent{"charge", one, cash, ""}, nil, nil},
		{"double tap, change given", sent{"charge", one, cash, "50.00"}, sent{"charge", one, cash, "50.00"}, nil, nil},
		{"other cash handed over, same sale", sent{"charge", one, cash, "50.00"}, sent{"charge", one, cash, "20.00"}, nil, nil},
		{"split in another order", sent{"charge", one, split, ""}, sent{"charge", one, []pay{split[1], split[0]}, ""}, nil, nil},
		{"one method in two parts", sent{"charge", one, card, ""}, sent{"charge", one, []pay{{"card", "12.00"}, {"card", "8.00"}}, ""}, nil, nil},
		{"saved twice", sent{"save", one, nil, ""}, sent{"save", one, nil, ""}, nil, nil},
		{"saved, then charged", sent{"save", one, nil, ""}, sent{"charge", one, cash, ""},
			[]string{"Already on ORD-", "not paid", "Don’t ring it up again", "$0.00 of $20.00", "create its invoice and record the balance"}, []string{ringUp, refund}},
		{"another method", sent{"charge", one, card, ""}, sent{"charge", one, cash, ""},
			[]string{"paid differently", "Recorded as Card, $20.00", "paid twice", "void it below, then ring it up again"}, []string{ringUp, "invoice"}},
		{"another split", sent{"charge", one, split, ""}, sent{"charge", one, card, ""},
			[]string{"Recorded as Cash, $5.00 and Card, $15.00", "paid twice"}, []string{ringUp}},
		{"items added", sent{"charge", one, card, ""}, sent{"charge", two, []pay{{"card", "32.50"}}, ""},
			[]string{"was not recorded", ringUp, "Recorded as Card, $20.00", "Check the amount you took"}, []string{refund}},
		{"items left out", sent{"charge", two, []pay{{"card", "32.50"}}, ""}, sent{"charge", one, card, ""},
			[]string{"has more on it than you just rang up", "Recorded as Card, $32.50", refund}, []string{ringUp}},
		{"other items", sent{"charge", one, card, ""}, sent{"charge", other, []pay{{"card", "12.50"}}, ""},
			[]string{"is not the same", ringUp, refund}, nil},
		{"saved, then charged with more", sent{"save", one, nil, ""}, sent{"charge", two, []pay{{"card", "32.50"}}, ""},
			[]string{ringUp, "$0.00 of $20.00", "record the balance"}, []string{refund, "Don’t"}},
	} {
		key := fmt.Sprintf("warn-%d", i)
		send(s.owner, key, c.first)
		to := send(s.owner, key, c.second)
		for _, when := range []string{"at once", "after a refresh"} {
			got := text(s.owner.page(to))
			if (got == "") != (c.says == nil) {
				t.Errorf("%s, %s: warned %q", c.name, when, got)
			}
			for _, w := range c.says {
				if !strings.Contains(got, w) {
					t.Errorf("%s, %s: %q is missing from %q", c.name, when, w, got)
				}
			}
			for _, w := range c.not {
				if strings.Contains(got, w) {
					t.Errorf("%s, %s: %q should not be in %q", c.name, when, w, got)
				}
			}
		}
	}

	// The way to settle it is one that the person can take, and the warning
	// goes once it is settled.
	unpaid := send(s.owner, "settle", sent{"save", one, nil, ""})
	id := regexp.MustCompile(`id=(\d+)`).FindStringSubmatch(unpaid)[1]
	to := send(s.member, "settle", sent{"charge", one, cash, ""})
	if body := s.owner.page(to); !strings.Contains(body, `href="/orders?id=`+id+`"`) {
		t.Error("no link to the order that needs an invoice")
	}
	if rec := s.owner.do(http.MethodPost, "/invoices", url.Values{"order": {id}}); rec.Code != http.StatusSeeOther {
		t.Fatalf("invoice: status %d", rec.Code)
	}
	invoice := regexp.MustCompile(`href="(/invoices\?id=(\d+))"`).FindStringSubmatch(s.owner.page(to))
	if invoice == nil {
		t.Fatal("no link to the invoice")
	}
	pays := func(amount, key string) {
		t.Helper()
		if rec := s.owner.do(http.MethodPost, "/invoices/"+invoice[2]+"/payments", url.Values{"amount": {amount}, "method": {"cash"}, "requestKey": {key}}); !strings.Contains(rec.Header().Get("Location"), "done=payment") {
			t.Fatalf("payment: %d %s", rec.Code, rec.Header().Get("Location"))
		}
	}
	pays("5.00", "settle-payment-1")
	if got := text(s.owner.page(to)); !strings.Contains(got, "not fully paid") || !strings.Contains(got, "$5.00 of $20.00") {
		t.Errorf("partly paid: %q", got)
	}
	pays("15.00", "settle-payment-2")
	if got := text(s.owner.page(to)); got != "" {
		t.Errorf("paid, and still warned %q", got)
	}

	// A cancelled order doesn't hold the items any more.
	gone := send(s.owner, "gone", sent{"save", one, nil, ""})
	id = regexp.MustCompile(`id=(\d+)`).FindStringSubmatch(gone)[1]
	s.owner.do(http.MethodPost, "/orders/"+id+"/status", url.Values{"status": {"cancelled"}})
	if got := text(s.owner.page(send(s.owner, "gone", sent{"charge", one, cash, ""}))); !strings.Contains(got, "was cancelled") || !strings.Contains(got, "as a new sale") {
		t.Errorf("cancelled: %q", got)
	}
}
