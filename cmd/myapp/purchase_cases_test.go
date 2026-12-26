package main

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"aumkeeper/api/handlers"
	"aumkeeper/db"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
)

// TestCaseLinesOnThePages opens and receives an order with a line of cases
// and a line of single units (#1743) through the real routes. No form makes
// a case line yet, so the repository does, and the forms are shown not to.
func TestCaseLinesOnThePages(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_cases")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	repos := repository.New(pool)
	accounts := repository.NewAccountRepository(repos)
	a, b := newAccount(t, ctx, pool, "cases-a@example.test"), newAccount(t, ctx, pool, "cases-b@example.test")
	ws := a.Workspace.ID
	app := secureHandler(buildRoutes(render.NewRenderer(loadTemplates(t), false), pool), false)
	signIn := func(u domain.User, n string) *browser {
		t.Helper()
		tok := strings.Repeat("c", 42) + n
		if err := accounts.CreateSession(ctx, u.ID, scheduleTokenHash(tok), time.Now().Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
		return &browser{t: t, app: app, cookies: map[string]string{handlers.SessionCookie: tok}}
	}
	owner, other := signIn(a.User, "A"), signIn(b.User, "B")
	count := func(sql string, args ...any) (n int) {
		t.Helper()
		if err := pool.QueryRow(ctx, sql, args...).Scan(&n); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
		return n
	}
	add := func(sku, name string) int {
		t.Helper()
		p, err := repository.NewProductRepository(repos).Create(ctx, domain.Product{WorkspaceID: ws, SKU: sku, Name: name, Unit: "each", Price: 5, Status: domain.ProductStatusActive}, a.User)
		if err != nil {
			t.Fatal(err)
		}
		return p.ID
	}
	soda, gum := add("SODA", "Ginger soda"), add("GUM", "Mint gum")
	s, err := repository.CreateSupplier(ctx, pool, ws, repository.SupplierInput{Name: "Corner Wholesale"}, a.User)
	if err != nil {
		t.Fatal(err)
	}
	o, err := repository.CreatePurchaseOrder(ctx, pool, ws, repository.PurchaseOrderInput{SupplierID: s.ID, Key: "cases-pages-order", Lines: []repository.POLineInput{
		{ProductID: soda, Units: 2, UnitCostCents: 2500, PackUnits: 12}, {ProductID: gum, Units: 10, UnitCostCents: 150}}}, a.User)
	if err != nil {
		t.Fatal(err)
	}
	if o, err = repository.ApprovePurchaseOrder(ctx, pool, ws, o.ID, a.User); err != nil {
		t.Fatal(err)
	}
	path := fmt.Sprintf("/purchasing/orders/%d", o.ID)
	has := func(when, body string, wants ...string) {
		t.Helper()
		for _, want := range wants {
			if !strings.Contains(body, want) {
				t.Errorf("%s: the page lacks %q:\n%s", when, want, snippet(body))
			}
		}
	}
	body := owner.page(path)
	has("ordered", body, "$65.00 at the agreed costs",
		"SODA · 2 cases of 12 (24 units) at $25.00 a case</small>", "<span>Ordered</span>2 cases</div>", "<span>Received</span>0 cases</div>", "<span>Still expected</span>2 cases</div>",
		`Cases arrived now <input type="number" inputmode="numeric" min="0" max="2"`, `aria-label="Cases of Ginger soda that arrived"`)
	// The line of single units reads as it did before there were cases.
	single := fmt.Sprintf(`<div class="pu-name">Mint gum<small>GUM · $1.50 each</small></div>
        <div class="pu-nums">
          <div><span>Ordered</span>10</div>
          <div><span>Received</span>0</div>
          <div><span>Cancelled</span>0</div>
          <div><span>Still expected</span>10</div>
        </div>
        
        <label class="pu-recv">Arrived now <input type="number" inputmode="numeric" min="0" max="10" name="recv-%d" value="" aria-label="Units of Mint gum that arrived"></label>`, o.Lines[1].ID)
	has("ordered", body, single)
	has("the overview", owner.page("/purchasing"), "34 still expected")
	has("the supplier's page", owner.page(fmt.Sprintf("/purchasing/suppliers/%d", s.ID)), "34 still expected")

	// Another business can't open the order or receive its line.
	first := url.Values{"action": {"receive"}, "token": {strings.Repeat("a1", 16)}, fmt.Sprintf("recv-%d", o.Lines[0].ID): {"1"}}
	if rec := other.do(http.MethodGet, path, nil); rec.Code != http.StatusNotFound {
		t.Errorf("another business opened the order: %d", rec.Code)
	}
	if rec := other.do(http.MethodPost, path, first); rec.Code != http.StatusNotFound {
		t.Errorf("another business received the line: %d", rec.Code)
	}
	if n := count(`SELECT count(*) FROM stock_receipts`); n != 0 {
		t.Fatalf("%d receipts after a refused delivery", n)
	}

	stock := func() int { return count(`SELECT stock_quantity FROM products WHERE id = $1`, soda) }
	for _, done := range []string{"received", "receivedDup"} { // the same form twice
		if rec := owner.do(http.MethodPost, path, first); rec.Code != http.StatusSeeOther || !strings.HasSuffix(rec.Header().Get("Location"), "done="+done) {
			t.Fatalf("receive one case: %d %q", rec.Code, rec.Header().Get("Location"))
		}
		if stock() != 12 {
			t.Errorf("%s: %d in stock after one case of 12", done, stock())
		}
	}
	has("one case received", owner.page(path), "<span>Received</span>1 case</div>", "<span>Still expected</span>1 case</div>", "<span>Received</span>$25.00</div>")
	over := url.Values{"action": {"receive"}, "token": {strings.Repeat("b2", 16)}, fmt.Sprintf("recv-%d", o.Lines[0].ID): {"2"}}
	if rec := owner.do(http.MethodPost, path, over); rec.Code != http.StatusConflict || stock() != 12 {
		t.Errorf("two cases with one expected: %d, %d in stock", rec.Code, stock())
	}
	bill := url.Values{"action": {"bill"}, "token": {strings.Repeat("c3", 16)}, "amount": {"25.00"}, "invoice": {"INV-1"}}
	if rec := owner.do(http.MethodPost, path, bill); rec.Code != http.StatusSeeOther {
		t.Errorf("a $25.00 bill for the case: %d\n%s", rec.Code, snippet(rec.Body.String()))
	}

	// No form takes a case size in this step, whatever is sent with it.
	sneak := func(form url.Values) url.Values {
		for _, name := range []string{"pack", "packs", "packUnits", "pack_units", "case", "caseSize", "caseUnits", "perCase"} {
			form[name] = []string{"12"}
		}
		return form
	}
	if rec := owner.do(http.MethodPost, "/purchasing/orders", sneak(url.Values{"token": {strings.Repeat("d4", 16)}, "supplier": {fmt.Sprint(s.ID)},
		"product": {itoa(soda)}, "units": {"2"}, "cost": {"25.00"}})); rec.Code != http.StatusSeeOther {
		t.Fatalf("new order: %d", rec.Code)
	}
	if rec := owner.do(http.MethodPost, "/purchasing/buy", sneak(url.Values{"action": {"confirm"}, "token": {strings.Repeat("e5", 16)}, "supplier": {fmt.Sprint(s.ID)},
		"product": {itoa(soda)}, "units": {"2"}, "cost": {"25.00"}, "total": {"50.00"}, "pay": {"owed"}})); rec.Code != http.StatusSeeOther {
		t.Fatalf("purchase: %d\n%s", rec.Code, snippet(rec.Body.String()))
	}
	if n, lines := count(`SELECT count(*) FROM purchase_order_lines WHERE pack_units > 1`), count(`SELECT count(*) FROM purchase_order_lines`); n != 1 || lines != 4 {
		t.Errorf("%d of %d lines count cases, want only the one the test made of 4", n, lines)
	}
}
