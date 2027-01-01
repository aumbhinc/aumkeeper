package main

import (
	"context"
	"fmt"
	"html"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"aumkeeper/api/handlers"
	"aumkeeper/db"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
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

var (
	reorderKeyRE  = regexp.MustCompile(`name="token" value="([^"]+)">\s*<input type="hidden" name="action" value="reorder">`)
	newOrderKeyRE = regexp.MustCompile(`(?s)<form method="post" action="/purchasing/orders" class="pu-grid">.*?name="token" value="([^"]+)"`)
)

// The reorder list and the new order form each have their own key on every
// page, so an order from one is never taken for the other's and lost, while
// each form sent twice still makes one order (third review of #1830).
func TestPurchasingFormsHaveTheirOwnKeys(t *testing.T) {
	ctx := context.Background()
	s := newLargeCatalog(t, ctx, largeCatalogDB(t), "purchasing_own_keys", 20)
	var supplier, cola, chips int
	if err := s.pool.QueryRow(ctx, `INSERT INTO suppliers (workspace_id, name) VALUES ($1, 'Acme') RETURNING id`, s.ws).Scan(&supplier); err != nil {
		t.Fatal(err)
	}
	for sku, id := range map[string]*int{"COLA": &cola, "CHIPS": &chips} {
		if err := s.pool.QueryRow(ctx, `INSERT INTO products (workspace_id, sku, name, category, unit, price, cost, stock_quantity, reorder_level, status)
			VALUES ($1, $2, $2, 'Shelf', 'each', 5, 2, 3, 10, 'active') RETURNING id`, s.ws, sku).Scan(id); err != nil {
			t.Fatal(err)
		}
	}
	// keys are the new order form's and the reorder list's, never the same.
	keys := func(what, page string) (order, reorder string) {
		t.Helper()
		o, l := newOrderKeyRE.FindStringSubmatch(page), reorderKeyRE.FindStringSubmatch(page)
		if o == nil || l == nil {
			t.Fatalf("%s: a form or its key is missing", what)
		}
		if o[1] == l[1] {
			t.Errorf("%s: both forms have the key %s", what, o[1])
		}
		return o[1], l[1]
	}
	typed := func(key, units string) url.Values {
		return url.Values{"token": {key}, "supplier": {fmt.Sprint(supplier)}, "product": {fmt.Sprint(cola)}, "units": {units}, "caseUnits": {""}, "cost": {"1.25"}}
	}
	reorder := func(key string, picks ...string) url.Values {
		return url.Values{"token": {key}, "action": {"reorder"}, "supplier": {fmt.Sprint(supplier)}, "pick": picks}
	}
	send := func(what string, f url.Values, code int) (body, location string) {
		t.Helper()
		rec := s.owner.do(http.MethodPost, "/purchasing/orders", f)
		if rec.Code != code {
			t.Fatalf("%s: %d, want %d", what, rec.Code, code)
		}
		return rec.Body.String(), rec.Header().Get("Location")
	}
	want := ""
	saved := func(what, added string) {
		t.Helper()
		want = strings.TrimSpace(want + " " + added)
		var got string
		if err := s.pool.QueryRow(ctx, `SELECT COALESCE(string_agg(o.number || ':' || p.sku || 'x' || l.ordered_units, ' ' ORDER BY o.number, l.id), '')
			FROM purchase_orders o JOIN purchase_order_lines l ON l.po_id = o.id JOIN products p ON p.id = l.product_id WHERE o.workspace_id = $1`, s.ws).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Fatalf("%s: saved %q, want %q", what, got, want)
		}
	}
	chip := fmt.Sprint(chips)

	// One fresh page, both forms, each sent twice: two orders.
	k, l := keys("a fresh page", s.owner.page("/purchasing"))
	_, first := send("new order", typed(k, "4"), http.StatusSeeOther)
	saved("new order", "1:COLAx4")
	_, second := send("reorder from the same page", reorder(l, chip), http.StatusSeeOther)
	saved("reorder from the same page", "2:CHIPSx17")
	if _, again := send("new order again", typed(k, "4"), http.StatusSeeOther); again != first || first == second {
		t.Errorf("the new order sent twice went to %s, then %s; the reorder to %s", first, again, second)
	}
	if _, again := send("reorder again", reorder(l, chip), http.StatusSeeOther); again != second {
		t.Errorf("the reorder sent twice went to %s, then %s", second, again)
	}
	saved("each form sent twice", "")

	// A refused new order keeps its key and gives the reorder list another.
	k, _ = keys("a fresh page", s.owner.page("/purchasing"))
	body, _ := send("a bad quantity", typed(k, "two"), http.StatusBadRequest)
	back, l := keys("a refused new order", body)
	if back != k {
		t.Error("the refused new order lost its key")
	}
	_, first = send("corrected", typed(back, "5"), http.StatusSeeOther)
	_, second = send("reorder from the refused page", reorder(l, chip), http.StatusSeeOther)
	saved("both forms of the refused page", "3:COLAx5 4:CHIPSx17")
	if _, again := send("the refused order once more", typed(k, "two"), http.StatusSeeOther); again != first || second == first {
		t.Errorf("the refused form sent after it was saved went to %s, want %s; the reorder went to %s", again, first, second)
	}

	// A refused reorder keeps its key and gives the new order form another.
	_, l = keys("a fresh page", s.owner.page("/purchasing"))
	body, _ = send("nothing ticked", reorder(l), http.StatusBadRequest)
	k, back = keys("a refused reorder", body)
	if back != l {
		t.Error("the refused reorder lost its key")
	}
	send("reorder after it was refused", reorder(back, chip), http.StatusSeeOther)
	send("new order from the refused page", typed(k, "6"), http.StatusSeeOther)
	saved("both forms of the refused reorder's page", "5:CHIPSx17 6:COLAx6")

	// An expired form of either kind: two new keys.
	const bad = "key with spaces 123"
	for what, f := range map[string]url.Values{"new order": typed(bad, "4"), "reorder": reorder(bad, chip)} {
		body, _ := send("expired "+what, f, http.StatusBadRequest)
		if !strings.Contains(body, "This form expired") {
			t.Errorf("expired %s: no message", what)
		}
		if k, l := keys("an expired "+what, body); k == bad || l == bad {
			t.Errorf("an expired %s gets its old key back", what)
		}
	}
	// Another form refused on the page: neither has a key from it.
	rec := s.owner.do(http.MethodPost, "/purchasing/suppliers", url.Values{"name": {"Beta"}, "leadDays": {"soon"}, "token": {bad + "4"}})
	if k, l := keys("a refused supplier", rec.Body.String()); rec.Code != http.StatusBadRequest || k == bad+"4" || l == bad+"4" {
		t.Errorf("a refused supplier: %d, or its token is on an order form", rec.Code)
	}

	// The page says which form a key is for.
	k, l = keys("a fresh page", s.owner.page("/purchasing"))
	if !strings.HasPrefix(l, "ro-") || strings.HasPrefix(k, "ro-") {
		t.Errorf("the reorder list's key is %s and the new order's %s", l, k)
	}
	expired, _ := send("a new order with a reorder key", typed(l, "7"), http.StatusBadRequest)
	if back, _ := keys("a new order with a reorder key", expired); back == l || !strings.Contains(expired, "This form expired") || !strings.Contains(expired, `name="units" value="7"`) {
		t.Error("a new order with a reorder key isn't refused as expired, with a new key and what was typed")
	}
	saved("a new order with a reorder key", "")

	// A page opened before the forms had their own keys sends one from both.
	// The new order first, its note the one reorders have: it is always that
	// new order's, whatever its note says when it is sent again.
	stored := func(number int) (key string) {
		t.Helper()
		if err := s.pool.QueryRow(ctx, `SELECT request_key FROM purchase_orders WHERE workspace_id = $1 AND number = $2`, s.ws, number).Scan(&key); err != nil {
			t.Fatal(err)
		}
		return key
	}
	const verify = " was already saved from this page, so nothing was saved now. If it is this reorder, nothing more is needed. If it is not, check which products are ticked and make the draft order again."
	const shared = "typed-with-that-note-1"
	noted := typed(shared, "7")
	noted.Set("note", repository.ReorderNote)
	_, first = send("a typed note like the reorder list's", noted, http.StatusSeeOther)
	saved("a typed note like the reorder list's", "7:COLAx7")
	if _, again := send("the same again", noted, http.StatusSeeOther); again != first {
		t.Errorf("it went to %s, then %s", first, again)
	}
	noted.Set("note", "corrected")
	if _, again := send("the same with its note changed", noted, http.StatusSeeOther); again != first {
		t.Errorf("with its note changed it went to %s, want %s", again, first)
	}
	saved("the same new order three times", "")
	// Then the reorder: it may be that order or not, so the owner is asked.
	link := func(location string) string {
		path, _, _ := strings.Cut(location, "?")
		return fmt.Sprintf(`<a href="%s">Open PO-`, path)
	}
	body, _ = send("a reorder with the new order's key", reorder(shared, chip), http.StatusConflict)
	if !strings.Contains(body, "PO-0007"+verify) || !strings.Contains(body, link(first)+"0007</a>") || strings.Contains(body, "other form") {
		t.Error("the reorder isn't told which order the key has, with a link")
	}
	saved("a reorder with the new order's key", "")
	k, l = keys("a reorder to verify", body)
	if !strings.HasPrefix(l, "ro-") || l == "ro-"+shared || k == shared {
		t.Errorf("the reorder comes back with the key %s, and the new order form with %s", l, k)
	}
	_, second = send("the reorder sent again", reorder(l, chip), http.StatusSeeOther)
	if _, again := send("and once more", reorder(l, chip), http.StatusSeeOther); again != second || second == first {
		t.Errorf("the reorder went to %s, then %s; the new order to %s", second, again, first)
	}
	saved("the reorder sent again twice", "8:CHIPSx17")

	// The reorder first: it is saved as the reorder list's, and the new order
	// with the same key as its own.
	const shared2 = "one-key-for-both-forms-2"
	_, second = send("a reorder from an old page", reorder(shared2, chip), http.StatusSeeOther)
	if got := stored(9); got != "ro-"+shared2 {
		t.Errorf("the reorder is stored under %s", got)
	}
	_, first = send("the new order from that page", typed(shared2, "8"), http.StatusSeeOther)
	saved("both forms of an old page", "9:CHIPSx17 10:COLAx8")
	if _, again := send("the reorder again", reorder(shared2, chip), http.StatusSeeOther); again != second {
		t.Errorf("the reorder went to %s, then %s", second, again)
	}
	if _, again := send("the new order again", typed(shared2, "8"), http.StatusSeeOther); again != first {
		t.Errorf("the new order went to %s, then %s", first, again)
	}
	saved("both forms of an old page again", "")

	// A reorder the previous release saved, under the key as it was sent.
	const old = "saved-by-the-last-release"
	var by domain.User
	if err := s.pool.QueryRow(ctx, `SELECT id, email FROM users WHERE email = 'owner@large.example'`).Scan(&by.ID, &by.Email); err != nil {
		t.Fatal(err)
	}
	draft, err := repository.CreateDraftFromReorder(ctx, s.pool, s.ws, int64(supplier), []int{chips}, old, by)
	if err != nil {
		t.Fatal(err)
	}
	saved("the previous release's reorder", "11:CHIPSx17")
	body, _ = send("that reorder sent again", reorder(old, chip), http.StatusConflict)
	if !strings.Contains(body, "PO-0011"+verify) || !strings.Contains(body, fmt.Sprintf(`<a href="/purchasing/orders/%d">Open PO-0011</a>`, draft.ID)) {
		t.Error("the reorder isn't told that it may be saved already, with a link")
	}
	saved("that reorder sent again", "")
	_, l = keys("that reorder", body)
	send("the form that came back", reorder(l, chip), http.StatusSeeOther)
	saved("the form that came back", "12:CHIPSx17")

	// The longest key a page may send, also after a refusal gave it back.
	longest := strings.Repeat("k", 40)
	body, _ = send("nothing ticked, with the longest key", reorder(longest), http.StatusBadRequest)
	if _, l = keys("the longest key", body); l != longest {
		t.Errorf("the refused reorder comes back with %s", l)
	}
	_, second = send("the longest key as it came back", reorder(l, chip), http.StatusSeeOther)
	if _, again := send("the longest key", reorder(longest, chip), http.StatusSeeOther); again != second {
		t.Errorf("the longest key went to %s, then %s", second, again)
	}
	saved("the longest key", "13:CHIPSx17")
	if got := stored(13); got != "ro-"+longest {
		t.Errorf("the longest key is stored as %s", got)
	}
	body, _ = send("a longer key", reorder(longest+"k", chip), http.StatusBadRequest)
	if !strings.Contains(body, "This form expired") {
		t.Error("a key that is too long isn't refused as expired")
	}
	body, _ = send("a longer key with the prefix", reorder("ro-"+longest, chip), http.StatusBadRequest)
	if !strings.Contains(body, "This form expired") {
		t.Error("a key with the prefix that is too long isn't refused as expired")
	}

	// A key another business's order has is an unknown key here.
	const theirs = "a-key-of-another-business"
	if _, err := s.pool.Exec(ctx, `WITH w AS (SELECT workspace_id AS id FROM products WHERE id = $1),
		v AS (INSERT INTO suppliers (workspace_id, name) SELECT id, 'Rival Foods' FROM w RETURNING id, workspace_id)
		INSERT INTO purchase_orders (workspace_id, supplier_id, number, request_key) SELECT workspace_id, id, 77, $2 FROM v`, s.rival, theirs); err != nil {
		t.Fatal(err)
	}
	send("a reorder with another business's key", reorder(theirs, chip), http.StatusSeeOther)
	send("a new order with another business's key", typed(theirs, "9"), http.StatusSeeOther)
	saved("another business's key", "14:CHIPSx17 15:COLAx9")
}

