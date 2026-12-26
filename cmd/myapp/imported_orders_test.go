package main

import (
	"bytes"
	"context"
	"fmt"
	"html"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"aumkeeper/api/handlers"
	"aumkeeper/db"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

// The first real migration (#1756): 15 Shopify drafts with 249 product lines,
// among them #D10 for Exotic king smoke shop, 54 lines, 269 items, $1,118.29.
// The file is made up in that shape. Importing changes no stock, no books and
// adds no customer twice; confirming one draft then takes its items out.
func TestImportShopifyDrafts(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	src, err := os.ReadFile("../../internal/shopifyorders/testdata/draft_orders_synthetic.csv")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_imported_orders")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	repos := repository.New(pool)
	customers := services.NewCustomerService(repository.NewCustomerRepository(repos))
	products := services.NewProductService(repository.NewProductRepository(repos))
	h := handlers.NewImportedOrdersHandler(render.NewRenderer(loadTemplates(t), false), &services.ImportedOrderService{
		Repo: repository.NewImportedOrders(repos), Customers: customers, Products: products, Location: time.UTC, Now: time.Now})
	owner := newAccount(t, ctx, pool, "omni@example.com")
	owner.Role = domain.RoleOwner
	member := owner
	member.Role = domain.RoleMember
	other := newAccount(t, ctx, pool, "other@example.com")
	other.Role = domain.RoleOwner
	ws := owner.Workspace.ID
	// The business charges tax now. The drafts were made without it.
	if _, err := pool.Exec(ctx, `UPDATE workspaces SET sales_tax_rate = 8.25 WHERE id = $1`, ws); err != nil {
		t.Fatal(err)
	}

	count := func(q string, args ...any) (n int) {
		t.Helper()
		if err := pool.QueryRow(ctx, q, args...).Scan(&n); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		return n
	}
	do := func(acct domain.Account, req *http.Request) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		asAccount(acct, h).ServeHTTP(rec, req)
		return rec
	}
	get := func(acct domain.Account, target string) *httptest.ResponseRecorder {
		return do(acct, httptest.NewRequest(http.MethodGet, target, nil))
	}
	upload := func(acct domain.Account, kind, file string) *httptest.ResponseRecorder {
		var body bytes.Buffer
		m := multipart.NewWriter(&body)
		_ = m.WriteField("kind", kind)
		f, _ := m.CreateFormFile("file", "draft_orders_export.csv")
		_, _ = f.Write([]byte(file))
		_ = m.Close()
		req := httptest.NewRequest(http.MethodPost, handlers.ImportedOrdersPath+"/import", &body)
		req.Header.Set("Content-Type", m.FormDataContentType())
		return do(acct, req)
	}
	post := func(acct domain.Account, target string, v url.Values) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, target, strings.NewReader(v.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		return do(acct, req)
	}
	page := func(rec *httptest.ResponseRecorder, code int, want ...string) string {
		t.Helper()
		s := html.UnescapeString(rec.Body.String())
		if rec.Code != code {
			t.Errorf("status %d, want %d: %.300s", rec.Code, code, s)
		}
		for _, w := range want {
			if !strings.Contains(s, w) {
				t.Errorf("the page is missing %q", w)
			}
		}
		return s
	}
	hidden := regexp.MustCompile(`(?s)<textarea name="list" hidden>\n?(.*?)</textarea>`)
	listOf := func(s string) string {
		t.Helper()
		m := hidden.FindStringSubmatch(s)
		if m == nil {
			t.Fatal("no list to send back")
		}
		return m[1]
	}

	// On file already: the smoke shop, spelled its own way, and 60 of the
	// products, by SKU or by name.
	shop, err := customers.CreateCustomer(ctx, domain.Customer{WorkspaceID: ws, Company: "Exotic King Smoke Shop LLC"})
	if err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 60; i++ {
		p := domain.Product{WorkspaceID: ws, SKU: fmt.Sprintf("SMP-%03d", i), Name: fmt.Sprintf("Our name %d", i), Price: 99, Cost: 1, StockQuantity: 50}
		if i%5 == 0 {
			p.SKU, p.Name = fmt.Sprintf("OWN-%d", i), fmt.Sprintf("Sample item %03d", i)
			if i%7 == 0 {
				p.Name += " Blue / Large"
			}
		}
		if _, err := products.CreateProduct(ctx, p); err != nil {
			t.Fatal(err)
		}
	}
	untouched := map[string]string{
		"stock":           `SELECT COALESCE(sum(stock_quantity), 0)::int FROM products WHERE workspace_id = $1`,
		"stock movements": `SELECT count(*) FROM stock_movements WHERE workspace_id = $1`,
		"orders":          `SELECT count(*) FROM orders WHERE workspace_id = $1`,
		"invoices":        `SELECT count(*) FROM invoices WHERE workspace_id = $1`,
		"journals":        `SELECT count(*) FROM accounting_journals WHERE workspace_id = $1`,
		"ledger entries":  `SELECT count(*) FROM ledger_entries WHERE workspace_id = $1`,
		"the shop":        `SELECT count(*) FROM customers WHERE workspace_id = $1 AND lower(company) LIKE 'exotic king%'`,
	}
	before := map[string]int{}
	for name, q := range untouched {
		before[name] = count(q, ws)
	}
	same := func(when string) {
		t.Helper()
		for name, q := range untouched {
			if n := count(q, ws); n != before[name] {
				t.Errorf("%s: %s went from %d to %d", when, name, before[name], n)
			}
		}
	}

	// The check. Aimam's shop is found by its name; the others are new.
	s := page(upload(owner, "draft", string(src)), http.StatusOK, "15 to import", "249 product lines", "#D10 · Exotic King Smoke Shop LLC",
		"$1,118.29", "Oct 29, 2026", "54 product lines, 269 items", "Invoice sent", "Customer found by company", "54 of 54 product lines matched",
		"Customers to decide (3)", "Products not found")
	if n := count(`SELECT count(*) FROM imported_orders`); n != 0 {
		t.Fatal("checking saved an order")
	}
	form := url.Values{"kind": {"draft"}, "list": {listOf(s)}}
	// The same import four times at once.
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			rec := post(owner, handlers.ImportedOrdersPath+"/import/commit", form)
			if rec.Code != http.StatusSeeOther && rec.Code != http.StatusOK {
				t.Errorf("import: %d %.200s", rec.Code, rec.Body.String())
			}
		})
	}
	wg.Wait()
	same("after the import")
	if a, b := count(`SELECT count(*) FROM imported_orders WHERE workspace_id = $1`, ws), count(`SELECT count(*) FROM imported_order_lines WHERE workspace_id = $1`, ws); a != 15 || b != 249 {
		t.Fatalf("%d drafts with %d lines", a, b)
	}
	if n := count(`SELECT count(*) FROM customers WHERE workspace_id = $1 AND NOT is_walk_in`, ws); n != 4 {
		t.Errorf("%d customers, want the shop and 3 new ones", n)
	}
	var id, lines, units, total, customer int
	var date, status string
	if err := pool.QueryRow(ctx, `SELECT i.id, i.order_date::text, i.source_status, i.total_cents, i.customer_id, count(*), sum(l.quantity)
		FROM imported_orders i JOIN imported_order_lines l ON l.imported_order_id = i.id WHERE i.workspace_id = $1 AND i.number = '#D10' GROUP BY i.id`, ws).
		Scan(&id, &date, &status, &total, &customer, &lines, &units); err != nil {
		t.Fatal(err)
	}
	if date != "2026-10-29" || status != "invoice_sent" || total != 111829 || lines != 54 || units != 269 || customer != shop.ID {
		t.Errorf("#D10: %s %s %d, %d lines, %d items, customer %d", date, status, total, lines, units, customer)
	}
	page(get(owner, handlers.ImportedOrdersPath+"?done=imported&orders=15"), http.StatusOK, "15 orders imported", "Still to choose", "#D10", "Invoice sent")
	page(upload(owner, "draft", string(src)), http.StatusOK, "0 to import", "15 skipped", "already imported")
	// Nothing else counts a draft: it is in none of the pages that read orders.
	if err := customers.DeleteCustomer(ctx, ws, shop.ID); err == nil {
		t.Error("a customer with a draft was deleted")
	}

	// Review and edit: the total follows, the original stays.
	one := fmt.Sprintf("%s/%d", handlers.ImportedOrdersPath, id)
	s = page(get(owner, one), http.StatusOK, "Draft #D10", "October 29, 2026", "In Shopify: Aimam, Exotic king smoke shop", "Confirm the order", "$1,118.29")
	edit := formValues(s, `action="`+one+`"`)
	edit.Set("notes", "Leave at the back door")
	if rec := post(owner, one, edit); rec.Code != http.StatusSeeOther {
		t.Fatalf("save: %d %.300s", rec.Code, rec.Body.String())
	}
	if rec := post(owner, one, edit); rec.Code != http.StatusConflict {
		t.Errorf("an old copy of the page was saved: %d", rec.Code)
	}
	if n := count(`SELECT total_cents FROM imported_orders WHERE id = $1`, id); n != 111829 {
		t.Errorf("saving a note changed the total to %d", n)
	}
	bad := formValues(page(get(owner, one), http.StatusOK), `action="`+one+`"`)
	bad["price"][0] = "1.005"
	page(post(owner, one, bad), http.StatusUnprocessableEntity, "Enter the price of", "1.005")

	// Confirm: an open order at the agreed prices, without tax, dated as
	// chosen. Now the items leave stock, and still nothing is in the books.
	version := func() string { return fmt.Sprint(count(`SELECT version FROM imported_orders WHERE id = $1`, id)) }
	yes := url.Values{"version": {version()}, "day": {"2026-10-29"}}
	for range 4 {
		wg.Go(func() {
			if rec := post(owner, one+"/confirm", yes); rec.Code != http.StatusSeeOther && rec.Code != http.StatusConflict {
				t.Errorf("confirm: %d %.300s", rec.Code, rec.Body.String())
			}
		})
	}
	wg.Wait()
	if n := count(`SELECT count(*) FROM orders WHERE workspace_id = $1 AND status = 'open' AND total = 1118.29 AND tax = 0 AND customer_id = $2 AND order_date = '2026-10-29' AND notes LIKE '%#D10%back door%'`, ws, shop.ID); n != 1 {
		t.Errorf("%d orders from the draft, want 1", n)
	}
	if n := count(`SELECT count(*) FROM order_items i JOIN orders o ON o.id = i.order_id WHERE o.workspace_id = $1`, ws); n != 54 {
		t.Errorf("%d lines on the order", n)
	}
	if n := count(untouched["stock"], ws); n != before["stock"]-269 {
		t.Errorf("stock went down by %d, want 269", before["stock"]-n)
	}
	if n := count(untouched["invoices"], ws) + count(untouched["journals"], ws); n != 0 {
		t.Errorf("confirming a draft made %d invoices or journals", n)
	}
	page(get(owner, one), http.StatusOK, "Open ORD-0001")

	// A draft with something left to choose isn't confirmed, and can be
	// discarded and imported again.
	var open int
	if err := pool.QueryRow(ctx, `SELECT id FROM imported_orders WHERE workspace_id = $1 AND number = '#D7'`, ws).Scan(&open); err != nil {
		t.Fatal(err)
	}
	left := fmt.Sprintf("%s/%d", handlers.ImportedOrdersPath, open)
	page(get(owner, left), http.StatusOK, "shipping charge")
	page(post(owner, left+"/confirm", url.Values{"version": {"1"}, "day": {"2026-12-01"}}), http.StatusUnprocessableEntity, "isn't ready to confirm")
	if rec := post(owner, left+"/discard", url.Values{"version": {"1"}}); rec.Code != http.StatusSeeOther {
		t.Errorf("discard: %d", rec.Code)
	}
	page(upload(owner, "draft", string(src)), http.StatusOK, "1 to import", "14 skipped")

	// The tax of another draft is kept to the cent when it is confirmed,
	// after its products are added from the check page.
	const taxed = "Name,Created at,Subtotal,Taxes,Total,Status,Billing Name,Billing Company,Lineitem quantity,Lineitem name,Lineitem price,Lineitem sku,Lineitem taxable\n" +
		"#D77,2026-11-03 10:00:00 -0600,25.01,1.77,26.78,open,Aimam,Exotic king smoke shop,3,New thing,3.33,NEW-1,true\n" +
		"#D77,,,,,,,,2,Our name 1,7.51,SMP-001,true\n"
	s = page(upload(owner, "draft", taxed), http.StatusOK, "1 of 2 product lines matched", "New thing")
	form = url.Values{"kind": {"draft"}, "list": {listOf(s)}, "all_products": {"new"}}
	if rec := post(owner, handlers.ImportedOrdersPath+"/import/commit", form); !strings.Contains(rec.Header().Get("Location"), "products=1") {
		t.Fatalf("import with a new product: %d %s %.300s", rec.Code, rec.Header().Get("Location"), rec.Body.String())
	}
	if n := count(`SELECT count(*) FROM products WHERE workspace_id = $1 AND sku = 'NEW-1' AND price = 3.33 AND stock_quantity = 0`, ws); n != 1 {
		t.Errorf("the new product: %d", n)
	}
	id = count(`SELECT id FROM imported_orders WHERE workspace_id = $1 AND number = '#D77'`, ws)
	one = fmt.Sprintf("%s/%d", handlers.ImportedOrdersPath, id)
	yes = url.Values{"version": {version()}, "day": {time.Now().UTC().Format(time.DateOnly)}}
	page(get(owner, one), http.StatusOK, "1 product here has never been counted. Confirming records 3 items")
	// A product somebody counted is never topped up.
	if _, err := pool.Exec(ctx, `UPDATE products SET stock_quantity = 1 WHERE workspace_id = $1 AND sku = 'SMP-001'`, ws); err != nil {
		t.Fatal(err)
	}
	page(post(owner, one+"/confirm", yes), http.StatusUnprocessableEntity, "Not enough stock: only 1 of Our name 1")
	if n := count(`SELECT count(*) FROM stock_movements m JOIN products p ON p.id = m.product_id WHERE p.workspace_id = $1 AND p.sku = 'NEW-1'`, ws); n != 0 {
		t.Error("a refused confirmation recorded stock")
	}
	if _, err := pool.Exec(ctx, `UPDATE products SET stock_quantity = 10 WHERE workspace_id = $1 AND sku = 'SMP-001'`, ws); err != nil {
		t.Fatal(err)
	}
	if rec := post(owner, one+"/confirm", yes); rec.Code != http.StatusSeeOther {
		t.Fatalf("confirm: %d %.300s", rec.Code, rec.Body.String())
	}
	if n := count(`SELECT count(*) FROM orders o WHERE workspace_id = $1 AND total = 26.78 AND tax = 1.77 AND
		(SELECT sum(tax_cents) FROM order_items WHERE order_id = o.id) = 177 AND (SELECT sum(net_cents) FROM order_items WHERE order_id = o.id) = 2501`, ws); n != 1 {
		t.Error("the draft's tax or total changed when it was confirmed")
	}

	if n := count(`SELECT count(*) FROM products p WHERE workspace_id = $1 AND sku = 'NEW-1' AND stock_quantity = 0 AND (SELECT sum(change) FROM stock_movements WHERE product_id = p.id) = 0`, ws); n != 1 {
		t.Error("the new product doesn't end at 0")
	}

	// Past orders are a record: never confirmed, and Shopify's paid orders
	// are refused as drafts.
	const paid = "Name,Created at,Financial Status,Fulfillment Status,Total,Billing Name,Billing Company,Lineitem quantity,Lineitem name,Lineitem price\n" +
		"#1001,2025-02-03 10:00:00 -0600,paid,fulfilled,10.00,Aimam,Exotic king smoke shop,2,Our name 1,5.00\n"
	page(upload(owner, "draft", paid), http.StatusOK, "0 to import", "Import it under Past orders")
	stock := count(untouched["stock"], ws)
	s = page(upload(owner, "historical", paid), http.StatusOK, "1 to import", "Paid, Fulfilled")
	if rec := post(owner, handlers.ImportedOrdersPath+"/import/commit", url.Values{"kind": {"historical"}, "list": {listOf(s)}}); rec.Code != http.StatusSeeOther {
		t.Fatalf("past order: %d", rec.Code)
	}
	id = count(`SELECT id FROM imported_orders WHERE workspace_id = $1 AND kind = 'historical'`, ws)
	past := fmt.Sprintf("%s/%d", handlers.ImportedOrdersPath, id)
	if s := page(get(owner, past), http.StatusOK, "Past order #1001", "A record only"); strings.Contains(s, "Confirm the order") {
		t.Error("a past order offers to be confirmed")
	}
	if rec := post(owner, past+"/confirm", url.Values{"version": {"1"}, "day": {"2026-12-01"}}); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("a past order was confirmed: %d", rec.Code)
	}
	if n := count(untouched["stock"], ws); n != stock {
		t.Error("a past order moved stock")
	}

	// Found in review: adding the same customer from two drafts, twice each, adds
	// one; two people with one name stay two; an order that can't be read stays
	// in sight on every page of the import.
	const names = "Name,Created at,Status,Total,Billing Name,Billing Company,Email,Lineitem quantity,Lineitem name,Lineitem price\n" +
		"#E1,2026-11-03,open,5.00,Zed,Zed Shop,,1,Our name 1,5.00\n#E2,2026-11-04,open,5.00,Zed,Zed Shop,,1,Our name 1,5.00\n" +
		"#E3,2026-11-03,open,5.00,Jo Smith,,jo1@example.com,1,Our name 1,5.00\n#E4,2026-11-04,open,5.00,Jo Smith,,jo2@example.com,1,Our name 1,5.00\n" +
		"#E5,2026-11-04,open,5.00,Jo Smith,,jo2@example.com,1.5,Our name 1,5.00\n"
	s = page(upload(owner, "draft", names), http.StatusOK, "4 to import", "1 left out", "Customers to decide (3)", "Goes to Our name 1 (SMP-001), found by name")
	form = url.Values{"kind": {"draft"}, "list": {listOf(s)}, "left_out": {formValues(s, `action="/draft-orders/import/commit"`).Get("left_out")}}
	for _, m := range regexp.MustCompile(`name="(pick_c[0-9a-f]+)"`).FindAllStringSubmatch(s, 1) {
		form.Set(m[1], "later")
	}
	again := httptest.NewRequest(http.MethodPost, handlers.ImportedOrdersPath+"/import", strings.NewReader(form.Encode()))
	again.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	page(do(owner, again), http.StatusOK, "4 to import", "1 left out", "#E5")
	if rec := post(owner, handlers.ImportedOrdersPath+"/import/commit", form); !strings.Contains(rec.Header().Get("Location"), "fix=1") || !strings.Contains(rec.Header().Get("Location"), "customers=2") {
		t.Errorf("import: %d %s", rec.Code, rec.Header().Get("Location"))
	}
	for _, n := range []string{"#E1", "#E2"} {
		at := fmt.Sprintf("%s/%d", handlers.ImportedOrdersPath, count(`SELECT id FROM imported_orders WHERE workspace_id = $1 AND number = $2`, ws, n))
		add := formValues(page(get(owner, at), http.StatusOK), `action="`+at+`"`)
		add.Set("add_customer", "1")
		for range 3 {
			wg.Go(func() { post(owner, at, add) })
		}
		wg.Wait()
	}
	if n := count(`SELECT count(*) FROM customers WHERE workspace_id = $1 AND company = 'Zed Shop'`, ws); n != 1 {
		t.Errorf("Zed Shop was added %d times", n)
	}
	if n := count(`SELECT count(DISTINCT customer_id) FROM imported_orders WHERE workspace_id = $1 AND number IN ('#E3', '#E4')`, ws); n != 2 {
		t.Errorf("two people with one name became %d", n)
	}

	// The first of three has no contact details, the others differ: two people.
	const three = "Name,Created at,Status,Total,Billing Name,Email,Phone,Lineitem quantity,Lineitem name,Lineitem price\n" +
		"#F1,2026-11-03,open,5.00,Al Reed,,,1,Our name 1,5.00\n#F2,2026-11-04,open,5.00,Al Reed,al1@example.com,555-111-2222,1,Our name 1,5.00\n" +
		"#F3,2026-11-05,open,5.00,Al Reed,al2@example.com,555-333-4444,1,Our name 1,5.00\n"
	s = page(upload(owner, "draft", three), http.StatusOK, "3 to import", "Customers to decide (2)")
	post(owner, handlers.ImportedOrdersPath+"/import/commit", url.Values{"kind": {"draft"}, "list": {listOf(s)}})
	if n := count(`SELECT count(DISTINCT email) FROM customers WHERE workspace_id = $1 AND last_name = 'Reed' AND email <> ''`, ws); n != 2 {
		t.Errorf("two new customers with one name became %d", n)
	}

	// Rows pasted instead of a file read the same, prices in the notes too.
	paste := func(list, file string) *httptest.ResponseRecorder {
		var body bytes.Buffer
		m := multipart.NewWriter(&body)
		_ = m.WriteField("kind", "draft")
		_ = m.WriteField("list", list)
		if file != "" {
			f, _ := m.CreateFormFile("file", "x.csv")
			_, _ = f.Write([]byte(file))
		}
		_ = m.Close()
		req := httptest.NewRequest(http.MethodPost, handlers.ImportedOrdersPath+"/import", &body)
		req.Header.Set("Content-Type", m.FormDataContentType())
		return do(owner, req)
	}
	const noted = "Customer,Product,Quantity,Date,Order number,Notes\r\n" +
		"Exotic king smoke shop,Our name 1,2,2026-10-29,#G1,original unit price USD 4.55; original line total USD 9.10; original order total USD 9.10\r\n"
	page(paste(noted, ""), http.StatusOK, "1 to import", "$9.10", "Oct 29, 2026", "Customer found by company")
	page(paste(noted, noted), http.StatusUnprocessableEntity, "Send one at a time")
	page(paste("", ""), http.StatusUnprocessableEntity, "or paste its rows")

	// Another business sees and changes none of it; members can't either.
	for _, target := range []string{one, past, left} {
		if rec := get(other, target); rec.Code != http.StatusNotFound {
			t.Errorf("another business opened %s: %d", target, rec.Code)
		}
		for _, a := range []string{"", "/confirm", "/discard"} {
			if rec := post(other, target+a, url.Values{"version": {version()}, "day": {"2026-12-01"}, "date": {"2026-12-01"}}); rec.Code != http.StatusNotFound {
				t.Errorf("another business posted to %s%s: %d", target, a, rec.Code)
			}
			if rec := post(member, target+a, nil); rec.Code != http.StatusForbidden {
				t.Errorf("a member posted to %s%s: %d", target, a, rec.Code)
			}
		}
	}
	if s := page(upload(other, "draft", string(src)), http.StatusOK, "15 to import"); strings.Contains(s, "Exotic King Smoke Shop LLC") {
		t.Error("another business's customer was matched")
	}
	page(upload(owner, "draft", "a,b\n1,2\n"), http.StatusUnprocessableEntity, "isn't an order file from Shopify")
}

// formValues are the fields of the form with attr, as a browser sends them.
func formValues(page, attr string) url.Values {
	out := url.Values{}
	i := strings.Index(page, attr)
	if i < 0 {
		return out
	}
	form, _, _ := strings.Cut(page[i:], "</form>")
	attrOf := func(tag, name string) string {
		if m := regexp.MustCompile(` ` + name + `="([^"]*)"`).FindStringSubmatch(tag); m != nil {
			return m[1]
		}
		return ""
	}
	for _, tag := range regexp.MustCompile(`(?s)<input[^>]*>`).FindAllString(form, -1) {
		if attrOf(tag, "type") == "checkbox" || attrOf(tag, "name") == "" {
			continue
		}
		out.Add(attrOf(tag, "name"), attrOf(tag, "value"))
	}
	for _, m := range regexp.MustCompile(`(?s)<textarea[^>]* name="([^"]*)"[^>]*>\n?(.*?)</textarea>`).FindAllStringSubmatch(form, -1) {
		out.Add(m[1], m[2])
	}
	return out
}
