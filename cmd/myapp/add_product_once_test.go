package main

import (
	"bytes"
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

// onceShop sends the add-product and import forms as a browser does (#1356).
type onceShop struct {
	t   *testing.T
	app http.Handler
}

func (s onceShop) get(acct domain.Account, target string) string {
	s.t.Helper()
	rec := httptest.NewRecorder()
	asAccount(acct, s.app).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, target, nil))
	if rec.Code != http.StatusOK {
		s.t.Fatalf("GET %s: %d", target, rec.Code)
	}
	return rec.Body.String()
}

// post sends the same form n times at once and returns every answer.
func (s onceShop) post(n int, acct domain.Account, target string, fields map[string]string, picture []byte) []*httptest.ResponseRecorder {
	s.t.Helper()
	body, ctype := multipartBody(s.t, fields, picture)
	out := make([]*httptest.ResponseRecorder, n)
	var wg sync.WaitGroup
	for i := range out {
		wg.Add(1)
		go func() {
			defer wg.Done()
			req := httptest.NewRequest(http.MethodPost, target, bytes.NewReader(body.Bytes()))
			req.Header.Set("Content-Type", ctype)
			out[i] = httptest.NewRecorder()
			asAccount(acct, s.app).ServeHTTP(out[i], req)
		}()
	}
	wg.Wait()
	return out
}

// landing is the one page that every answer redirects to.
func (s onceShop) landing(answers []*httptest.ResponseRecorder) string {
	s.t.Helper()
	to := answers[0].Header().Get("Location")
	for _, a := range answers {
		if a.Code != http.StatusSeeOther || a.Header().Get("Location") != to {
			s.t.Fatalf("repeat: %d %q, want 303 %q\n%s", a.Code, a.Header().Get("Location"), to, a.Body.String())
		}
	}
	return to
}

func (s onceShop) key(page string) string {
	s.t.Helper()
	m := regexp.MustCompile(`name="requestKey" value="([0-9a-f]{32})"`).FindStringSubmatch(page)
	if m == nil {
		s.t.Fatal("the form has no one-time key")
	}
	return m[1]
}

func withField(fields map[string]string, key, value string) map[string]string {
	out := map[string]string{key: value}
	for k, v := range fields {
		if k != key {
			out[k] = v
		}
	}
	return out
}

func newOnceShop(t *testing.T, schema string) (s onceShop, owner, other domain.Account, count func(string, ...any) int) {
	t.Helper()
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dsn, schema)
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	owner, other = newAccount(t, ctx, pool, "once@example.com"), newAccount(t, ctx, pool, "other-once@example.com")
	owner.Role, other.Role = domain.RoleOwner, domain.RoleOwner
	products := services.NewProductService(repository.NewProductRepository(repository.New(pool)))
	renderer := render.NewRenderer(loadTemplates(t), false)
	mux := http.NewServeMux()
	mux.Handle("/addproduct", handlers.NewAddProductHandler(renderer, products))
	mux.Handle("/products/", handlers.NewProductsHandler(renderer, products))
	imports := handlers.NewImportProductsHandler(renderer, products)
	mux.Handle("/products/import", imports)
	mux.Handle("/products/import/", imports)
	count = func(query string, args ...any) int {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx, query, args...).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	return onceShop{t: t, app: mux}, owner, other, count
}

const countProducts = `SELECT count(*) FROM products WHERE workspace_id = $1`