// failOnce is a database connection hook that fails the next query it
// matches, and no other. Only a test's own pool has one.
type failOnce struct {
	match atomic.Pointer[func(sql string, args []any) bool]
}

func (f *failOnce) TraceQueryStart(ctx context.Context, _ *pgx.Conn, q pgx.TraceQueryStartData) context.Context {
	match := f.match.Load()
	if match == nil || !(*match)(q.SQL, q.Args) || !f.match.CompareAndSwap(match, nil) {
		return ctx
	}
	ctx, cancel := context.WithCancel(ctx)
	cancel()
	return ctx
}

func (f *failOnce) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// keyShop is a shop whose purchasing requests can meet a failed query.
type keyShop struct {
	t        *testing.T
	s        largeCatalog
	fail     *failOnce
	supplier int64
	cola     int
	chips    int
	by       domain.User
}

func newKeyShop(t *testing.T, schema string, products int) keyShop {
	t.Helper()
	ctx := context.Background()
	k := keyShop{t: t, s: newLargeCatalog(t, ctx, largeCatalogDB(t), schema, products), fail: &failOnce{}}
	cfg := k.s.pool.Config()
	cfg.ConnConfig.Tracer = k.fail
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	k.s.owner.app = secureHandler(buildRoutes(render.NewRenderer(loadTemplates(t), false), pool), true)
	if err := k.s.pool.QueryRow(ctx, `INSERT INTO suppliers (workspace_id, name) VALUES ($1, 'Acme') RETURNING id`, k.s.ws).Scan(&k.supplier); err != nil {
		t.Fatal(err)
	}
	for sku, id := range map[string]*int{"COLA": &k.cola, "CHIPS": &k.chips} {
		if err := k.s.pool.QueryRow(ctx, `INSERT INTO products (workspace_id, sku, name, category, unit, price, cost, stock_quantity, reorder_level, status)
			VALUES ($1, $2, $2, 'Shelf', 'each', 5, 2, 3, 10, 'active') RETURNING id`, k.s.ws, sku).Scan(id); err != nil {
			t.Fatal(err)
		}
	}
	if err := k.s.pool.QueryRow(ctx, `SELECT id, email FROM users WHERE email = 'owner@large.example'`).Scan(&k.by.ID, &k.by.Email); err != nil {
		t.Fatal(err)
	}
	return k
}

