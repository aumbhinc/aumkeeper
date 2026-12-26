package main

import (
	"archive/zip"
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
	"slices"
	"strings"
	"testing"
	"time"

	"aumkeeper/api/handlers"
	"aumkeeper/db"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"

	"github.com/jackc/pgx/v5/pgxpool"
)

// fileShop is a made-up corner shop with 40 products, its staff, another
// business that sells the same things, and the real routes.
type fileShop struct {
	t                                  *testing.T
	pool                               *pgxpool.Pool
	app                                http.Handler
	owner, other, accountant, employee *browser
	ws                                 int
	ids                                []int
	signIn                             func(u domain.User, n string) *browser
	extra                              func(sku, name string, price, cost float64, barcodes ...string) int
}

func newFileShop(t *testing.T, schema string) *fileShop {
	t.Helper()
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, schema)
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	repos := repository.New(pool)
	accounts := repository.NewAccountRepository(repos)
	a, b := newAccount(t, ctx, pool, "corner@file.test"), newAccount(t, ctx, pool, "elsewhere@file.test")
	s := &fileShop{t: t, pool: pool, ws: a.Workspace.ID}
	s.app = secureHandler(buildRoutes(render.NewRenderer(loadTemplates(t), false), pool), false)
	signIn := func(u domain.User, n string) *browser {
		tok := strings.Repeat("f", 42) + n
		if err := accounts.CreateSession(ctx, u.ID, scheduleTokenHash(tok), time.Now().Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
		return &browser{t: t, app: s.app, cookies: map[string]string{handlers.SessionCookie: tok}}
	}
	s.signIn = signIn
	person := func(role string) domain.User {
		u, err := accounts.UpsertUser(ctx, role+"@corner.test")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `INSERT INTO workspace_members (workspace_id, user_id, role) VALUES ($1, $2, $3)`, s.ws, u.ID, role); err != nil {
			t.Fatal(err)
		}
		return u
	}
	s.owner, s.other, s.accountant, s.employee = signIn(a.User, "A"), signIn(b.User, "B"), signIn(person("accountant"), "C"), signIn(person("member"), "D")
	add := func(acct domain.Account, sku, name string, price, cost float64, barcodes ...string) int {
		t.Helper()
		p, err := repository.NewProductRepository(repos).Create(ctx, domain.Product{WorkspaceID: acct.Workspace.ID, SKU: sku, Name: name, Unit: "each", Price: price, Cost: cost, StockQuantity: 10, Status: domain.ProductStatusActive, Barcodes: barcodes}, acct.User)
		if err != nil {
			t.Fatal(err)
		}
		return p.ID
	}
	s.extra = func(sku, name string, price, cost float64, barcodes ...string) int {
		return add(a, sku, name, price, cost, barcodes...)
	}
	for i := range 36 {
		s.ids = append(s.ids, s.extra(fmt.Sprintf("SHOP-%02d", i), fmt.Sprintf("Snack %02d", i), 5, 2, fmt.Sprintf("0490000%05d", i)))
	}
	s.ids = append(s.ids, s.extra("SHOP-36", "Snack 36", 5, 2)) // no barcode
	add(b, "THEIRS-1", "Their product", 5, 2, "0777777777771")
	return s
}

func (s *fileShop) count(sql string, args ...any) (n int) {
	s.t.Helper()
	if err := s.pool.QueryRow(context.Background(), sql, args...).Scan(&n); err != nil {
		s.t.Fatalf("%s: %v", sql, err)
	}
	return n
}

// records counts everything a purchase could leave behind.
func (s *fileShop) records() string {
	out := ""
	for _, table := range []string{"purchase_orders", "purchase_order_lines", "stock_receipts", "stock_movements", "purchase_order_bills", "accounting_journals", "suppliers", "products", "product_packs"} {
		out += fmt.Sprintf("%s %d ", table, s.count(`SELECT count(*) FROM `+table))
	}
	return out + fmt.Sprint(s.count(`SELECT sum(stock_quantity)::int FROM products`))
}

// upload sends a file as the form does; nil sends the form without one.
func (s *fileShop) upload(br *browser, name string, file []byte, more ...string) *httptest.ResponseRecorder {
	s.t.Helper()
	var body bytes.Buffer
	m := multipart.NewWriter(&body)
	if len(more) == 0 {
		more = []string{"action", "file"}
	}
	for i := 0; i < len(more); i += 2 {
		_ = m.WriteField(more[i], more[i+1])
	}
	if file != nil {
		w, _ := m.CreateFormFile("file", name)
		_, _ = w.Write(file)
	}
	_ = m.Close()
	req := httptest.NewRequest(http.MethodPost, "https://app.test"+handlers.PurchaseBuyPath, &body)
	for k, v := range br.cookies {
		req.AddCookie(&http.Cookie{Name: k, Value: v})
	}
	req.Header.Set("Content-Type", m.FormDataContentType())
	req.Header.Set("Origin", "https://app.test")
	rec := httptest.NewRecorder()
	s.app.ServeHTTP(rec, req)
	return rec
}

func (s *fileShop) opened(name string, file []byte) string {
	s.t.Helper()
	rec := s.upload(s.owner, name, file)
	if rec.Code != http.StatusOK {
		s.t.Fatalf("%s: %d\n%s", name, rec.Code, snippet(rec.Body.String()))
	}
	return rec.Body.String()
}

func (s *fileShop) expect(what, page string, wants ...string) {
	s.t.Helper()
	page = html.UnescapeString(page)
	for _, want := range wants {
		if !strings.Contains(page, want) {
			s.t.Errorf("%s lacks %q\n%s", what, want, snippet(page))
		}
	}
}

