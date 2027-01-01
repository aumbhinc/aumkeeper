package main

import (
	"archive/zip"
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
	"aumkeeper/internal/services"
)

// A restaurant brings its menu in as a CSV or Excel file through the real
// pages, answers that it is a food menu made to order, and its dishes sell
// at once with no stock (#1432).
func TestImportMenuMadeToOrderThroughThePages(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("set TEST_DATABASE_URL to run")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "import_menu")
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
	acct := newAccount(t, ctx, pool, "kitchen@example.com")
	owner, other := signIn(acct, "k"), signIn(newAccount(t, ctx, pool, "elsewhere@example.com"), "m")
	upload := func(name string, data []byte) string {
		t.Helper()
		var body bytes.Buffer
		m := multipart.NewWriter(&body)
		w, _ := m.CreateFormFile("file", name)
		w.Write(data)
		m.Close()
		req := httptest.NewRequest(http.MethodPost, "https://app.test/products/import", &body)
		req.AddCookie(&http.Cookie{Name: "aumkeeper_session", Value: owner.token})
		req.Header.Set("Content-Type", m.FormDataContentType())
		req.Header.Set("Origin", "https://app.test")
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, req)
		at := rec.Header().Get("Location")
		if rec.Code != http.StatusSeeOther || !strings.HasPrefix(at, "/products/import/") {
			t.Fatalf("upload %s: %d %s", name, rec.Code, rec.Body.String())
		}
		return at
	}
	wants := func(page string, texts ...string) {
		t.Helper()
		for _, w := range texts {
			if !strings.Contains(page, w) {
				t.Errorf("the page doesn't say %q", w)
			}
		}
	}
	revision := regexp.MustCompile(`name="revision" value="(\d+)"`)
	seen := regexp.MustCompile(`name="seen" value="([0-9a-f]*)"`)
	approve := func(at string) {
		t.Helper()
		page := owner.page(at)
		r, s := revision.FindStringSubmatch(page), seen.FindStringSubmatch(page)
		if r == nil || s == nil {
			t.Fatal("the page has no approval form")
		}
		if rec := owner.do(http.MethodPost, at+"/start", url.Values{"revision": {r[1]}, "seen": {s[1]}}); rec.Code != http.StatusSeeOther {
			t.Fatalf("start: %d %s", rec.Code, rec.Body.String())
		}
		if worked, err := newProductImports(pool).Work(ctx); err != nil || !worked {
			t.Fatalf("work: %v %v", worked, err)
		}
	}
	count := func(q string, args ...any) (n int) {
		t.Helper()
		if err := pool.QueryRow(ctx, q, args...).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	files := []struct{ name string }{{"menu.csv"}, {"menu.xlsx"}}
	data := map[string][]byte{
		"menu.csv":  []byte("Dish,Price,Opening stock,Menu section\nPad thai,12.00,20,Mains\nSpring rolls,6.50,,Starters\n"),
		"menu.xlsx": menuWorkbook(t, [][]string{{"Dish", "Price", "Opening stock", "Menu section"}, {"Green curry", "13", "20", "Mains"}, {"Mango sticky rice", "7.25", "", "Desserts"}}),
	}
	for _, f := range files {
		at := upload(f.name, data[f.name])
		page := owner.page(at)
		wants(page, "Is this a food menu, made to order?", "Yes, made to order", "No, products I stock", "2 products to add", "Adds 20 units of opening stock")
		// Another business can't answer for this file.
		if rec := other.do(http.MethodPost, at+"/made-to-order", url.Values{"menu": {"yes"}}); rec.Code != http.StatusNotFound {
			t.Errorf("another business, /menu: %d", rec.Code)
		}
		if rec := owner.do(http.MethodPost, at+"/made-to-order", url.Values{"menu": {"yes"}}); rec.Code != http.StatusSeeOther {
			t.Fatalf("answer: %d", rec.Code)
		}
		page = owner.page(at)
		wants(page, "2 products to add", "All are dishes made to order: they sell as soon as they are added, and no stock is kept.", `value="yes" aria-pressed="true"`, "<td>Made to order</td>", "1 dish made to order has a stock figure in your file")
		if strings.Contains(page, "units of opening stock") {
			t.Errorf("%s: dishes bring stock in", f.name)
		}
		if n := count(`SELECT count(*) FROM products WHERE workspace_id = $1`, acct.Workspace.ID); n != 2*indexOf(files, f.name) {
			t.Fatalf("%s: products were added before the owner approved", f.name)
		}
		approve(at)
		wants(owner.page(at), "2 products added", "Undo this import")
		wants(owner.page("/products"), `<span class="stock">Made to order</span>`)
	}
	if n := count(`SELECT count(*) FROM products WHERE workspace_id = $1 AND NOT track_stock AND stock_quantity = 0`, acct.Workspace.ID); n != 4 {
		t.Fatalf("%d dishes made to order with no stock, want 4", n)
	}
	if n := count(`SELECT count(*) FROM stock_movements WHERE workspace_id = $1`, acct.Workspace.ID); n != 0 {
		t.Errorf("%d stock movements for dishes", n)
	}
	if n := count(`SELECT count(*) FROM products p JOIN workspace_members m ON m.workspace_id = p.workspace_id WHERE m.user_id <> $1`, acct.User.ID); n != 0 {
		t.Errorf("another business got %d products", n)
	}

	// A product the business stocks: the file's answer alone changes nothing;
	// ticked, it is shown as a change to approve.
	products := services.NewProductService(repository.NewProductRepository(repository.New(pool)))
	if _, err := products.CreateProductAs(ctx, domain.Product{WorkspaceID: acct.Workspace.ID, SKU: "TEA-1", Name: "Thai iced tea", Price: 4, StockQuantity: 9, Status: domain.ProductStatusActive}, acct.User); err != nil {
		t.Fatal(err)
	}
	at := upload("drinks.csv", []byte("SKU,Name,Price\nTEA-1,Thai iced tea,4.00\n"))
	owner.do(http.MethodPost, at+"/made-to-order", url.Values{"menu": {"yes"}})
	page := owner.page(at)
	wants(page, "Made to order, as you answered above")
	if strings.Contains(page, "will become made to order") {
		t.Error("a stocked product becomes a dish without the owner ticking it")
	}
	owner.do(http.MethodPost, at+"/updates", url.Values{"update-madetoorder": {"1"}})
	page = owner.page(at)
	wants(page, "1 product you stock will become made to order.", "Made to order: No, stock counted &rarr; Yes, no stock kept", "Update 1 product")
	approve(at)
	var track bool
	var stock int
	if err := pool.QueryRow(ctx, `SELECT track_stock, stock_quantity FROM products WHERE sku = 'TEA-1'`).Scan(&track, &stock); err != nil || track || stock != 9 {
		t.Fatalf("tea: tracks stock %v with %d, %v; want false with 9 untouched", track, stock, err)
	}
	owner.do(http.MethodPost, at+"/undo", nil)
	if _, err := newProductImports(pool).Work(ctx); err != nil {
		t.Fatal(err)
	}
	wants(owner.page(at), "1 changed back")
	if err := pool.QueryRow(ctx, `SELECT track_stock FROM products WHERE sku = 'TEA-1'`).Scan(&track); err != nil || !track {
		t.Errorf("the undo leaves the tea made to order: %v", err)
	}

	// A dish stocked again (review of #1782): the check says which stock
	// starts counting, the 20 on record or the file's 5, and that is what
	// is counted.
	soup, err := products.CreateProductAs(ctx, domain.Product{WorkspaceID: acct.Workspace.ID, SKU: "SOUP-1", Name: "Tom yum soup", Price: 9, StockQuantity: 20, Status: domain.ProductStatusActive}, acct.User)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE products SET track_stock = false WHERE id = $1`, soup.ID); err != nil {
		t.Fatal(err)
	}
	at = upload("soup.csv", []byte("SKU,Name,Made to order,Stock\nSOUP-1,Tom yum soup,no,5\n"))
	owner.do(http.MethodPost, at+"/updates", url.Values{"update-madetoorder": {"1"}})
	wants(owner.page(at), "1 dish made to order will have its stock counted again.</strong> It will count the stock still on record, 20 units in all.",
		"Stock: 20 units on record, not counted &rarr; 20 units on record, counted again")
	owner.do(http.MethodPost, at+"/updates", url.Values{"update-madetoorder": {"1"}, "update-stock": {"1"}})
	page = owner.page(at)
	wants(page, "It will count the stock in your file instead of what is on record.",
		"Stock: 20 units on record, not counted &rarr; 5 units from your file, counted")
	if strings.Contains(page, "still on record, 20 units") {
		t.Error("the page says the 20 on record count when the file's 5 does")
	}
	approve(at)
	if err := pool.QueryRow(ctx, `SELECT track_stock, stock_quantity FROM products WHERE id = $1`, soup.ID).Scan(&track, &stock); err != nil || !track || stock != 5 {
		t.Fatalf("soup: tracks stock %v with %d, %v; want true with the file's 5", track, stock, err)
	}
	owner.do(http.MethodPost, at+"/undo", nil)
	if _, err := newProductImports(pool).Work(ctx); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `SELECT track_stock, stock_quantity FROM products WHERE id = $1`, soup.ID).Scan(&track, &stock); err != nil || track || stock != 20 {
		t.Errorf("soup after the undo: tracks stock %v with %d, %v; want a dish with 20 on record", track, stock, err)
	}
}

func indexOf(files []struct{ name string }, name string) int {
	for i, f := range files {
		if f.name == name {
			return i
		}
	}
	return -1
}

// menuWorkbook is an .xlsx with one sheet of text cells, numbers as numbers.
func menuWorkbook(t *testing.T, rows [][]string) []byte {
	t.Helper()
	var sheet strings.Builder
	sheet.WriteString(`<worksheet><sheetData>`)
	for r, row := range rows {
		fmt.Fprintf(&sheet, `<row r="%d">`, r+1)
		for c, v := range row {
			ref := fmt.Sprintf("%c%d", 'A'+c, r+1)
			if _, err := fmt.Sscanf(v, "%g", new(float64)); err == nil && r > 0 {
				fmt.Fprintf(&sheet, `<c r="%s"><v>%s</v></c>`, ref, v)
			} else {
				fmt.Fprintf(&sheet, `<c r="%s" t="inlineStr"><is><t>%s</t></is></c>`, ref, v)
			}
		}
		sheet.WriteString(`</row>`)
	}
	sheet.WriteString(`</sheetData></worksheet>`)
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	w, err := z.Create("xl/worksheets/sheet1.xml")
	if err != nil {
		t.Fatal(err)
	}
	w.Write([]byte(sheet.String()))
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}
