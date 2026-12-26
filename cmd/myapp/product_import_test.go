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

	"aumkeeper/db"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
)

// An owner brings a register's Excel file in through the real pages, and
// only owners and administrators of that business can reach it (#627).
func TestImportWorkbookThroughThePages(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("set TEST_DATABASE_URL to run")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "import_pages")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	app := secureHandler(buildRoutes(render.NewRenderer(loadTemplates(t), false), pool), true)
	signIn := func(acct domain.Account, letter string) shopClient {
		t.Helper()
		token := strings.Repeat(letter, 43)
		if err := repository.NewAccountRepository(repository.New(pool)).CreateSession(ctx, acct.User.ID, scheduleTokenHash(token), time.Now().Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
		return shopClient{t: t, app: app, token: token}
	}
	acct := newAccount(t, ctx, pool, "corner@example.com")
	owner, other := signIn(acct, "c"), signIn(newAccount(t, ctx, pool, "other@example.com"), "d")
	upload := func(c shopClient, name string, data []byte) *httptest.ResponseRecorder {
		t.Helper()
		var body bytes.Buffer
		m := multipart.NewWriter(&body)
		w, _ := m.CreateFormFile("file", name)
		w.Write(data)
		m.Close()
		req := httptest.NewRequest(http.MethodPost, "https://app.test/products/import", &body)
		req.AddCookie(&http.Cookie{Name: "aumkeeper_session", Value: c.token})
		req.Header.Set("Content-Type", m.FormDataContentType())
		req.Header.Set("Origin", "https://app.test")
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, req)
		return rec
	}
	wants := func(page string, texts ...string) {
		t.Helper()
		for _, w := range texts {
			if !strings.Contains(page, w) {
				t.Errorf("the page doesn't say %q", w)
			}
		}
	}

	if rec := upload(owner, "old.xls", []byte("\xD0\xCF\x11\xE0")); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "older Excel file") {
		t.Fatalf("an old Excel file: %d", rec.Code)
	}
	// A malformed CSV file is refused whole: the owner sees which lines, and
	// nothing is kept or added.
	for src, want := range map[string]string{
		"name,price,stock\nTea,2.99,7\nTV,$1,250.00,5\n":    "line 3 doesn&#39;t have the same number of values as the headings",
		"name,price,stock\n\"Tea,2.99,7\nMug 12\",3.50,1\n": "look joined into one, starting at line 2",
		"name,price\n\"Old Time\" Soda,3\n":                 "is not closed properly",
	} {
		rec := upload(owner, "list.csv", []byte(src))
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), want) {
			t.Errorf("%q: %d, %.0s want %q", src, rec.Code, rec.Body.String(), want)
		}
	}
	var kept int
	if err := pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM product_imports) + (SELECT count(*) FROM products)`).Scan(&kept); err != nil || kept != 0 {
		t.Errorf("refused files left %d records, %v", kept, err)
	}
	book, err := os.ReadFile("../../internal/services/testdata/import/register_items.xlsx")
	if err != nil {
		t.Fatal(err)
	}
	rec := upload(owner, "items <b>.xlsx", book)
	at := rec.Header().Get("Location")
	if rec.Code != http.StatusSeeOther || !strings.HasPrefix(at, "/products/import/") {
		t.Fatalf("upload: %d to %q", rec.Code, at)
	}
	page := owner.page(at)
	wants(page, "5 products to add", "1 skipped", "1 to fix", "Cola 20 oz", "012000001291", "items &lt;b&gt;.xlsx", "Case Cost", "Nothing has been added yet", "worth $")
	const compare = "with your own list"
	if strings.Contains(page, compare) {
		t.Error("cells can't move in a workbook")
	}
	ordinary := owner.page(upload(owner, "list.csv", []byte("name,price,stock\nTea,2,5\nMug,3,4\n")).Header().Get("Location"))
	wants(ordinary, "2 products to add", compare)
	if strings.Contains(ordinary, "Rows to look at") {
		t.Error("an ordinary file has rows to look at")
	}
	// A row whose two mistakes cancel out is pointed out, not refused (#1420).
	cancels := owner.page(upload(owner, "list.csv", []byte("name,price,stock,notes\nTea,2.50,7,good\nMug,3.25,1,new\nPan,4.99,3,on sale\nTV,2,99,5\n")).Header().Get("Location"))
	wants(cancels, "4 products to add", "1 row looks unlike the rest of your file", "Rows to look at", "Its price, 2, has no cents", "<td>5</td><td>TV</td><td>Price $2.00<span class=\"hint\">Stock 99</span>")
	if n := len(owner.page("/products")); n == 0 || strings.Contains(owner.page("/products"), "Cola 20 oz") {
		t.Error("products were added before the owner approved")
	}

	// Nobody else reaches it: another business, or staff here.
	for _, p := range []string{at, at + "/rows.csv"} {
		if rec := other.do(http.MethodGet, p, nil); rec.Code != http.StatusNotFound {
			t.Errorf("another business, %s: %d", p, rec.Code)
		}
	}
	for _, a := range []string{"/start", "/columns", "/undo"} {
		if rec := other.do(http.MethodPost, at+a, url.Values{"revision": {"1"}}); rec.Code != http.StatusNotFound {
			t.Errorf("another business, %s: %d", a, rec.Code)
		}
	}
	role := func(r string) {
		if _, err := pool.Exec(ctx, `UPDATE workspace_members SET role = $2 WHERE user_id = $1`, acct.User.ID, r); err != nil {
			t.Fatal(err)
		}
	}
	role("member")
	if rec := owner.do(http.MethodPost, at+"/start", url.Values{"revision": {"1"}}); rec.Code != http.StatusForbidden {
		t.Errorf("a member can start it: %d", rec.Code)
	}
	role("owner")

	// Leave stock out: column 7 is Qty On Hand.
	form := url.Values{"name": {"2"}, "sku": {"0"}, "barcode": {"1"}, "price": {"4"}, "cost": {"5"}, "stock": {"-1"}, "category": {"3"}, "supplier": {"8"}}
	if rec := owner.do(http.MethodPost, at+"/columns", form); rec.Code != http.StatusSeeOther {
		t.Fatalf("columns: %d", rec.Code)
	}
	if page = owner.page(at); strings.Contains(page, "opening stock, worth") {
		t.Error("stock is still imported")
	}
	// The page from before the change can't approve the new reading.
	owner.do(http.MethodPost, at+"/start", url.Values{"revision": {"1"}})
	wants(owner.page(at), "Nothing has been added yet")
	for range 2 {
		if rec := owner.do(http.MethodPost, at+"/start", url.Values{"revision": {"2"}}); rec.Code != http.StatusSeeOther {
			t.Fatalf("start: %d", rec.Code)
		}
	}
	wants(owner.page(at), "Adding your products", "http-equiv=\"refresh\"")
	if worked, err := newProductImports(pool).Work(ctx); err != nil || !worked {
		t.Fatalf("work: %v %v", worked, err)
	}
	wants(owner.page(at), "5 products added", "1 skipped", "1 not added", "Undo this import")
	wants(owner.page("/products"), "Cola 20 oz", "Energy drink 16 oz")
	wants(owner.page(at+"/rows.csv"), "row in your file", "Mystery item", "Cola 20 oz (copy)")
	wants(owner.page("/products/import"), "items &lt;b&gt;.xlsx", "5 added, 1 skipped, 1 not added")
	if strings.Contains(other.page("/products/import"), "items &lt;b&gt;") {
		t.Error("another business sees the import")
	}
	// A scan finds a barcode that Excel had shortened.
	wants(owner.page("/products/lookup?code=012000001291"), "Cola 20 oz")

	// The same list with a new price: the owner turns updating on, sees the
	// change, and only that is done (#1414).
	list := []byte("Item #,UPC,Description,Retail\n1001,012000001291,Cola 20 oz,3.99\n")
	next := upload(owner, "prices.csv", list).Header().Get("Location")
	wants(owner.page(next), "0 products to add", "1 row matches a product in your catalog", "Existing products are not changed")
	if rec := other.do(http.MethodPost, next+"/updates", url.Values{"update-price": {"1"}}); rec.Code != http.StatusNotFound {
		t.Errorf("another business, /updates: %d", rec.Code)
	}
	owner.do(http.MethodPost, next+"/updates", url.Values{"update-price": {"1"}})
	page = owner.page(next)
	wants(page, "1 to update", "$2.29 &rarr; <strong>$3.99</strong>", "1 large change", "Update 1 product")
	seen := regexp.MustCompile(`name="seen" value="([0-9a-f]+)"`).FindStringSubmatch(page)
	if seen == nil {
		t.Fatal("the page doesn't say what was shown")
	}
	if rec := owner.do(http.MethodPost, next+"/start", url.Values{"revision": {"2"}, "seen": {"0"}}); rec.Code != http.StatusConflict {
		t.Errorf("approved something else than was shown: %d", rec.Code)
	}
	if rec := owner.do(http.MethodPost, next+"/start", url.Values{"revision": {"2"}, "seen": {seen[1]}}); rec.Code != http.StatusSeeOther {
		t.Fatalf("start the update: %d", rec.Code)
	}
	if _, err := newProductImports(pool).Work(ctx); err != nil {
		t.Fatal(err)
	}
	wants(owner.page(next), "1 updated", "Undo this import")
	wants(owner.page("/products"), "$3.99")
	owner.do(http.MethodPost, next+"/undo", nil)
	if _, err := newProductImports(pool).Work(ctx); err != nil {
		t.Fatal(err)
	}
	wants(owner.page(next), "1 changed back")

	// Better names from a file, and nothing new added (#1714).
	list = []byte("SKU,Name,Brand,Retail\n1001,Cola Classic 20 oz,Cola Co,9.99\nNEW-1,Lamp,,5.00\n")
	next = upload(owner, "names.csv", list).Header().Get("Location")
	wants(owner.page(next), "1 product to add", "Update only: never add new products", "Name, from “Name”")
	const online = "New names, descriptions and categories show in your online store as soon as you approve."
	owner.do(http.MethodPost, next+"/updates", url.Values{"update-brand": {"1"}, "update-price": {"1"}})
	if strings.Contains(owner.page(next), online) {
		t.Error("a brand and a price don't show in the online store")
	}
	owner.do(http.MethodPost, next+"/updates", url.Values{"update-name": {"1"}, "update-brand": {"1"}, "update-only": {"1"}})
	page = owner.page(next)
	wants(page, online, "0 products to add", "Update 1 product<", "Cola 20 oz &rarr; Cola Classic 20 oz", "(blank) &rarr; Cola Co", "changes on 1 product<", `name="update-only" value="1" checked`, "No product in your catalog matches this row")
	if strings.Contains(page, "&rarr; $9.99") {
		t.Error("a price that isn't ticked is shown as a change")
	}
	// Far from the catalog's, it is pointed out instead (#1420).
	wants(page, "Rows to look at", "Its price here is 9.99, far from")
	if seen = regexp.MustCompile(`name="seen" value="([0-9a-f]+)"`).FindStringSubmatch(page); seen == nil {
		t.Fatal("the page doesn't say what was shown")
	}
	if rec := owner.do(http.MethodPost, next+"/start", url.Values{"revision": {"3"}, "seen": {seen[1]}}); rec.Code != http.StatusSeeOther {
		t.Fatalf("start the new names: %d", rec.Code)
	}
	if _, err := newProductImports(pool).Work(ctx); err != nil {
		t.Fatal(err)
	}
	wants(owner.page(next), "0 products added, 1 updated")
	wants(owner.page("/products"), "Cola Classic 20 oz", "$2.29")
	owner.do(http.MethodPost, next+"/undo", nil)
	if _, err := newProductImports(pool).Work(ctx); err != nil {
		t.Fatal(err)
	}
	wants(owner.page(next), "1 changed back")

	owner.do(http.MethodPost, at+"/undo", nil)
	if _, err := newProductImports(pool).Work(ctx); err != nil {
		t.Fatal(err)
	}
	// The cola was changed since, if only there and back, so it stays.
	wants(owner.page(at), "Import undone: 4 products removed", "1 stayed")
	if rec := owner.do(http.MethodGet, fmt.Sprintf("%s999", at), nil); rec.Code != http.StatusNotFound {
		t.Errorf("an unknown import: %d", rec.Code)
	}
}