var formRowRE = regexp.MustCompile(`(?s)<div class="pb-row">\s*<input type="hidden" name="product" value="(\d*)">.*?name="item"[^>]*? value="([^"]*)".*?name="units"[^>]*? value="([^"]*)".*?name="caseUnits"[^>]*? value="([^"]*)".*?name="cost"[^>]*? value="([^"]*)"`)

// formRows are the filled-in rows: product id, name, count, case size, cost.
func formRows(page string) (out [][]string) {
	for _, m := range formRowRE.FindAllStringSubmatch(page, -1) {
		if m[2] != "" {
			out = append(out, m[1:])
		}
	}
	return out
}

// send is the form as the owner sends it, with what is still theirs to give.
func send(page string, more ...string) url.Values {
	v := hiddenFields(page, `id="pb-form"`)
	for _, name := range []string{"product", "item", "units", "caseUnits", "cost"} {
		v.Del(name)
	}
	for _, r := range formRows(page) {
		for i, name := range []string{"product", "item", "units", "caseUnits", "cost"} {
			v.Add(name, html.UnescapeString(r[i]))
		}
	}
	for i := 0; i < len(more); i += 2 {
		v.Set(more[i], more[i+1])
	}
	return v
}

// invoice40 is a made-up wholesaler's invoice of 40 lines: 35 by the case
// that match, 2 unknown codes, a code that is another business's, one whose
// total disagrees, and one of single units.
func invoice40() [][]string {
	rows := [][]string{{"Corner Wholesale", "", "", "", "", ""}, {"Invoice #:", "CW-1760", "", "", "", ""}, {"UPC", "Description", "Cases", "Pack", "Case Cost", "Ext"}}
	for i := range 40 {
		r := []string{fmt.Sprintf("0490000%05d", i), fmt.Sprintf("SNK%02d 1OZ 12CT", i), "2", "12", "25.00", "50.00"}
		switch i {
		case 7:
			r[5] = "51.00"
		case 35:
			r[2], r[3], r[4], r[5] = "3", "1", "1.99", "5.97"
		case 38:
			r[0] = "0777777777771"
		case 39: // no code: matched by its whole name, however it is written
			r[0], r[1], r[2], r[4], r[5] = "", "snack  36", "1", "24.00", "24.00"
		}
		rows = append(rows, r)
	}
	return append(rows, []string{"", "TOTAL", "", "", "", "1830.97"})
}

func csvOf(rows [][]string) []byte {
	var b strings.Builder
	for _, r := range rows {
		b.WriteString(strings.Join(r, ",") + "\r\n")
	}
	return []byte(b.String())
}