// oldReorder is a CHIPS draft as the previous release saved it: under the key
// as it was sent.
func (k keyShop) oldReorder(key string) repository.PurchaseOrder {
	k.t.Helper()
	o, err := repository.CreateDraftFromReorder(context.Background(), k.s.pool, k.s.ws, k.supplier, []int{k.chips}, key, k.by)
	if err != nil {
		k.t.Fatal(err)
	}
	return o
}

func (k keyShop) send(what string, f url.Values, code int) (body, location string) {
	k.t.Helper()
	rec := k.s.owner.do(http.MethodPost, "/purchasing/orders", f)
	if rec.Code != code {
		k.t.Fatalf("%s: %d, want %d", what, rec.Code, code)
	}
	return rec.Body.String(), rec.Header().Get("Location")
}

// failing sends a form while the query that match picks fails.
func (k keyShop) failing(what string, match func(sql string, args []any) bool, f url.Values) (body string) {
	k.t.Helper()
	k.fail.match.Store(&match)
	body, _ = k.send(what, f, http.StatusInternalServerError)
	if k.fail.match.Load() != nil {
		k.t.Fatalf("%s: no query failed", what)
	}
	return body
}

func (k keyShop) reorder(key string, picks ...string) url.Values {
	return url.Values{"token": {key}, "action": {"reorder"}, "supplier": {fmt.Sprint(k.supplier)}, "pick": picks}
}

