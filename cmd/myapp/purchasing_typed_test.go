package main

import (
	"context"
	"fmt"
	"html"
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

// A refused order comes back with everything typed (#1758), and a purchase
// from a supplier that looks like a current one says so first (#1751).
func TestPurchasingKeepsWhatWasTyped(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_purchasing_typed")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	repos := repository.New(pool)
	a := newAccount(t, ctx, pool, "typed@example.test")
	ws := a.Workspace.ID
	token := strings.Repeat("t", 43)
	if err := repository.NewAccountRepository(repos).CreateSession(ctx, a.User.ID, scheduleTokenHash(token), time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	owner := &browser{t: t, app: secureHandler(buildRoutes(render.NewRenderer(loadTemplates(t), false), pool), false), cookies: map[string]string{handlers.SessionCookie: token}}
	add := func(sku string) int {
		t.Helper()
		p, err := repository.NewProductRepository(repos).Create(ctx, domain.Product{WorkspaceID: ws, SKU: sku, Name: sku, Unit: "each", Price: 5, Cost: 2, StockQuantity: 3, Status: domain.ProductStatusActive}, a.User)
		if err != nil {
			t.Fatal(err)
		}
		return p.ID
	}
	cola, chips := add("COLA"), add("CHIPS")
	for _, name := range []string{"First Foods", "Acme Wholesale"} {
		if _, err := repository.CreateSupplier(ctx, pool, ws, repository.SupplierInput{Name: name}, a.User); err != nil {
			t.Fatal(err)
		}
	}
	var acme int64
	if err := pool.QueryRow(ctx, `SELECT id FROM suppliers WHERE workspace_id = $1 AND name = 'Acme Wholesale'`, ws).Scan(&acme); err != nil {
		t.Fatal(err)
	}

	key := formTokenRE.FindStringSubmatch(owner.page("/purchasing"))[1]
	order := url.Values{"token": {key}, "supplier": {fmt.Sprint(acme)}, "note": {"Leave at the \"back\" door"},
		"product": {fmt.Sprint(cola), "", fmt.Sprint(chips), "", "", fmt.Sprint(cola)}, "units": {"4", "", "two", "", "", ""}, "caseUnits": {"24", "", "", "", "", ""}, "cost": {"31.50", "", "1.25", "", "", ""}}
	rec := owner.do(http.MethodPost, "/purchasing/orders", order)
	page := rec.Body.String() // as sent, so that an unescaped value fails
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("an order with words for a quantity: %d", rec.Code)
	}
	for _, s := range []string{
		fmt.Sprintf(`value="%d" selected>Acme Wholesale<`, acme), fmt.Sprintf(`<option value="%d" selected>COLA (COLA)`, cola), fmt.Sprintf(`<option value="%d" selected>CHIPS (CHIPS)`, chips),
		`name="units" value="4"`, `name="units" value="two"`, `name="caseUnits" value="24"`, `name="cost" value="31.50"`, `name="cost" value="1.25"`,
		`value="Leave at the &#34;back&#34; door"`, `name="token" value="` + key + `"`, "Choose a supplier",
	} {
		if !strings.Contains(page, s) {
			t.Errorf("the refused order lost %q", s)
		}
	}
	if n := strings.Count(page, `name="units"`); n != 6 {
		t.Errorf("%d lines came back, want the 6 sent", n)
	}
	var saved int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM purchase_orders WHERE workspace_id = $1`, ws).Scan(&saved); err != nil || saved != 0 {
		t.Errorf("the refused order saved %d orders (%v)", saved, err)
	}
	if !strings.Contains(page, `id="pu-order-error" tabindex="-1" autofocus>For each product, enter whole units`) {
		t.Error("the message isn't at the form")
	}
	// Markup typed anywhere in the form comes back as text.
	const typed, escaped = `"><script>x`, `&#34;&gt;&lt;script&gt;x`
	rec = owner.do(http.MethodPost, "/purchasing/orders", url.Values{"token": {key}, "supplier": {typed}, "note": {typed}, "product": {typed}, "units": {typed}, "caseUnits": {typed}, "cost": {typed}})
	body := rec.Body.String()
	if rec.Code != http.StatusBadRequest || strings.Contains(body, typed) || strings.Contains(body, `" selected>`) {
		t.Errorf("markup in an order: %d, shown unescaped or chosen in a list", rec.Code)
	}
	for _, name := range []string{"note", "units", "caseUnits", "cost"} {
		if !strings.Contains(body, fmt.Sprintf(`name="%s" value="%s"`, name, escaped)) {
			t.Errorf("markup typed as %s isn't kept and escaped", name)
		}
	}
	// A key the books refuse is replaced: the form works sent as it came back.
	const bad = "key with spaces 123"
	rec = owner.do(http.MethodPost, "/purchasing/orders", url.Values{"token": {bad}, "supplier": {fmt.Sprint(acme)}, "product": {fmt.Sprint(chips)}, "units": {"3"}, "caseUnits": {""}, "cost": {"1.25"}})
	body = rec.Body.String()
	expired := formTokenRE.FindAllStringSubmatch(body, -1)
	if rec.Code != http.StatusBadRequest || !strings.Contains(body, "This form expired, so the order was not saved. It is still on the form") || strings.Contains(body, bad) || len(expired) == 0 {
		t.Fatalf("a key the books refuse: %d, kept: %v", rec.Code, strings.Contains(body, bad))
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM purchase_orders WHERE workspace_id = $1`, ws).Scan(&saved); err != nil || saved != 0 {
		t.Errorf("refused orders saved %d orders (%v)", saved, err)
	}
	again := url.Values{"token": {expired[0][1]}, "supplier": {fmt.Sprint(acme)}, "product": {fmt.Sprint(chips)}, "units": {"3"}, "caseUnits": {""}, "cost": {"1.25"}}
	for range 2 {
		if rec := owner.do(http.MethodPost, "/purchasing/orders", again); rec.Code != http.StatusSeeOther {
			t.Errorf("sent again with its new key: %d", rec.Code)
		}
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM purchase_orders WHERE workspace_id = $1`, ws).Scan(&saved); err != nil || saved != 1 {
		t.Errorf("the form sent again twice saved %d orders (%v), want 1", saved, err)
	}
	// Corrected and sent again with the same key, it is saved once.
	order["product"], order["units"] = []string{fmt.Sprint(cola), fmt.Sprint(chips)}, []string{"4", "2"}
	order["caseUnits"], order["cost"] = []string{"24", ""}, []string{"31.50", "1.25"}
	first := owner.do(http.MethodPost, "/purchasing/orders", order)
	second := owner.do(http.MethodPost, "/purchasing/orders", order)
	if first.Code != http.StatusSeeOther || second.Header().Get("Location") != first.Header().Get("Location") {
		t.Errorf("corrected: %d %q, then %q", first.Code, first.Header().Get("Location"), second.Header().Get("Location"))
	}
	if page := owner.page("/purchasing"); strings.Contains(page, `value="31.50"`) || strings.Contains(page, "Choose a supplier") {
		t.Error("a new form still has the last order in it")
	}

	// "Acme Wholesale, Inc." is probably Acme Wholesale. "Night Owl" isn't.
	buy := func(name string) string {
		t.Helper()
		rec := owner.do(http.MethodPost, handlers.PurchaseBuyPath, url.Values{"token": {formTokenRE.FindStringSubmatch(owner.page(handlers.PurchaseBuyPath))[1]}, "action": {"check"},
			"supplierName": {name}, "item": {"COLA"}, "units": {"1"}, "cost": {"2.00"}, "invoice": {"A-1"}, "total": {"2.00"}, "pay": {"owed"}})
		if rec.Code != http.StatusOK {
			t.Fatalf("check a purchase from %s: %d", name, rec.Code)
		}
		return html.UnescapeString(rec.Body.String())
	}
	if page := buy("Acme Wholesale, Inc."); !strings.Contains(page, fmt.Sprintf(`You already have <a href="/purchasing/suppliers/%d">Acme Wholesale</a>`, acme)) || !strings.Contains(page, "(new supplier, added when you confirm)") {
		t.Error("a near-identical supplier isn't pointed out")
	}
	for _, name := range []string{"Night Owl", "acme wholesale"} {
		if strings.Contains(buy(name), "You already have") {
			t.Errorf("%s is pointed out as a duplicate", name)
		}
	}

	// Supplier names are shown as text, never as markup.
	const markup = `"><script>x`
	if _, err := repository.CreateSupplier(ctx, pool, ws, repository.SupplierInput{Name: markup}, a.User); err != nil {
		t.Fatal(err)
	}
	rec = owner.do(http.MethodPost, handlers.PurchaseBuyPath, url.Values{"token": {formTokenRE.FindStringSubmatch(owner.page(handlers.PurchaseBuyPath))[1]}, "action": {"check"},
		"supplierName": {markup + ", Inc."}, "item": {"COLA"}, "units": {"1"}, "cost": {"2.00"}, "invoice": {"A-2"}, "total": {"2.00"}, "pay": {"owed"}})
	if body := rec.Body.String(); rec.Code != http.StatusOK || strings.Contains(body, markup) ||
		!strings.Contains(body, `name="supplierName" value="&#34;&gt;&lt;script&gt;x, Inc."`) || !strings.Contains(html.UnescapeString(body), "You already have") {
		t.Errorf("a supplier's name typed as markup: %d, not kept and escaped", rec.Code)
	}
}

// A line never leaves an order without a word: a row whose product can't be
// ordered any more, or that has none, is refused by its line until it is
// cleared or given a product (second review of #1830).
func TestPurchaseOrderNamesTheLineWithoutAProduct(t *testing.T) {
	ctx := context.Background()
	s := newLargeCatalog(t, ctx, largeCatalogDB(t), "order_line_named", 20)
	var supplier int
	if err := s.pool.QueryRow(ctx, `INSERT INTO suppliers (workspace_id, name) VALUES ($1, 'Acme') RETURNING id`, s.ws).Scan(&supplier); err != nil {
		t.Fatal(err)
	}
	// An untouched form has nothing in its rows, so no row is refused that the
	// owner never used.
	fresh := s.owner.page("/purchasing")
	for _, name := range []string{"units", "caseUnits", "cost"} {
		if n := strings.Count(fresh, fmt.Sprintf(`<input name="%s" value=""`, name)); n != 5 {
			t.Errorf("a new form has %d empty %s boxes, want 5", n, name)
		}
	}
	saved := func() (lines string) {
		t.Helper()
		if err := s.pool.QueryRow(ctx, `SELECT COALESCE(string_agg(o.number || ':' || l.product_id || 'x' || l.ordered_units, ' ' ORDER BY o.number, l.id), '')
			FROM purchase_orders o LEFT JOIN purchase_order_lines l ON l.po_id = o.id WHERE o.workspace_id = $1`, s.ws).Scan(&lines); err != nil {
			t.Fatal(err)
		}
		return lines
	}
	form := func(key string, products, units, costs []string) url.Values {
		return url.Values{"token": {key}, "supplier": {fmt.Sprint(supplier)}, "product": products, "units": units, "caseUnits": make([]string, len(products)), "cost": costs}
	}
	send := func(f url.Values) (int, string) {
		t.Helper()
		rec := s.owner.do(http.MethodPost, "/purchasing/orders", f)
		return rec.Code, rec.Body.String()
	}
	zebra, zinnia := fmt.Sprint(s.zebra), fmt.Sprint(s.zinnia)

	if _, err := s.pool.Exec(ctx, `UPDATE products SET status = 'inactive' WHERE workspace_id = $1 AND id = $2`, s.ws, s.zinnia); err != nil {
		t.Fatal(err)
	}
	// Row 2 is empty, so the product is on line 3.
	units, costs := []string{"3", "", "9", "", ""}, []string{"4.00", "", "4.00", "", ""}
	code, body := send(form("order-line-named-1", []string{zebra, "", zinnia, "", ""}, units, costs))
	if code != http.StatusBadRequest || !strings.Contains(body, "The product on line 3 is not an active product in your catalog. Choose another, or clear the line.") {
		t.Errorf("a product no longer active: %d, or its line isn't named", code)
	}
	if !strings.Contains(body, `name="units" value="9"`) || strings.Contains(body, "Zinnia") {
		t.Error("the line lost its quantity, or the page names a product it can't order")
	}
	// Sent again as it came back: that row has no product now.
	code, body = send(form("order-line-named-1", []string{zebra, "", "", "", ""}, units, costs))
	if code != http.StatusBadRequest || !strings.Contains(body, "Say which product line 3 is, or clear the line.") ||
		!strings.Contains(body, fmt.Sprintf(`<option value="%s" selected>`, zebra)) || !strings.Contains(body, `name="units" value="9"`) {
		t.Errorf("sent again untouched: %d, or its line isn't named, or the form lost something", code)
	}
	// Only a case size, only a cost, and a quantity after the last product.
	for what, f := range map[string]url.Values{
		"a case size": {"product": {zebra, ""}, "units": {"1", ""}, "caseUnits": {"", "12"}, "cost": {"1.00", ""}},
		"a cost":      {"product": {zebra, ""}, "units": {"1", ""}, "caseUnits": {"", ""}, "cost": {"1.00", "2.00"}},
		"a quantity":  {"product": {zebra}, "units": {"1", "2"}, "cost": {"1.00"}},
	} {
		f["token"], f["supplier"] = []string{"order-line-named-2"}, []string{fmt.Sprint(supplier)}
		if code, body := send(f); code != http.StatusBadRequest || !strings.Contains(body, "Say which product line 2 is") {
			t.Errorf("a row with only %s: %d, or its line isn't named", what, code)
		}
	}
	// Another business's product: its line, never its name.
	code, body = send(form("order-line-named-3", []string{zebra, fmt.Sprint(s.rival)}, []string{"1", "1"}, []string{"1.00", "1.00"}))
	if code != http.StatusBadRequest || !strings.Contains(body, "The product on line 2 is not an active product") || strings.Contains(strings.ToLower(body), "rival") {
		t.Errorf("another business's product: %d, or its line isn't named, or its name is shown", code)
	}
	if got := saved(); got != "" {
		t.Errorf("refused orders saved %q", got)
	}
	// Cleared, it saves what is on the form, past empty rows and spaces.
	if code, _ := send(form("order-line-named-1", []string{zebra, "", " ", "", ""}, []string{"3", "", " ", "", ""}, []string{"4.00", "", "", "", ""})); code != http.StatusSeeOther {
		t.Errorf("with the line cleared: %d", code)
	}
	// With another product chosen instead, both lines are saved.
	var other int
	if err := s.pool.QueryRow(ctx, `SELECT min(id) FROM products WHERE workspace_id = $1 AND status = 'active'`, s.ws).Scan(&other); err != nil {
		t.Fatal(err)
	}
	if code, _ := send(form("order-line-named-4", []string{zebra, "", fmt.Sprint(other), "", ""}, units, costs)); code != http.StatusSeeOther {
		t.Errorf("with another product chosen: %d", code)
	}
	if got, want := saved(), fmt.Sprintf("1:%sx3 2:%sx3 2:%dx9", zebra, zebra, other); got != want {
		t.Errorf("saved %q, want %q", got, want)
	}
}