func TestPurchaseFromAnInvoiceFile(t *testing.T) {
	s := newFileShop(t, "e2e_invoice_file")
	before := s.records()

	s.expect("the empty form", s.owner.page(handlers.PurchaseBuyPath), "Have the invoice as a file?", `accept=".csv,.xlsx"`, "Nothing is recorded until you check and confirm")
	rec := s.owner.do(http.MethodGet, handlers.PurchaseBuyExamplePath, nil)
	if rec.Code != http.StatusOK || !strings.HasPrefix(rec.Body.String(), "Barcode,Description,Cases,Units in a case,Case cost,Line total\n") {
		t.Errorf("the sample: %d %s", rec.Code, rec.Body)
	}
	s.expect("the sample sent back", s.opened("sample.csv", rec.Body.Bytes()), "None of the lines in the file could be filled in", "no active product has this code")

	page := s.opened("invoice.csv", csvOf(invoice40()))
	rows := formRows(page)
	if len(rows) != 36 {
		t.Fatalf("%d lines filled in, want 36\n%s", len(rows), snippet(page))
	}
	for i, r := range rows {
		want := []string{"", "", "2", "12", "25.00"}
		n := i
		if i >= 7 {
			n++ // line 7 is left out
		}
		switch i {
		case 34:
			want = []string{"", "", "3", "", "1.99"}
		case 35:
			n, want = 36, []string{"", "", "1", "12", "24.00"}
		}
		want[0], want[1] = itoa(s.ids[n]), fmt.Sprintf("Snack %02d (SHOP-%02d)", n, n)
		if !slices.Equal(r, want) {
			t.Errorf("row %d: %q, want %q", i, r, want)
		}
	}
	s.expect("the form", page, "36 of 40 lines from the file are filled in below, and add up to $1,729.97.", "Nothing is recorded yet",
		"Product code from “UPC”", "Description from “Description”", "How many from “Cases”", "Units in a case from “Pack”", "Cost from “Case Cost”", "Line total from “Ext”",
		"Line 11: 049000000007 SNK07 1OZ 12CT (how many: 2, cost 25.00, 12 in a case, total 51.00): 2 × $25.00 is $50.00, but its total is $51.00.",
		"Line 40: 049000000036 SNK36", "Line 41: 049000000037 SNK37", "Line 42: 0777777777771 SNK38", "no active product has this code or exactly this name",
		`name="invoice" maxlength="60" autocomplete="off" value="CW-1760"`, "The invoice number, “CW-1760”, is taken from the top of the file", `name="total" inputmode="decimal" autocomplete="off" value=""`)
	if strings.Contains(page, "Their product") || strings.Contains(page, "Aum filled this in") || strings.Contains(page, `id="pb-file"`) {
		t.Error("the form shows another business's product, Aum's words or the upload again")
	}
	if got := s.records(); got != before {
		t.Fatalf("the upload recorded %s, was %s", got, before)
	}

	// The same as a workbook, its figures stored as numbers.
	book := invoice40()
	for _, r := range book[3:43] {
		for c := 2; c < 6; c++ {
			r[c] = "#" + strings.TrimSuffix(r[c], ".00")
		}
	}
	xlsx := s.opened("invoice.xlsx", staffWorkbook(t, book))
	if got := formRows(xlsx); !slices.EqualFunc(got, rows, func(a, b []string) bool { return slices.Equal(a, b) }) {
		t.Errorf("the workbook fills in\n%q, the CSV\n%q", got, rows)
	}
	s.expect("the workbook's form", xlsx, "36 of 40 lines from the file are filled in below, and add up to $1,729.97.", "Line 11: 049000000007 SNK07", `value="CW-1760"`)

	// What was left out stays listed on every screen up to the end.
	form := send(page, "supplierName", "Corner Wholesale", "invoice", "CW-1760", "total", "1729.97", "pay", "", "action", "check")
	rec = s.owner.do(http.MethodPost, handlers.PurchaseBuyPath, form)
	if rec.Code != http.StatusBadRequest || len(formRows(rec.Body.String())) != 36 {
		t.Fatalf("without Paid or owed: %d", rec.Code)
	}
	s.expect("the form again", rec.Body.String(), "Say whether the bill is paid", "Filled in from the supplier's file", "Line 11: 049000000007")
	form.Set("pay", "owed")
	rec = s.owner.do(http.MethodPost, handlers.PurchaseBuyPath, form)
	if rec.Code != http.StatusOK {
		t.Fatalf("check: %d\n%s", rec.Code, snippet(rec.Body.String()))
	}
	check := rec.Body.String()
	s.expect("the check screen", check, "In the supplier's file, but left out when the form was filled in", "2 × $25.00 is $50.00, but its total is $51.00", "SHOP-00 · 2 cases of 12 (24 units) at $25.00 a case, $2.0833 a unit",
		"Stock 10 → 34", "SHOP-35 · 3 at $1.99 each", "A bill of $1,729.97 from Corner Wholesale, invoice CW-1760")
	for _, not := range []string{"more than the products", "less than the products", `name="ahead"`} {
		if strings.Contains(check, not) {
			t.Errorf("the check screen says %q", not)
		}
	}
	if got := s.records(); got != before {
		t.Fatalf("checking recorded %s, was %s", got, before)
	}
	confirm := hiddenFields(check, `<form method="post" action="/purchasing/buy">`)
	confirm.Set("action", "confirm")
	for i, done := range []string{"boughtOwed", "boughtDup"} {
		rec = s.owner.do(http.MethodPost, handlers.PurchaseBuyPath, confirm)
		if rec.Code != http.StatusSeeOther || !strings.HasSuffix(rec.Header().Get("Location"), "?done="+done) {
			t.Fatalf("confirm %d: %d %s\n%s", i, rec.Code, rec.Header().Get("Location"), snippet(rec.Body.String()))
		}
	}
	// 34 products by 24 units, one by 12 and one by 3; one receipt a line.
	if n := s.count(`SELECT sum(stock_quantity - 10)::int FROM products WHERE workspace_id = $1`, s.ws); n != 34*24+12+3 {
		t.Errorf("%d units arrived, want %d", n, 34*24+12+3)
	}
	for sql, want := range map[string]int{
		`SELECT count(*) FROM purchase_orders`:                                                                                              1,
		`SELECT count(*) FROM stock_receipts`:                                                                                               36,
		`SELECT count(*) FROM purchase_order_bills WHERE cents = 172997 AND ahead_cents = 0`:                                                1,
		`SELECT count(*) FROM purchase_order_bills`:                                                                                         1,
		`SELECT count(*) FROM purchase_order_lines WHERE pack_units = 12 AND unit_cost_cents IN (2500, 2400)`:                               35,
		`SELECT count(*) FROM product_packs`:                                                                                                0,
		`SELECT round(cost * 100)::int FROM products WHERE sku = 'SHOP-00'`:                                                                 206, // (10 × 2.00 + 50.00) / 34
		`SELECT count(*) FROM (SELECT journal_id FROM accounting_lines GROUP BY journal_id HAVING SUM(debit_cents) <> SUM(credit_cents)) x`: 0,
	} {
		if n := s.count(sql); n != want {
			t.Errorf("%s: %d, want %d", sql, n, want)
		}
	}
	if found, err := repository.InventoryDiscrepancies(context.Background(), s.pool, s.ws); err != nil || len(found) != 0 {
		t.Errorf("discrepancies %+v, %v", found, err)
	}
	// A supplier already on file is chosen.
	known := s.opened("known.csv", []byte("Vendor: corner wholesale,,\nUPC,Qty,Cost\n049000000001,3,2.00\n"))
	s.expect("a known supplier", known, fmt.Sprintf(`<option value="%d" selected>Corner Wholesale</option>`, s.count(`SELECT id FROM suppliers`)), "The supplier, “corner wholesale”, is taken from the top of the file")
}