func (k keyShop) typed(key string) url.Values {
	return url.Values{"token": {key}, "supplier": {fmt.Sprint(k.supplier)}, "product": {fmt.Sprint(k.cola)}, "units": {"4"}, "caseUnits": {""}, "cost": {"1.25"}}
}

// rendered is the key a form on the page carries.
func (k keyShop) rendered(re *regexp.Regexp, body string) string {
	k.t.Helper()
	m := re.FindStringSubmatch(body)
	if m == nil {
		k.t.Fatal("the form or its key is missing")
	}
	return m[1]
}

func (k keyShop) orders(what string, want int) {
	k.t.Helper()
	var n int
	if err := k.s.pool.QueryRow(context.Background(), `SELECT count(*) FROM purchase_orders WHERE workspace_id = $1`, k.s.ws).Scan(&n); err != nil || n != want {
		k.t.Fatalf("%s: %d orders (%v), want %d", what, n, err, want)
	}
}

// asked checks that the page asks whether o is the reorder, with its link.
func (k keyShop) asked(what, body string, o int64, label string) {
	k.t.Helper()
	if !strings.Contains(body, label+" was already saved from this page, so nothing was saved now.") ||
		!strings.Contains(body, fmt.Sprintf(`<a href="/purchasing/orders/%d">Open %s</a>`, o, label)) {
		k.t.Errorf("%s: the owner isn't asked about %s, with a link", what, label)
	}
}

