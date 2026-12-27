package main

import (
	"bytes"
	"context"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"aumkeeper/api"
	"aumkeeper/db"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"

	"github.com/jackc/pgx/v5/pgxpool"
)

// freeDishImport sets up a business in NPR with the given products, all
// stocked and without a price, uploads csv and ticks to update the price and
// made to order, as on the pages. It answers the owner, the import's page and
// the products by SKU.
func freeDishImport(t *testing.T, dbName, csv string, have []domain.Product) (shopClient, string, *pgxpool.Pool, map[string]domain.Product) {
	t.Helper()
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("set TEST_DATABASE_URL to run")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, dbName)
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	tmpl := loadTemplates(t)
	byCurrency, err := api.CurrencyTemplates(tmpl)
	if err != nil {
		t.Fatal(err)
	}
	renderer := render.NewRenderer(tmpl, false)
	for c, set := range byCurrency {
		renderer.AddCurrency(c, set)
	}
	app := secureHandler(buildRoutes(renderer, pool), true)
	acct := newAccount(t, ctx, pool, "freedish@example.com")
	if _, err := pool.Exec(ctx, `UPDATE workspaces SET currency = 'NPR' WHERE id = $1`, acct.Workspace.ID); err != nil {
		t.Fatal(err)
	}
	token := strings.Repeat("f", 43)
	if err := repository.NewAccountRepository(repository.New(pool)).CreateSession(ctx, acct.User.ID, scheduleTokenHash(token), time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	owner := shopClient{t: t, app: app, token: token}
	products := services.NewProductService(repository.NewProductRepository(repository.New(pool)))
	made := map[string]domain.Product{}
	for _, p := range have {
		p.WorkspaceID, p.Status = acct.Workspace.ID, domain.ProductStatusActive
		got, err := products.CreateProductAs(ctx, p, acct.User)
		if err != nil {
			t.Fatal(err)
		}
		made[p.SKU] = got
	}

	var body bytes.Buffer
	m := multipart.NewWriter(&body)
	w, _ := m.CreateFormFile("file", "menu.csv")
	w.Write([]byte(csv))
	m.Close()
	req := httptest.NewRequest(http.MethodPost, "https://app.test/products/import", &body)
	req.AddCookie(&http.Cookie{Name: "aumkeeper_session", Value: token})
	req.Header.Set("Content-Type", m.FormDataContentType())
	req.Header.Set("Origin", "https://app.test")
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	at := rec.Header().Get("Location")
	if rec.Code != http.StatusSeeOther || !strings.HasPrefix(at, "/products/import/") {
		t.Fatalf("upload: %d %s", rec.Code, rec.Body.String())
	}
	if rec := owner.do(http.MethodPost, at+"/updates", url.Values{"update-price": {"1"}, "update-madetoorder": {"1"}}); rec.Code != http.StatusSeeOther {
		t.Fatalf("updates: %d", rec.Code)
	}
	return owner, at, pool, made
}

// A product with no price, turned into a dish made to order by a file,
// would sell at 0 with no stock limit: the check page says so in the
// business's currency, and approving needs the owner's own tick (review of
// #1782, #1432).
func TestImportFreeDishThroughThePages(t *testing.T) {
	ctx := context.Background()
	owner, at, pool, made := freeDishImport(t, "import_free_dish", "sku,name,made_to_order,price\nSOUP,Soup,yes,0\nTEA,Tea,yes,0\n",
		[]domain.Product{{SKU: "SOUP", Name: "Soup"}})
	soup := made["SOUP"]
	page := owner.page(at)
	for _, want := range []string{
		`<p role="alert"><strong>Soup will sell at Rs 0.00 with no stock limit.</strong>`,
		"<div><strong>Sells at Rs 0.00 with no stock limit</strong></div>",
		`<input type="checkbox" name="free" value="1" required> <span>Yes, Soup will sell at Rs 0.00 with no stock limit</span>`,
		`<details class="free-list" open><summary>The product that will sell at Rs 0.00 with no stock limit</summary>`,
		`<li>Soup <span class="hint">SKU SOUP</span></li>`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the page doesn't say %q", want)
		}
	}
	revision := regexp.MustCompile(`name="revision" value="(\d+)"`).FindStringSubmatch(page)
	seen := regexp.MustCompile(`name="seen" value="([0-9a-f]*)"`).FindStringSubmatch(page)
	if revision == nil || seen == nil {
		t.Fatal("the page has no approval form")
	}
	form := url.Values{"revision": {revision[1]}, "seen": {seen[1]}}
	rec := owner.do(http.MethodPost, at+"/start", form)
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "Tick the box to confirm that") {
		t.Fatalf("start without the tick: %d", rec.Code)
	}
	if worked, err := newProductImports(pool).Work(ctx); err != nil || worked {
		t.Fatalf("work without the tick: %v %v", worked, err)
	}
	var track bool
	if err := pool.QueryRow(ctx, `SELECT track_stock FROM products WHERE id = $1`, soup.ID).Scan(&track); err != nil || !track {
		t.Fatalf("soup became a dish without the tick: %v", err)
	}
	form.Set("free", "1")
	if rec := owner.do(http.MethodPost, at+"/start", form); rec.Code != http.StatusSeeOther {
		t.Fatalf("start with the tick: %d %s", rec.Code, rec.Body.String())
	}
	if worked, err := newProductImports(pool).Work(ctx); err != nil || !worked {
		t.Fatalf("work: %v %v", worked, err)
	}
	if err := pool.QueryRow(ctx, `SELECT track_stock FROM products WHERE id = $1`, soup.ID).Scan(&track); err != nil || track {
		t.Errorf("soup isn't a dish after the owner's tick: %v", err)
	}
}

// More dishes without a price than the changes listed on the page: every
// one is still named, with its SKU, before the owner ticks to approve them
// all (review of #1783, #1432).
func TestImportFreeDishesAllNamedPastTheListCap(t *testing.T) {
	csv := "sku,name,made_to_order,price\nSOUP,Soup,yes,0\n"
	have := []domain.Product{{SKU: "SOUP", Name: "Soup"}}
	for n := 1; n <= 100; n++ {
		sku, name := fmt.Sprintf("BOWL%03d", n), fmt.Sprintf("Bowl%03d", n)
		csv += sku + "," + name + ",yes,0\n"
		have = append(have, domain.Product{SKU: sku, Name: name})
	}
	owner, at, _, _ := freeDishImport(t, "import_free_dishes_cap", csv, have)
	page := owner.page(at)
	for _, want := range []string{
		`<p role="alert"><strong>Soup, Bowl001, Bowl002 and 98 more will sell at Rs 0.00 with no stock limit.</strong>`,
		`<details class="free-list"><summary>All 101 products that will sell at Rs 0.00 with no stock limit</summary>`,
		`<li>Soup <span class="hint">SKU SOUP</span></li>`,
		`<li>Bowl100 <span class="hint">SKU BOWL100</span></li>`,
		`<p class="hint">And 1 more product.`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the page doesn't say %q", want)
		}
	}
	start := strings.Index(page, `<details class="free-list"`)
	if start < 0 {
		t.Fatal("the page has no list of the products that sell at 0")
	}
	list, _, _ := strings.Cut(page[start:], "</details>")
	if n := strings.Count(list, "<li>"); n != 101 {
		t.Errorf("%d products listed as selling at 0, want 101", n)
	}
}