// The commonest wholesale layout says neither cases nor units: the owner does
// (#1760), and only where the file is silent.
func TestInvoiceFileQuantityCounts(t *testing.T) {
	s := newFileShop(t, "e2e_invoice_file_counts")
	keg := s.extra("KEG", "Root beer keg", 60, 20, "0333333333336")
	stock := func(id int) int { return s.count(`SELECT stock_quantity FROM products WHERE id = $1`, id) }
	with := func(counts, csv string) string {
		t.Helper()
		rec := s.upload(s.owner, "qty.csv", []byte(csv), "action", "file", "counts", counts)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: %d\n%s", counts, rec.Code, snippet(rec.Body.String()))
		}
		return rec.Body.String()
	}
	rowsAre := func(what, page string, want ...[]string) {
		t.Helper()
		if got := formRows(page); !slices.EqualFunc(got, want, func(a, b []string) bool { return slices.Equal(a, b) }) {
			t.Errorf("%s fills in %q, want %q", what, got, want)
		}
	}
	kegRow := func(units, size, cost string) []string {
		return []string{itoa(keg), "Root beer keg (KEG)", units, size, cost}
	}
	confirm := func(page, invoice, total, said string, wants ...string) {
		t.Helper()
		rec := s.owner.do(http.MethodPost, handlers.PurchaseBuyPath, send(page, "supplierName", "Corner Wholesale", "invoice", invoice, "total", total, "pay", "owed", "action", "check"))
		if rec.Code != http.StatusOK {
			t.Fatalf("check %s: %d\n%s", invoice, rec.Code, snippet(rec.Body.String()))
		}
		s.expect("the check screen of "+invoice, rec.Body.String(), append(wants, said)...)
		v := hiddenFields(rec.Body.String(), `<form method="post" action="/purchasing/buy">`)
		v.Set("action", "edit")
		back := s.owner.do(http.MethodPost, handlers.PurchaseBuyPath, v)
		s.expect("back from "+invoice, back.Body.String(), said)
		v.Set("action", "confirm")
		if rec = s.owner.do(http.MethodPost, handlers.PurchaseBuyPath, v); rec.Code != http.StatusSeeOther {
			t.Fatalf("confirm %s: %d\n%s", invoice, rec.Code, snippet(rec.Body.String()))
		}
	}
	const saidFile, saidCases, saidUnits = "What the quantity counts was read only from what the file says.", "You said the quantity counts cases.", "You said the quantity counts single units."
	const one = "UPC,Qty,Pack,Cost,Total\n0333333333336,2,12,25.00,50.00\n"
	before := s.records()

	page := with("file", one)
	rowsAre("what the file says", page)
	s.expect("what the file says", page, "1 line is left out because the file doesn't say whether its quantity or cost is for cases or single units.", "Choose what the quantity counts below, and choose the file again. Cases would fill in 1 more, single units 1 more.",
		"whether 2 means cases or single units", saidFile, `id="pb-file"`, "Choose the file again")
	if got := formRows(s.opened("old page.csv", []byte(one))); len(got) != 0 {
		t.Errorf("a form without the choice fills in %q", got)
	}
	for _, bad := range []string{"dozens", "Cases", "<script>"} {
		rec := s.upload(s.owner, "qty.csv", []byte(one), "action", "file", "counts", bad)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "Say what the quantity in the file counts") || len(formRows(rec.Body.String())) != 0 {
			t.Errorf("a choice of %q: %d", bad, rec.Code)
		}
	}
	cases, units := with("cases", one), with("units", one)
	rowsAre("cases", cases, kegRow("2", "12", "25.00"))
	rowsAre("single units", units, kegRow("2", "", "25.00"))
	s.expect("cases", cases, saidCases)
	s.expect("single units", units, saidUnits)
	if strings.Contains(cases, `id="pb-undecided"`) || strings.Contains(cases, `id="pb-file"`) {
		t.Error("the choice is asked for again")
	}
	if got := s.records(); got != before {
		t.Fatalf("the uploads recorded %s, was %s", got, before)
	}
	confirm(cases, "Q-1", "50.00", saidCases, "KEG · 2 cases of 12 (24 units) at $25.00 a case", "Stock 10 → 34")
	if n := s.count(`SELECT count(*) FROM purchase_order_bills WHERE cents = 5000 AND ahead_cents = 0`); stock(keg) != 34 || n != 1 {
		t.Errorf("as cases: stock %d, %d bills of $50.00", stock(keg), n)
	}
	confirm(units, "Q-2", "50.00", saidUnits, "KEG · 2 at $25.00 each", "Stock 34 → 36")
	if stock(keg) != 36 {
		t.Errorf("as single units: stock %d, want 36", stock(keg))
	}

	// What the choice settled: the quantity, the cost, both or nothing.
	const usedQuantity, usedCost, unused = "That was used for lines where the file doesn't say what the quantity counts.", "So the cost was read as the cost of one case on lines where the file doesn't say what it is for.", "No line filled in needed it."
	for i, c := range []struct {
		csv, total string
		says, not  []string
	}{
		{"UPC,Qty,Pack,Cost,Total\n0333333333336,2,12,2.50,5.00\n", "5.00", []string{usedQuantity}, []string{usedCost, unused}},
		{"UPC,Cases,Pack,Cost\n0333333333336,2,12,2.50\n", "5.00", []string{usedCost}, []string{usedQuantity, unused}},
		{"UPC,Qty,Pack,Cost\n0333333333336,2,12,2.50\n", "5.00", []string{usedQuantity, usedCost}, []string{unused}},
		{"UPC,Cases,Pack,Case cost\n0333333333336,2,12,2.50\n", "5.00", []string{unused}, []string{usedQuantity, usedCost}},
	} {
		page := with("cases", c.csv)
		rec := s.owner.do(http.MethodPost, handlers.PurchaseBuyPath, send(page, "supplierName", "Corner Wholesale", "invoice", fmt.Sprintf("S-%d", i), "total", c.total, "pay", "owed", "action", "check"))
		if rec.Code != http.StatusOK {
			t.Fatalf("check %q: %d", c.csv, rec.Code)
		}
		for screen, body := range map[string]string{"the form": page, "the check screen": rec.Body.String()} {
			s.expect(screen+" of "+c.csv, body, append(c.says, saidCases)...)
			for _, not := range c.not {
				if strings.Contains(html.UnescapeString(body), not) {
					t.Errorf("%s of %q says %q", screen, c.csv, not)
				}
			}
		}
	}

	// Some lines the file decides, whatever the owner says, and some not.
	const mixed = "UPC,Description,Qty,UOM,Pack,Cost,Total\n" +
		"0333333333336,silent,2,,12,25.00,50.00\n" +
		"049000000001,one unit's cost,2,,12,2.10,50.40\n" +
		"049000000002,cell says units,24,EA,12,2.00,48.00\n" +
		"049000000003,cell says cases,2,CS,12,25.00,50.00\n" +
		"049000000004,no case size,3,,,2.00,6.00\n" +
		"049000000005,wrong total,2,,12,25.00,49.00\n" +
		"049000000006,units but no total,24,EA,12,2.00,\n" +
		"049000000007,cases but no total,2,CS,12,25.00,\n"
	row := func(n int, units, size, cost string) []string {
		return []string{itoa(s.ids[n]), fmt.Sprintf("Snack %02d (SHOP-%02d)", n, n), units, size, cost}
	}
	decided := [][]string{row(1, "2", "12", "25.20"), row(2, "24", "", "2.00"), row(3, "2", "12", "25.00")}
	page = with("file", mixed)
	rowsAre("mixed, what the file says", page, append(slices.Clone(decided), row(4, "3", "", "2.00"))...)
	s.expect("mixed, what the file says", page, "3 lines are left out because", "Cases would fill in 2 more, single units 2 more.", "but its total is $49.00")
	page = with("cases", mixed)
	rowsAre("mixed, cases", page, append(append([][]string{kegRow("2", "12", "25.00")}, decided...), row(7, "2", "12", "25.00"))...)
	s.expect("mixed, cases", page, "you said the quantity counts cases, but the file doesn't say how many units are in this one", "you said the quantity counts cases, but the file says single units", "but its total is $49.00")
	page = with("units", mixed)
	rowsAre("mixed, single units", page, append(append([][]string{kegRow("2", "", "25.00")}, decided...), row(4, "3", "", "2.00"), row(6, "24", "", "2.00"))...)
	s.expect("mixed, single units", page, "you said the quantity counts single units, but the file says cases", "but its total is $49.00")
}