// keyLookup matches the look for an order under key.
func keyLookup(key string) func(string, []any) bool {
	return func(sql string, args []any) bool {
		return strings.Contains(sql, "SELECT id FROM purchase_orders WHERE workspace_id = $1 AND request_key = $2") && len(args) == 2 && args[1] == key
	}
}

// A form refused because the database failed part-way comes back with the key
// it was sent with, so sending it again makes every check again and never
// saves an order twice (review of #1830 at eb37a2d9).
func TestPurchasingFormKeepsItsKeyWhenALookupFails(t *testing.T) {
	k := newKeyShop(t, "purchasing_key_retry", 20)
	chip, orders := fmt.Sprint(k.chips), 0

	// A reorder the previous release saved, sent again from the same page.
	for i, c := range []struct {
		what  string
		match func(key string) func(string, []any) bool
	}{
		{"the first lookup fails", func(key string) func(string, []any) bool { return keyLookup("ro-" + key) }},
		{"the second lookup fails", keyLookup},
		{"reading the order fails", func(string) func(string, []any) bool {
			return func(sql string, _ []any) bool {
				return strings.Contains(sql, "WHERE o.workspace_id = $1 AND o.id = $2")
			}
		}},
		{"reading the order's lines fails", func(string) func(string, []any) bool {
			return func(sql string, _ []any) bool {
				return strings.Contains(sql, "WHERE l.workspace_id = $1 AND l.po_id = $2")
			}
		}},
	} {
		key := fmt.Sprintf("saved-before-the-upgrade-%d", i)
		o := k.oldReorder(key)
		orders++
		body := k.failing(c.what, c.match(key), k.reorder(key, chip))
		if !strings.Contains(body, "The order could not be checked.") {
			t.Errorf("%s: no message", c.what)
		}
		back := k.rendered(reorderKeyRE, body)
		if back != key {
			t.Errorf("%s: the form comes back with %s, want %s", c.what, back, key)
		}
		if other := k.rendered(newOrderKeyRE, body); other == key {
			t.Errorf("%s: the new order form has the reorder's key", c.what)
		}
		body, _ = k.send(c.what+", sent again", k.reorder(back, chip), http.StatusConflict)
		k.asked(c.what, body, o.ID, o.Label())
		k.orders(c.what, orders)
	}

	// Saving fails after the lookups found nothing: sent again, it saves once.
	saving := func(sql string, _ []any) bool { return strings.Contains(sql, "INSERT INTO purchase_orders") }
	body := k.failing("saving a reorder fails", saving, k.reorder("reorder-not-saved-at-first", chip))
	k.orders("saving a reorder fails", orders)
	again := k.reorder(k.rendered(reorderKeyRE, body), chip)
	_, first := k.send("the reorder sent again", again, http.StatusSeeOther)
	_, second := k.send("and once more", again, http.StatusSeeOther)
	orders++
	k.orders("the reorder sent again twice", orders)
	if first != second {
		t.Errorf("the reorder went to %s, then %s", first, second)
	}

	// The new order form: a failed lookup, then a failed save.
	const key = "new-order-with-failures"
	body = k.failing("saving a new order fails", saving, k.typed(key))
	if back := k.rendered(newOrderKeyRE, body); back != key {
		t.Errorf("a new order that could not be saved comes back with %s", back)
	}
	_, first = k.send("the new order sent again", k.typed(key), http.StatusSeeOther)
	orders++
	body = k.failing("looking up a new order fails", keyLookup(key), k.typed(key))
	back := k.rendered(newOrderKeyRE, body)
	if back != key || k.rendered(reorderKeyRE, body) == key {
		t.Errorf("a new order that could not be checked comes back with %s, or its key is on the reorder list", back)
	}
	if _, second = k.send("the saved new order sent again", k.typed(back), http.StatusSeeOther); second != first {
		t.Errorf("the new order went to %s, then %s", first, second)
	}
	k.orders("the new order sent three times", orders)
}