// The add-product form sent twice, in turn or at once, makes one product
// and lands on it (#1356).
func TestAddProductFormAddsOnce(t *testing.T) {
	s, owner, other, count := newOnceShop(t, "e2e_add_product_once")
	ws := owner.Workspace.ID
	first, second := s.key(s.get(owner, "/addproduct")), s.key(s.get(owner, "/addproduct"))
	if first == second {
		t.Fatal("two forms share a key")
	}
	// No SKU, so nothing but the key can stop a second product.
	mug := map[string]string{"requestKey": first, "name": "Blue mug", "price": "9.00", "stockQuantity": "5", "unit": "each", "status": "active"}
	picture := pngBytes(t, 12, 12)

	// An error keeps what was typed and the key, and saves nothing.
	bad := s.post(1, owner, "/addproduct", withField(mug, "price", "nine"), nil)[0]
	page := bad.Body.String()
	if bad.Code != http.StatusUnprocessableEntity || s.key(page) != first || !strings.Contains(page, `value="Blue mug"`) || !strings.Contains(page, `value="nine"`) || count(countProducts, ws) != 0 {
		t.Fatalf("invalid form: %d, %d products", bad.Code, count(countProducts, ws))
	}

	// The corrected form, four times at once and then once more.
	to := s.landing(s.post(4, owner, "/addproduct", mug, picture))
	id := count(`SELECT id FROM products WHERE workspace_id = $1`, ws)
	if to != "/products?msg=added&product="+itoa(id) {
		t.Fatalf("lands on %q, want product %d", to, id)
	}
	if again := s.landing(s.post(1, owner, "/addproduct", mug, picture)); again != to {
		t.Fatalf("sent again: %q, want %q", again, to)
	}
	for what, query := range map[string]string{
		"products":          countProducts,
		"opening movements": `SELECT count(*) FROM stock_movements WHERE workspace_id = $1 AND reason = 'opening'`,
		"pictures":          `SELECT count(*) FROM product_images WHERE workspace_id = $1`,
		"history lines":     `SELECT count(*) FROM product_events WHERE workspace_id = $1`,
	} {
		if n := count(query, ws); n != 1 {
			t.Errorf("one form made %d %s", n, what)
		}
	}
	if n := count(`SELECT stock_quantity FROM products WHERE id = $1`, id); n != 5 {
		t.Errorf("stock %d, want 5", n)
	}

	// Editing the product works as before, and the old form still finds it.
	edit := regexp.MustCompile(`name="version" value="([^"]+)"`).FindStringSubmatch(s.get(owner, "/products/"+itoa(id)))
	if edit == nil {
		t.Fatal("product page has no version")
	}
	change := url.Values{"version": {edit[1]}, "name": {"Navy mug"}, "price": {"10.00"}, "unit": {"each"}, "status": {"active"}}
	req := httptest.NewRequest(http.MethodPost, "/products/"+itoa(id), strings.NewReader(change.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	saved := httptest.NewRecorder()
	asAccount(owner, s.app).ServeHTTP(saved, req)
	if saved.Code != http.StatusSeeOther || count(`SELECT count(*) FROM products WHERE id = $1 AND name = 'Navy mug'`, id) != 1 {
		t.Fatalf("edit after saving: %d %s", saved.Code, saved.Body.String())
	}
	if again := s.landing(s.post(1, owner, "/addproduct", mug, picture)); again != to || count(countProducts, ws) != 1 {
		t.Fatalf("sent again after an edit: %q, %d products", again, count(countProducts, ws))
	}

	// Another product typed over the old form, and the same product from a
	// new form, are both new.
	if next := s.landing(s.post(2, owner, "/addproduct", withField(mug, "name", "Red mug"), nil)); next == to || count(countProducts, ws) != 2 {
		t.Fatalf("another product from the same form: %q, %d products", next, count(countProducts, ws))
	}
	if next := s.landing(s.post(1, owner, "/addproduct", withField(mug, "requestKey", second), picture)); next == to || count(countProducts, ws) != 3 {
		t.Fatalf("the same product from a new form: %q, %d products", next, count(countProducts, ws))
	}

	// With its own SKU, barcode and variant, a repeat is not told they are
	// taken; a different form is.
	tea := map[string]string{"requestKey": first, "name": "Tea", "sku": "TEA-1", "barcodes": "0123456789012", "family": "Tea", "variant": "Green", "price": "4", "stockQuantity": "2"}
	sale := s.landing(s.post(4, owner, "/addproduct?next=order", tea, nil))
	if !strings.HasPrefix(sale, "/addorder?product=") || count(countProducts, ws) != 4 {
		t.Fatalf("from a sale: %q, %d products", sale, count(countProducts, ws))
	}
	if clash := s.post(1, owner, "/addproduct", withField(tea, "requestKey", second), nil)[0]; clash.Code != http.StatusUnprocessableEntity || s.key(clash.Body.String()) != second {
		t.Fatalf("a used SKU from another form: %d", clash.Code)
	}

	// Another business may use the same key, with the same values.
	theirs := s.landing(s.post(2, other, "/addproduct", mug, picture))
	if theirs == to || count(countProducts, other.Workspace.ID) != 1 || count(countProducts, ws) != 4 {
		t.Fatalf("other business: %q, %d products", theirs, count(countProducts, other.Workspace.ID))
	}

	// A page opened before the key existed still works, unprotected.
	for range 2 {
		s.landing(s.post(1, owner, "/addproduct", withField(mug, "requestKey", ""), nil))
	}
	if n := count(countProducts, ws); n != 6 {
		t.Fatalf("forms without a key: %d products, want 6", n)
	}
}

// Committing an import twice, in turn or at once, adds its rows once, and
// reloading the result sends nothing (#1356).
func TestImportCommitAddsOnce(t *testing.T) {
	s, owner, other, count := newOnceShop(t, "e2e_import_once")
	ws := owner.Workspace.ID
	// Two rows that nothing but the key can tell from what is there, one
	// with codes, one repeating it, and one with an error.
	const csv = "name,sku,barcode,price,opening stock,family,variant\r\n" +
		"Candle,,,5,3,,\r\nCandle,,,5,3,,\r\nSoap,SOAP-1,0123456789012,2,7,Soap,Rose\r\nSoap again,SOAP-1,,2,7,,\r\nBad,,,x,1,,\r\n"
	preview := func() string {
		t.Helper()
		var body bytes.Buffer
		body.WriteString("--b\r\nContent-Disposition: form-data; name=\"file\"; filename=\"p.csv\"\r\nContent-Type: text/csv\r\n\r\n" + csv + "\r\n--b--\r\n")
		req := httptest.NewRequest(http.MethodPost, "/products/import", &body)
		req.Header.Set("Content-Type", "multipart/form-data; boundary=b")
		rec := httptest.NewRecorder()
		asAccount(owner, s.app).ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("preview: %d", rec.Code)
		}
		return s.key(rec.Body.String())
	}
	form := map[string]string{"requestKey": preview(), "csv": csv}
	const commit = "/products/import/commit"

	to := s.landing(s.post(4, owner, commit, form, nil))
	if to != "/products/import?added=3&skipped=1&failed=1" || count(countProducts, ws) != 3 {
		t.Fatalf("commits at once: %q, %d products", to, count(countProducts, ws))
	}
	if again := s.landing(s.post(1, owner, commit, form, nil)); again != to || count(countProducts, ws) != 3 {
		t.Fatalf("commit again: %q, %d products", again, count(countProducts, ws))
	}
	if n := count(`SELECT count(*) FROM stock_movements WHERE workspace_id = $1`, ws); n != 3 {
		t.Fatalf("%d stock movements, want 3", n)
	}
	// Opening the result, and reloading it, shows it and adds nothing.
	for range 2 {
		if page := s.get(owner, to); !strings.Contains(page, "Import finished") || !strings.Contains(page, "3 added") || !strings.Contains(page, "1 skipped") || !strings.Contains(page, "1 failed") {
			t.Fatal("the result is not shown")
		}
	}
	if n := count(countProducts, ws); n != 3 {
		t.Fatalf("reloading the result: %d products", n)
	}

	// The same key in another business is its own import.
	if theirs := s.landing(s.post(2, other, commit, form, nil)); theirs != to || count(countProducts, other.Workspace.ID) != 3 || count(countProducts, ws) != 3 {
		t.Fatalf("other business: %q, %d products", theirs, count(countProducts, other.Workspace.ID))
	}
	// Previewing the file again is a new import: rows with codes are
	// skipped, as before, and the others are added.
	fresh := withField(form, "requestKey", preview())
	if next := s.landing(s.post(2, owner, commit, fresh, nil)); next != "/products/import?added=2&skipped=2&failed=1" || count(countProducts, ws) != 5 {
		t.Fatalf("a new import: %q, %d products", next, count(countProducts, ws))
	}
	// A preview opened before the key existed still works.
	if old := s.landing(s.post(1, owner, commit, map[string]string{"csv": csv}, nil)); old != "/products/import?added=2&skipped=2&failed=1" || count(countProducts, ws) != 7 {
		t.Fatalf("a form without a key: %q, %d products", old, count(countProducts, ws))
	}
}