// The files of the review of #1761, through the route under each choice. The
// products have no selling price, so nothing but the rule keeps a line out.
func TestInvoiceFileReview(t *testing.T) {
	s := newFileShop(t, "e2e_invoice_file_review")
	a, b := s.extra("FLOUR", "Flour", 0, 2, "0555555555551"), s.extra("SUGAR", "Sugar", 0, 2, "0666666666661")
	flour := func(units, size, cost string) []string { return []string{itoa(a), "Flour (FLOUR)", units, size, cost} }
	sugar := func(units, size, cost string) []string { return []string{itoa(b), "Sugar (SUGAR)", units, size, cost} }
	type rows = [][]string
	const eitherCost = "without a line total, its unit cost may be for a case or for a single unit"
	for _, c := range []struct {
		name, csv          string
		file, cases, units rows
		say                [3]string // by choice: file, cases, units
		hint               bool
	}{
		{"1: a case's cost and a silent quantity", "UPC,Qty,Pack,Case cost\n0666666666661,24,12,25.00\n", nil, rows{sugar("24", "12", "25.00")}, nil,
			[3]string{"whether 24 means cases or single units", "You said the quantity counts cases.", "you said the quantity counts single units, but its cost is for a case"}, true},
		{"1: for nothing", "UPC,Qty,Pack,Case cost\n0666666666661,24,12,0.00\n", nil, rows{sugar("24", "12", "0.00")}, nil,
			[3]string{"whether 24 means cases or single units", "", "you said the quantity counts single units, but its cost is for a case"}, true},
		{"2: cases at a unit price", "UPC,Cases,Pack,Unit price\n0555555555551,2,12,25.00\n", nil, nil, nil, [3]string{eitherCost, eitherCost, eitherCost}, false},
		{"2: a CS cell", "UPC,Qty,UOM,Pack,Unit price\n0555555555551,2,CS,12,25.00\n", nil, nil, nil, [3]string{eitherCost, eitherCost, eitherCost}, false},
		{"3: CA", "UPC,Qty,UOM,Price,Ext\n0555555555551,2,CA,25.00,50.00\n", nil, nil, nil, [3]string{"how many units are in one", "how many units are in one", "how many units are in one"}, false},
		{"3: CT", "UPC,Qty,UOM,Pack,Price,Ext\n0555555555551,2,CT,12,25.00,50.00\n", nil, nil, nil, [3]string{"in “CT”, a unit we don't know", "in “CT”, a unit we don't know", "in “CT”, a unit we don't know"}, false},
		{"4: back ordered", "UPC,Qty,Back Ordered,Price\n0555555555551,5,2,2.00\n", nil, nil, nil, [3]string{"“2” under “Back Ordered”", "“2” under “Back Ordered”", "“2” under “Back Ordered”"}, false},
		{"5: below the total", "UPC,Description,Units,Cost,Ext\n0555555555551,a,2,2.00,4.00\n,TOTAL,,,4.00\nBACK ORDERED - NOT SHIPPED,,,,\n0666666666661,b,5,2.00,10.00\n",
			rows{flour("2", "", "2.00")}, rows{flour("2", "", "2.00")}, rows{flour("2", "", "2.00")}, [3]string{"Line 5: 0666666666661 b (how many: 5, cost 2.00, total 10.00): it comes after the total on line 3", "Line 4: BACK ORDERED", "after the total"}, false},
		{"5: the same product below the total", "UPC,Units,Cost\n0555555555551,2,2.00\nTotal,,\n0555555555551,5,2.00\n",
			rows{flour("2", "", "2.00")}, rows{flour("2", "", "2.00")}, rows{flour("2", "", "2.00")}, [3]string{"after the total", "after the total", "after the total"}, false},
		{"6: Rate and Net", "Name,Qty,Rate,Net\nFlour,12,2.50,27.00\n", nil, nil, nil, [3]string{"12 × $2.50 is $30.00, but its total is $27.00", "but its total is $27.00", "but its total is $27.00"}, false},
		{"7: twice", "UPC,Units,Cost\n0555555555551,2,2.00\n0666666666661,1,2.00\n0555555555551,3,2.10\n",
			rows{sugar("1", "", "2.00")}, rows{sugar("1", "", "2.00")}, rows{sugar("1", "", "2.00")}, [3]string{"Line 2: 0555555555551 (how many: 2, cost 2.00): Flour is on lines 2, 4 of the file", "Line 4: 0555555555551", "Put them on one line"}, false},
		{"7: twice, one with a wrong total and one undecided", "UPC,Qty,Pack,Cost,Total\n0555555555551,2,,2.00,5.00\nFLOUR,2,12,25.00,50.00\n", nil, nil, nil,
			[3]string{"but its total is $5.00. Flour is on lines 2, 3 of the file", "Flour is on lines 2, 3", "Flour is on lines 2, 3"}, false},
		{"10: a discount", "UPC,Units,Discount,Price\n0555555555551,12,10%,2.50\n", nil, nil, nil, [3]string{"shows a discount or deposit on it (“10%” under “Discount”)", "a discount", "a discount"}, false},
		{"A: a discount off the total", "Name,Qty,Rate,Amount,Discount,Net Amount\nFlour,12,2.50,30.00,3.00,27.00\n", nil, nil, nil,
			[3]string{"(“3.00” under “Discount”), and its cost may be from before that. Enter it by hand at what was paid", "Nothing under “Discount” was taken off a cost", "Net total from “Net Amount”"}, false},
		{"A: a cost that is already net", "Name,Units,Rate,Discount,Net Amount\nFlour,12,2.25,3.00,27.00\n", rows{flour("12", "", "2.25")}, rows{flour("12", "", "2.25")}, rows{flour("12", "", "2.25")},
			[3]string{"$27.00", "$27.00", "$27.00"}, false},
		{"A: two totals", "Name,Qty,Rate,Amount,Net\nFlour,12,2.50,30.00,27.00\n", nil, nil, nil, [3]string{"two columns disagree on the line's total", "two columns disagree", "two columns disagree"}, false},
		{"B: BO", "UPC,Qty,BO,Price\n0555555555551,5,2,2.00\n", nil, nil, nil, [3]string{"“2” under “BO”", "“2” under “BO”", "“2” under “BO”"}, false},
	} {
		for i, counts := range []string{"file", "cases", "units"} {
			rec := s.upload(s.owner, "review.csv", []byte(c.csv), "action", "file", "counts", counts)
			page := html.UnescapeString(rec.Body.String())
			want := []rows{c.file, c.cases, c.units}[i]
			if got := formRows(rec.Body.String()); rec.Code != http.StatusOK || !slices.EqualFunc(got, want, func(a, b []string) bool { return slices.Equal(a, b) }) {
				t.Errorf("%s, %s: %d fills in %q, want %q", c.name, counts, rec.Code, got, want)
			}
			if !strings.Contains(page, c.say[i]) {
				t.Errorf("%s, %s lacks %q\n%s", c.name, counts, c.say[i], snippet(page))
			}
			if hint := strings.Contains(page, `id="pb-undecided"`); hint != (c.hint && i == 0) {
				t.Errorf("%s, %s: the hint is shown: %v", c.name, counts, hint)
			}
		}
	}
	rec := s.upload(s.owner, "long.csv", []byte("UPC,Qty,Cost\n"+strings.Repeat("0555555555551,1,2.00\n", 10_100)))
	if page := rec.Body.String(); rec.Code != http.StatusUnprocessableEntity || !strings.Contains(page, "This file has more than 10,000 lines") || strings.Contains(page, "10,000 products") {
		t.Errorf("a file of 10,100 lines: %d\n%s", rec.Code, snippet(page))
	}

	// As invoices are headed in Nepal, in a business that keeps rupees.
	ctx := context.Background()
	nepal := newAccount(t, ctx, s.pool, "nepal@file.test")
	if _, err := s.pool.Exec(ctx, `UPDATE workspaces SET currency = 'NPR' WHERE id = $1`, nepal.Workspace.ID); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"Wai Wai", "Oil"} {
		if _, err := repository.NewProductRepository(repository.New(s.pool)).Create(ctx, domain.Product{WorkspaceID: nepal.Workspace.ID, SKU: "NP-" + name[:1], Name: name, Unit: "each", Status: domain.ProductStatusActive}, nepal.User); err != nil {
			t.Fatal(err)
		}
	}
	rupees := s.signIn(nepal.User, "N")
	rec = s.upload(rupees, "nepal.csv", []byte("Particulars,Qty,Rate,Amount\nWai Wai,20,Rs 25.00,Rs. 500\nOil,2,\"1,250.50\",\"2,501.00\"\nTotal,,,\"3,001.00\"\n"))
	var got []string
	for _, r := range formRows(rec.Body.String()) {
		got = append(got, strings.Join(r[1:], "|"))
	}
	if want := []string{"Wai Wai (NP-W)|20||25.00", "Oil (NP-O)|2||1250.50"}; !slices.Equal(got, want) {
		t.Errorf("a rupee invoice: %d fills in %q, want %q", rec.Code, got, want)
	}
	s.expect("a rupee invoice", rec.Body.String(), "2 of 2 lines from the file are filled in below, and add up to Rs 3,001.00.", "Description from “Particulars”", "Cost from “Rate”", "Line total from “Amount”")
	rec = s.upload(rupees, "nepal net.csv", []byte("Particulars,Qty,Rate,Amount,Discount,Net Amount\nWai Wai,20,Rs 25.00,Rs 500.00,Rs 50.00,Rs 450.00\nOil,2,100,200,0,200\n"))
	if got := formRows(rec.Body.String()); len(got) != 1 || got[0][1] != "Oil (NP-O)" {
		t.Errorf("a discounted rupee line fills in %q", got)
	}
	s.expect("a discounted rupee line", rec.Body.String(), "(“Rs 50.00” under “Discount”), and its cost may be from before that")
}

