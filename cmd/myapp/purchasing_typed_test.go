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
