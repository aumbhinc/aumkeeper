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
// a case line yet, so the repository does, and the forms are shown to refuse one.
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

	// What to correct is said in the line's own unit.
	for line, want := range map[int]string{0: "Enter the cases that arrived", 1: "Enter the units that arrived"} {
		rec := owner.do(http.MethodPost, path, url.Values{"action": {"receive"}, "token": {strings.Repeat("d4", 16)}, fmt.Sprintf("recv-%d", o.Lines[line].ID): {"some"}})
		if rec.Code != http.StatusBadRequest {
			t.Errorf("a count that is no number: %d", rec.Code)
		}
		has("a count that is no number", rec.Body.String(), want)
	}
	rec := owner.do(http.MethodPost, path, url.Values{"action": {"receive"}, "token": {strings.Repeat("d4", 16)}})
	has("nothing arrived", rec.Body.String(), "Enter how many units or cases arrived for at least one line.")
	receipt := count(`SELECT id FROM stock_receipts WHERE product_id = $1`, soda)
	has("the product page", owner.page(fmt.Sprintf("/products/%d?msg=received&receipt=%d", soda, receipt)), "(1 × Case of 12)")

	// Step 2's forms and script, sent to this release while it is being
	// replaced, are refused whole: nothing is recorded and nothing filled in.
	// Step 2 replaces this with reading the field.
	forms := map[string]url.Values{"/purchasing/orders": {"product": {itoa(soda), itoa(gum)}}, "/purchasing/orders reorder": {"action": {"reorder"}, "pick": {itoa(soda)}}}
	for _, action := range []string{"open", "rows", "edit", "check", "confirm"} {
		forms["/purchasing/buy "+action] = url.Values{"action": {action}, "product": {itoa(soda), itoa(gum)}, "total": {"53.00"}, "pay": {"owed"}, "supplierName": {"Corner Wholesale"}}
	}
	records := func() string {
		return fmt.Sprint(count(`SELECT count(*) FROM purchase_orders`), count(`SELECT count(*) FROM purchase_order_lines`), count(`SELECT count(*) FROM stock_receipts`), count(`SELECT count(*) FROM purchase_order_bills`))
	}
	was := records()
	for where, form := range forms {
		to, _, _ := strings.Cut(where, " ")
		for name, sizes := range map[string][]string{"caseUnits": {"", "12"}, "caseUnits[0]": {"12"}, "caseUnits-1": {" 6 "}, "caseUnits-0": {"0"}} {
			form["token"], form["supplier"], form["units"], form["cost"] = []string{strings.Repeat("e5", 16)}, []string{fmt.Sprint(s.ID)}, []string{"3", "2"}, []string{"1.00", "25.00"}
			form[name] = sizes
			rec := owner.do(http.MethodPost, to, form)
			if body := rec.Body.String(); rec.Code != http.StatusServiceUnavailable || !strings.Contains(body, "AumKeeper is being updated. Wait a minute, then send this again. Nothing was recorded.") ||
				strings.Contains(body, `value="25.00"`) {
				t.Errorf("%s with %s: %d\n%s", where, name, rec.Code, snippet(body))
			}
			delete(form, name)
		}
	}
	if got := records(); got != was {
		t.Errorf("refused forms recorded %s, was %s", got, was)
	}
	// Blank and 1 are single units, as a form without the field is.
	for i, sizes := range [][]string{{""}, {"1"}} {
		form := url.Values{"token": {fmt.Sprintf("%032d", i)}, "supplier": {fmt.Sprint(s.ID)}, "product": {itoa(gum)}, "units": {"2"}, "cost": {"1.50"}, "caseUnits": sizes}
		if rec := owner.do(http.MethodPost, "/purchasing/orders", form); rec.Code != http.StatusSeeOther {
			t.Errorf("an order with caseUnits %q: %d", sizes, rec.Code)
		}
		form["action"], form["total"], form["pay"] = []string{"confirm"}, []string{"3.00"}, []string{"owed"}
		if rec := owner.do(http.MethodPost, "/purchasing/buy", form); rec.Code != http.StatusSeeOther {
			t.Errorf("a purchase with caseUnits %q: %d", sizes, rec.Code)
		}
	}
	if n, lines := count(`SELECT count(*) FROM purchase_order_lines WHERE pack_units > 1`), count(`SELECT count(*) FROM purchase_order_lines`); n != 1 || lines != 6 {
		t.Errorf("%d of %d lines count cases, want only the one the test made of 6", n, lines)
	}
}