func TestInvoiceFileMatching(t *testing.T) {
	s := newFileShop(t, "e2e_invoice_file_match")
	twin1, twin2 := s.extra("TWIN-1", "Twin bar", 5, 2), s.extra("TWIN-2", "Twin bar", 5, 2)
	_, _ = twin1, twin2
	gone := s.extra("GONE", "Old candy", 5, 2, "0111111111117")
	if _, err := s.pool.Exec(context.Background(), `UPDATE products SET status = 'archived' WHERE id = $1`, gone); err != nil {
		t.Fatal(err)
	}
	packed := s.extra("PACKED", "Canned tea", 5, 2, "0222222222224")
	if _, err := repository.NewProductRepository(repository.New(s.pool)).SavePack(context.Background(), s.ws, packed, domain.Pack{Name: "Case of 12", Units: 12, Price: 50, Barcodes: []string{"1222222222221"}, Active: true}, domain.User{}, "Pack added"); err != nil {
		t.Fatal(err)
	}
	page := s.opened("lines.csv", []byte(strings.Join([]string{"Item #,Description,UPC,Qty,UOM,Pack,Price,Amount",
		"shop-01,anything,,3,EA,,2.00,6.00",     // by SKU, whatever its case
		",Twin bar,,3,EA,,2.00,6.00",            // two products of that name
		"SHOP-02,,049000000003,3,EA,,2.00,6.00", // two codes, two products
		",Snack,,3,EA,,2.00,6.00",               // part of a name
		",Snack 04 party size,,3,EA,,2.00,6.00", // more than a name
		",See SHOP-05,,3,EA,,2.00,6.00",         // a code inside the description
		",,0111111111117,3,EA,,2.00,6.00",       // archived
		",,0777777777771,3,EA,,2.00,6.00",       // another business's barcode
		"THEIRS-1,,,3,EA,,2.00,6.00",            // and its SKU
		",Their product,,3,EA,,2.00,6.00",       // and its name
		"SHOP-06,,,2,,,25.00,50.00",             // a case read as a unit
		"SHOP-07,,,2,,12,25.00,50.00",           // cases or units: not said
	}, "\n")))
	want := [][]string{{itoa(s.ids[1]), "Snack 01 (SHOP-01)", "3", "", "2.00"}}
	if got := formRows(page); !slices.EqualFunc(got, want, func(a, b []string) bool { return slices.Equal(a, b) }) {
		t.Errorf("filled in %q, want %q", got, want)
	}
	s.expect("the lines left out", page, "1 of 12 lines from the file is filled in below, and adds up to $6.00.", "fits more than one of your products, such as Twin bar (TWIN-1) and Twin bar (TWIN-2)", "such as Snack 02 (SHOP-02) and Snack 03 (SHOP-03)",
		"Line 5: Snack (", "Line 6: Snack 04 party size (", "Line 7: See SHOP-05 (", "Line 8: 0111111111117 (", "Line 9: 0777777777771 (", "Line 10: THEIRS-1 (", "Line 11: Their product (",
		"Line 12: SHOP-06 (how many: 2, cost 25.00, total 50.00): its cost isn't below your selling price",
		"Line 13: SHOP-07", "whether 2 means cases or single units", "Counted in from “UOM”")
	// A case's own barcode: on single units, on another case, and on that case
	// by the file's word.
	for line, want := range map[string]string{
		"2,EA,,2.00,4.00":     "its code is for your Case of 12 of 12 units, but the file doesn't count it by that pack",
		"2,CS,24,40.00,80.00": "its code is for your Case of 12 of 12 units",
		"2,CS,12,25.00,50.00": "",
	} {
		page := s.opened("case.csv", []byte("UPC,Qty,UOM,Pack,Price,Amount\n1222222222221,"+line+"\n"))
		if want != "" {
			s.expect(line, page, want)
		}
		if got := formRows(page); (want == "") != (len(got) == 1 && slices.Equal(got[0], []string{itoa(packed), "Canned tea (PACKED)", "2", "12", "25.00"})) {
			t.Errorf("%s fills in %q", line, got)
		}
	}

	// The other business finds only its own, with the same file.
	theirs := []byte("UPC,Qty,Cost\n0777777777771,3,2.00\n049000000001,3,2.00\n")
	rec := s.upload(s.other, "theirs.csv", theirs)
	if got := formRows(rec.Body.String()); rec.Code != http.StatusOK || len(got) != 1 || got[0][1] != "Their product (THEIRS-1)" || strings.Contains(rec.Body.String(), "Snack") {
		t.Errorf("the other business: %d %q", rec.Code, got)
	}
	// Who may, and into which business.
	before := s.records()
	for who, br := range map[string]*browser{"an accountant": s.accountant, "a member": s.employee} {
		if rec := s.upload(br, "x.csv", theirs); rec.Code != http.StatusForbidden || strings.Contains(rec.Body.String(), "Snack") {
			t.Errorf("%s: %d", who, rec.Code)
		}
		if rec := br.do(http.MethodGet, handlers.PurchaseBuyExamplePath, nil); rec.Code != http.StatusForbidden {
			t.Errorf("%s downloads the sample: %d", who, rec.Code)
		}
	}
	if rec := s.upload(&browser{t: t, app: s.app, cookies: map[string]string{}}, "x.csv", theirs); rec.Code == http.StatusOK {
		t.Error("a signed-out visitor uploaded a file")
	}
	if rec := s.upload(s.other, "x.csv", theirs, "action", "file", render.BusinessField, itoa(s.ws)); rec.Code != http.StatusConflict || strings.Contains(rec.Body.String(), "Snack") {
		t.Errorf("another business's form: %d", rec.Code)
	}
	if got := s.records(); got != before {
		t.Errorf("recorded %s, was %s", got, before)
	}
}

