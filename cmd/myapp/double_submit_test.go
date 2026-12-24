package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync"
	"testing"

	"aumkeeper/api/handlers"
	"aumkeeper/db"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

// A double tap records a manual ledger entry, a write-off or a return once,
// while two fresh forms with the same values record two (#1314).
func TestDoubleSubmitRecordsOnce(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dsn, "e2e_double_submit")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	owner := newAccount(t, ctx, pool, "double@example.com")
	owner.Role = domain.RoleOwner
	other := newAccount(t, ctx, pool, "other-double@example.com")
	other.Role = domain.RoleOwner

	repos := repository.New(pool)
	renderer := render.NewRenderer(loadTemplates(t), false)
	ledger := services.NewLedgerService(repository.NewLedgerRepository(repos), nil)
	products := services.NewProductService(repository.NewProductRepository(repos))
	lh := handlers.NewLedgerHandler(renderer, ledger)
	ph := handlers.NewProductsHandler(renderer, products)
	ph.Locations = pool

	send := func(acct domain.Account, h http.Handler, method, target string, form url.Values) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, target, strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		asAccount(acct, h).ServeHTTP(rec, req)
		return rec
	}
	twice := func(acct domain.Account, h http.Handler, target string, form url.Values) [2]*httptest.ResponseRecorder {
		var out [2]*httptest.ResponseRecorder
		var wg sync.WaitGroup
		for i := range out {
			wg.Add(1)
			go func() {
				defer wg.Done()
				out[i] = send(acct, h, http.MethodPost, target, form)
			}()
		}
		wg.Wait()
		return out
	}
	with := func(form url.Values, key, value string) url.Values {
		out := url.Values{}
		for k, v := range form {
			out[k] = v
		}
		out.Set(key, value)
		return out
	}
	count := func(query string, args ...any) int {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx, query, args...).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	formKey := func(body, name string) string {
		t.Helper()
		m := regexp.MustCompile(`name="` + name + `" value="([0-9a-f]{32})"`).FindStringSubmatch(body)
		if m == nil {
			t.Fatalf("page has no %s", name)
		}
		return m[1]
	}

	// Ledger.
	entries := func(acct domain.Account) int {
		return count(`SELECT count(*) FROM ledger_entries WHERE workspace_id = $1`, acct.Workspace.ID)
	}
	page := func() string {
		return send(owner, lh, http.MethodGet, "/ledger", nil).Body.String()
	}
	first, second := formKey(page(), "requestKey"), formKey(page(), "requestKey")
	if first == second {
		t.Fatal("two forms share a key")
	}
	rent := url.Values{"kind": {"expense"}, "date": {ledger.Today(ctx).Format("2006-01-02")},
		"category": {"Rent"}, "amount": {"2400"}, "requestKey": {first}}

	// A validation error keeps the form's key and saves nothing.
	rec := send(owner, lh, http.MethodPost, "/ledger", with(rent, "amount", "x"))
	if rec.Code != http.StatusUnprocessableEntity || formKey(rec.Body.String(), "requestKey") != first || entries(owner) != 0 {
		t.Fatalf("invalid entry: %d, %d rows", rec.Code, entries(owner))
	}
	both := twice(owner, lh, "/ledger", rent)
	for _, r := range append(both[:], send(owner, lh, http.MethodPost, "/ledger", rent)) {
		if r.Code != http.StatusSeeOther || r.Header().Get("Location") != both[0].Header().Get("Location") ||
			!strings.Contains(r.Header().Get("Location"), "done=added") {
			t.Fatalf("repeat: %d %q", r.Code, r.Header().Get("Location"))
		}
	}
	if n := entries(owner); n != 1 {
		t.Fatalf("one form made %d entries", n)
	}
	for field, value := range map[string]string{"amount": "2500", "category": "Fees", "kind": "income", "description": "January", "date": "2026-01-02"} {
		rec = send(owner, lh, http.MethodPost, "/ledger", with(rent, field, value))
		if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "nothing new was saved") || entries(owner) != 1 {
			t.Fatalf("changed %s: %d, %d rows", field, rec.Code, entries(owner))
		}
		if formKey(rec.Body.String(), "requestKey") == first {
			t.Fatal("a refused form must get a fresh key")
		}
	}
	if rec = send(owner, lh, http.MethodPost, "/ledger", with(rent, "requestKey", "short")); rec.Code != http.StatusBadRequest || entries(owner) != 1 {
		t.Fatalf("malformed key: %d", rec.Code)
	}
	if rec = send(owner, lh, http.MethodPost, "/ledger", with(rent, "requestKey", second)); rec.Code != http.StatusSeeOther || entries(owner) != 2 {
		t.Fatalf("a second identical entry from a fresh form: %d, %d rows", rec.Code, entries(owner))
	}
	// Another business may use the same key, with its own values.
	if rec = send(other, lh, http.MethodPost, "/ledger", with(rent, "amount", "10")); rec.Code != http.StatusSeeOther || entries(other) != 1 {
		t.Fatalf("other workspace: %d, %d rows", rec.Code, entries(other))
	}
	// An older form without a key still works, unprotected.
	old := with(rent, "requestKey", "")
	twice(owner, lh, "/ledger", old)
	if n := entries(owner); n != 4 {
		t.Fatalf("forms without a key: %d rows, want 4", n)
	}

	// Stock write-offs and returns.
	product := func(acct domain.Account, sku string) int {
		t.Helper()
		p, err := products.CreateProductAs(ctx, domain.Product{WorkspaceID: acct.Workspace.ID, Name: sku, SKU: sku,
			Unit: "can", Price: 1, Cost: 1, StockQuantity: 12, Status: "active"}, acct.User)
		if err != nil {
			t.Fatal(err)
		}
		return p.ID
	}
	cola, tea, theirs := product(owner, "COLA-D"), product(owner, "TEA-D"), product(other, "THEIRS-D")
	stock := func(id int) int { return count(`SELECT stock_quantity FROM products WHERE id = $1`, id) }
	moves := func(id int) int {
		return count(`SELECT count(*) FROM stock_movements WHERE product_id = $1 AND reason <> 'opening'`, id)
	}
	path := func(id int) string { return "/products/" + itoa(id) + "/stock" }
	saved := func(r *httptest.ResponseRecorder, id int) {
		t.Helper()
		if want := "/products/" + itoa(id) + "?msg=stock#stock"; r.Code != http.StatusSeeOther || r.Header().Get("Location") != want {
			t.Fatalf("stock change: %d %q", r.Code, r.Header().Get("Location"))
		}
	}
	// Writing off everything on hand: the repeat must not say there is
	// nothing left to take out.
	damaged := url.Values{"reason": {"damaged"}, "quantity": {"12"}, "note": {"leaked"}, "receiptKey": {"adjust-key-000001"}}
	for _, r := range twice(owner, ph, path(cola), damaged) {
		saved(r, cola)
	}
	saved(send(owner, ph, http.MethodPost, path(cola), damaged), cola)
	if stock(cola) != 0 || moves(cola) != 1 {
		t.Fatalf("damaged twice: stock %d, %d movements", stock(cola), moves(cola))
	}
	for _, c := range []struct {
		id   int
		form url.Values
	}{
		{cola, with(damaged, "quantity", "1")},
		{cola, with(damaged, "reason", "returned")},
		{cola, with(damaged, "note", "expired")},
		{tea, damaged}, // the same key on another product
	} {
		rec = send(owner, ph, http.MethodPost, path(c.id), c.form)
		if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "nothing new was saved") {
			t.Fatalf("changed repeat %v: %d", c.form, rec.Code)
		}
	}
	if stock(cola) != 0 || stock(tea) != 12 || moves(tea) != 0 {
		t.Fatalf("changed repeats moved stock: cola %d, tea %d", stock(cola), stock(tea))
	}
	// Two fresh forms with the same return both count.
	returned := url.Values{"reason": {"returned"}, "quantity": {"3"}, "receiptKey": {"adjust-key-000002"}}
	saved(send(owner, ph, http.MethodPost, path(cola), returned), cola)
	saved(send(owner, ph, http.MethodPost, path(cola), with(returned, "receiptKey", "adjust-key-000003")), cola)
	if stock(cola) != 6 || moves(cola) != 3 {
		t.Fatalf("two returns: stock %d, %d movements", stock(cola), moves(cola))
	}
	// Another business's key is its own.
	saved(send(other, ph, http.MethodPost, path(theirs), damaged), theirs)
	if stock(theirs) != 0 {
		t.Fatalf("other workspace: stock %d", stock(theirs))
	}
	// One key on two products at once: one saves, the other is refused.
	shared := url.Values{"reason": {"returned"}, "quantity": {"1"}, "receiptKey": {"adjust-key-000004"}}
	var wg sync.WaitGroup
	codes := make([]int, 2)
	for i, id := range []int{cola, tea} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			codes[i] = send(owner, ph, http.MethodPost, path(id), shared).Code
		}()
	}
	wg.Wait()
	if codes[0]+codes[1] != http.StatusSeeOther+http.StatusConflict || stock(cola)+stock(tea) != 19 {
		t.Fatalf("one key, two products: %v, stock %d and %d", codes, stock(cola), stock(tea))
	}
}