// A reorder refused on an old page keeps that page's key as it was sent, so
// it is still asked about when the page's new order took the key meanwhile.
func TestRefusedReorderFromAnOldPageKeepsItsKey(t *testing.T) {
	k := newKeyShop(t, "purchasing_old_page_key", 20)
	const key = "one-key-of-an-old-page"
	body, _ := k.send("nothing ticked", k.reorder(key), http.StatusBadRequest)
	back := k.rendered(reorderKeyRE, body)
	if back != key {
		t.Errorf("the refused reorder comes back with %s, want %s", back, key)
	}
	_, location := k.send("the new order of that page", k.typed(key), http.StatusSeeOther)
	var id int64
	if _, err := fmt.Sscanf(location, "/purchasing/orders/%d?done=created", &id); err != nil {
		t.Fatalf("the new order went to %q: %v", location, err)
	}
	body, _ = k.send("the reorder sent again", k.reorder(back, fmt.Sprint(k.chips)), http.StatusConflict)
	k.asked("the reorder sent again", body, id, "PO-0001")
	k.orders("the reorder sent again", 1)
	k.send("the form that came back", k.reorder(k.rendered(reorderKeyRE, body), fmt.Sprint(k.chips)), http.StatusSeeOther)
	k.orders("the form that came back", 2)
}

// A documented limit, not a wish: when the previous release saved a reorder
// under an old page's key, the new order sent from that page is answered with
// that draft, as it was then, because it looks the same as a new order sent
// twice. Once new orders' keys are marked too, this test changes with it.
func TestKnownLimitNewOrderAfterAPreUpgradeReorder(t *testing.T) {
	k := newKeyShop(t, "purchasing_known_limit", 20)
	const key = "one-key-of-an-old-page"
	o := k.oldReorder(key)
	_, location := k.send("the new order of that page", k.typed(key), http.StatusSeeOther)
	if want := fmt.Sprintf("/purchasing/orders/%d?done=created", o.ID); location != want {
		t.Errorf("it went to %q, want %q", location, want)
	}
	k.orders("the new order of that page", 1)
}