// hostileWorkbook zips parts as they are.
func hostileWorkbook(t *testing.T, parts map[string]string) []byte {
	t.Helper()
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	for name, body := range parts {
		w, err := z.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestHostileInvoiceFiles(t *testing.T) {
	s := newFileShop(t, "e2e_invoice_file_hostile")
	before := s.records()
	bomb := func(sheet string) []byte {
		return hostileWorkbook(t, map[string]string{"xl/worksheets/sheet1.xml": sheet})
	}
	for name, c := range map[string]struct {
		file   []byte
		status int
		want   string
	}{
		"no file":            {nil, 400, "Choose the invoice's CSV or Excel file first"},
		"an empty file":      {[]byte{}, 422, "the file is empty"},
		"a picture":          {[]byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR"), 422, "does not look like a spreadsheet"},
		"a PDF":              {[]byte("%PDF-1.7"), 422, "this is a PDF"},
		"an old workbook":    {[]byte("\xD0\xCF\x11\xE0"), 422, "older Excel file"},
		"a broken workbook":  {[]byte("PK\x03\x04 not a workbook"), 422, "could not be opened"},
		"a bit too large":    {bytes.Repeat([]byte("a"), services.MaxListBytes+1), 413, "larger than 2 MB"},
		"much too large":     {bytes.Repeat([]byte("a"), 5<<20), 413, "larger than 2 MB"},
		"a zip bomb":         {bomb("<worksheet><sheetData>" + strings.Repeat(`<row><c><v>1</v></c></row>`, 1_500_000) + "</sheetData></worksheet>"), 422, "more than 10,000 lines"},
		"deep nesting":       {bomb("<worksheet><sheetData>" + strings.Repeat("<a>", 1_000_000)), 422, "can't be used"},
		"one endless tag":    {bomb("<worksheet><sheetData><row " + strings.Repeat(`a="" `, 1_000_000) + "/></sheetData></worksheet>"), 422, "can't be used"},
		"no quantity":        {[]byte("UPC,Cost\n049000000001,2.00\n"), 422, "which column says how many arrived"},
		"no cost":            {[]byte("UPC,Qty\n049000000001,2\n"), 422, "which column says the cost"},
		"201 lines":          {[]byte("UPC,Qty,Cost\n" + strings.Repeat("049000000001,1,2.00\n", 201)), 422, "201 lines, and one purchase can have at most 200"},
		"scripts as heading": {[]byte("UPC,<script>alert(1)</script>,Qty,Units,Cost\n1,1,1,1,1\n"), 422, "More than one column"},
	} {
		rec := s.upload(s.owner, "x.xlsx", c.file)
		page := html.UnescapeString(rec.Body.String())
		if rec.Code != c.status || !strings.Contains(page, c.want) || len(formRows(rec.Body.String())) != 0 || !strings.Contains(page, `id="pb-file"`) {
			t.Errorf("%s: %d, want %d with %q\n%s", name, rec.Code, c.status, c.want, snippet(page))
		}
	}
	if rec := s.upload(s.owner, "x.csv", []byte("a"), "action", "confirm"); rec.Code != http.StatusBadRequest {
		t.Errorf("another action with a file: %d", rec.Code)
	}

	// Whatever the cells say is text on the page, and stays text when the
	// form comes back.
	const evil = `</form><script>alert(1)</script>`
	csv := "Vendor:,\"" + evil + "\",,,\nInvoice #:,\"9\"\"><img src=x onerror=alert(2)>\",,,\nUPC,Description,<b>Extra</b>,Qty,Cost\n" +
		`="049000000001",=HYPERLINK(1),x,3,2.00` + "\n" +
		`"=HYPERLINK(""http://evil.test"",""Pay"")","` + evil + `",x,3,2.00` + "\n" +
		`@SUM(1),+cmd|' /C calc'!A0,x,"<i>3</i>","'""><svg onload=alert(3)>"` + "\n"
	for page, screens := s.opened("evil.csv", []byte(csv)), 0; screens < 2; screens++ {
		if rows := formRows(page); len(rows) != 1 || rows[0][1] != "Snack 01 (SHOP-01)" {
			t.Errorf("filled in %q", rows)
		}
		for _, raw := range []string{"<script>alert", "<img src=x", "<svg onload", "</form><script", "<b>Extra", "<i>3"} {
			if strings.Contains(page, raw) {
				t.Errorf("screen %d has %q unescaped", screens, raw)
			}
		}
		s.expect("a hostile file", page, evil, `=HYPERLINK("http://evil.test"`, "@SUM(1)", "+cmd|' /C calc'!A0")
		rec := s.owner.do(http.MethodPost, handlers.PurchaseBuyPath, send(page, "supplierName", evil, "invoice", "9", "total", "", "pay", "owed", "action", "check"))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("without a total: %d", rec.Code)
		}
		page = rec.Body.String()
	}

	// 200 long lines left out still go through the form.
	long := strings.Repeat("ने", 200)
	page := s.opened("long.csv", []byte("Description,Qty,Cost\nSnack 01,3,2.00\n"+strings.Repeat(long+",3,2.00\n", 199)))
	rec := s.owner.do(http.MethodPost, handlers.PurchaseBuyPath, send(page, "supplierName", "Long Lines", "total", "6.00", "pay", "owed", "action", "check"))
	if rec.Code != http.StatusOK || strings.Count(rec.Body.String(), `name="left"`) != 199 {
		t.Errorf("200 long lines: %d, %d left out", rec.Code, strings.Count(rec.Body.String(), `name="left"`))
	}
	if got := s.records(); got != before {
		t.Errorf("recorded %s, was %s", got, before)
	}
}