// eachQueryFailing sends f once for every query its request makes from the
// look for its key on, that query failing, and calls check with the page that
// came back. It ends when no query is left to fail, and returns that page.
func (k keyShop) eachQueryFailing(f url.Values, check func(what, body string)) (code int, body string) {
	k.t.Helper()
	for n := 1; n < 50; n++ {
		count, failed := 0, ""
		match := func(sql string, _ []any) bool {
			if count == 0 && !strings.Contains(sql, "request_key = $2") {
				return false
			}
			count++
			if count == n {
				failed = strings.Join(strings.Fields(sql), " ")
			}
			return count == n
		}
		k.fail.match.Store(&match)
		rec := k.s.owner.do(http.MethodPost, "/purchasing/orders", f)
		k.fail.match.Store(nil)
		if failed == "" {
			if n < 8 {
				k.t.Errorf("only %d queries could fail", n-1)
			}
			return rec.Code, rec.Body.String()
		}
		what := fmt.Sprintf("query %d fails (%.90s)", n, failed)
		if rec.Code != http.StatusInternalServerError {
			k.t.Errorf("%s: %d, want 500", what, rec.Code)
		}
		check(what, rec.Body.String())
	}
	k.t.Fatal("the request never ends")
	return 0, ""
}

// Whatever fails while a refused order's page is made, the form on it carries
// the key it was sent with: a new key comes only with the message that says
// why. Sent again, it is then asked or told the same, and never saves an
// order the owner wasn't asked about (review of #1830 at 34a699d2).
func TestPurchasingFormKeepsItsKeyWhenItsPageFails(t *testing.T) {
	k := newKeyShop(t, "purchasing_page_fails", 20)
	chip := fmt.Sprint(k.chips)
	// unsure checks that a page that couldn't be read says no more than that.
	unsure := func(what, body string) {
		t.Helper()
		if strings.Contains(body, "already saved") || strings.Contains(body, ">Open PO-") || strings.Contains(body, "This form expired") {
			t.Errorf("%s: the page says what it can't know", what)
		}
	}

	// A reorder the previous release saved, sent again from its old page.
	const key = "saved-before-the-upgrade"
	o := k.oldReorder(key)
	unavailable := map[string]bool{
		"The reorder list could not be loaded.": false,
		"Purchase orders could not be loaded.":  false,
		"Suppliers could not be loaded.":        false,
		"Balance unavailable":                   false,
	}
	noForm := 0
	code, body := k.eachQueryFailing(k.reorder(key, chip), func(what, body string) {
		unsure(what, body)
		for msg := range unavailable {
			if strings.Contains(body, msg) {
				unavailable[msg] = true
			}
		}
		for _, empty := range []string{"No purchase orders yet.", "Nothing is at or under", "No suppliers yet.", "Add a supplier below"} {
			if strings.Contains(body, empty) {
				t.Errorf("%s: misleading empty state %q", what, empty)
			}
		}
		if strings.Contains(body, "Balance unavailable") && strings.Contains(body, "Nothing owed") {
			t.Errorf("%s: missing balances shown as zero", what)
		}
		m := reorderKeyRE.FindStringSubmatch(body)
		if m == nil {
			noForm++ // the reorder list itself couldn't be read
			return
		}
		if m[1] != key {
			t.Errorf("%s: the reorder comes back with %s", what, m[1])
		}
		body, _ = k.send(what+", sent again", k.reorder(m[1], chip), http.StatusConflict)
		k.asked(what, body, o.ID, o.Label())
		k.orders(what, 1)
	})
	for msg, seen := range unavailable {
		if !seen {
			t.Errorf("missing failure message %q", msg)
		}
	}
	if noForm != 1 {
		t.Errorf("%d pages have no reorder list, want only the one that couldn't read it", noForm)
	}
	k.asked("nothing fails", body, o.ID, o.Label())
	if back := k.rendered(reorderKeyRE, body); code != http.StatusConflict || back == key || !strings.HasPrefix(back, "ro-") {
		t.Errorf("the question: %d, and the form has the key %s", code, back)
	}
	k.orders("the question", 1)

	// An expired form of either kind.
	const bad = "key with spaces 123"
	for what, form := range map[string]struct {
		re   *regexp.Regexp
		send func(key string) url.Values
	}{
		"reorder":   {reorderKeyRE, func(key string) url.Values { return k.reorder(key, chip) }},
		"new order": {newOrderKeyRE, k.typed},
	} {
		code, body := k.eachQueryFailing(form.send(bad), func(failed, body string) {
			unsure(what+": "+failed, body)
			if m := form.re.FindStringSubmatch(body); m != nil && m[1] != bad {
				t.Errorf("an expired %s, %s: it comes back with %s", what, failed, m[1])
			}
		})
		if back := k.rendered(form.re, body); code != http.StatusBadRequest || back == bad || !strings.Contains(body, "This form expired") {
			t.Errorf("an expired %s: %d, and the form has the key %s", what, code, back)
		}
	}
	k.orders("expired forms", 1)

	// A new order refused for its quantity.
	const typedKey = "new-order-with-a-bad-line"
	f := k.typed(typedKey)
	f["units"], f["note"] = []string{"two"}, []string{"Back door"}
	kept := func(what, body string) {
		t.Helper()
		if back := k.rendered(newOrderKeyRE, body); back != typedKey {
			t.Errorf("%s: the new order comes back with %s", what, back)
		}
		for _, want := range []string{fmt.Sprintf(`value="%d" selected>Acme`, k.supplier), fmt.Sprintf(`value="%d" selected>COLA`, k.cola),
			`name="units" value="two"`, `name="cost" value="1.25"`, `name="note" value="Back door"`} {
			if !strings.Contains(body, want) {
				t.Errorf("%s: the new order lost %s", what, want)
			}
		}
	}
	noForm = 0
	code, body = k.eachQueryFailing(f, func(what, body string) {
		unsure(what, body)
		if !newOrderKeyRE.MatchString(body) {
			noForm++ // no supplier, or no product, to choose
			return
		}
		kept(what, body)
	})
	if kept("nothing fails", body); code != http.StatusBadRequest || noForm != 2 {
		t.Errorf("a bad quantity: %d, and %d pages have no form, want the two that couldn't read suppliers or products", code, noForm)
	}
	f["units"] = []string{"2"}
	_, first := k.send("corrected", f, http.StatusSeeOther)
	if _, again := k.send("and again", f, http.StatusSeeOther); again != first {
		t.Errorf("the corrected order went to %s, then %s", first, again)
	}
	k.orders("corrected", 2)
}

// Where products are typed and the catalog can't be counted, what was typed
// is still on the form that comes back.
func TestTypedProductsAreKeptWhenTheCountFails(t *testing.T) {
	k := newKeyShop(t, "purchasing_count_fails", 2100)
	f := k.typed("typed-with-no-count")
	delete(f, "product")
	f["item"], f["units"] = []string{"COLA"}, []string{"two"}
	counting := func(sql string, _ []any) bool {
		return strings.Contains(sql, "SELECT count(*)") && strings.Contains(sql, "FROM products WHERE workspace_id = $1 AND status = $2")
	}
	body := k.failing("the count fails", counting, f)
	if m := typedItem.FindStringSubmatch(body); m == nil || m[1] != "COLA" || k.rendered(newOrderKeyRE, body) != "typed-with-no-count" || strings.Contains(body, "You have 0 products") {
		t.Errorf("the typed product came back as %q, or the key or the hint is wrong", m)
	}
	// Chosen from a list, it stays chosen.
	f = k.typed("chosen-with-no-count")
	f["product"], f["units"] = []string{fmt.Sprint(k.chips)}, []string{"two"}
	if body = k.failing("the count fails", counting, f); !strings.Contains(body, fmt.Sprintf(`<option value="%d" selected>CHIPS`, k.chips)) {
		t.Error("the chosen product is lost")
	}
}
