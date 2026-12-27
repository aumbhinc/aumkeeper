package services

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/export"
	"aumkeeper/internal/repository"
)

// The columns of products.csv in the data export, as exported.
const exportedColumns = "id,sku,name,brand,category,description,unit,price,wholesale_price,cost,stock_quantity,reorder_level,status,created_at,family_id,variant,manufacturer,part_number,attributes,min_age,online_published,online_price,online_pickup,online_delivery,online_shipping,online_inquiry,made_to_order,sold_out,prep_minutes"

func detailsCatalog() []domain.Product {
	return []domain.Product{
		{ID: 901, SKU: "TEA-1", Name: "GREEN TEA ORGANIC 20", Brand: "Old", Description: "Line one\r\nLine two", Category: "Drinks", Price: 2, Cost: 1, StockQuantity: 5, Status: domain.ProductStatusActive},
		{ID: 902, SKU: "00123", Name: "Mug", Price: 4, Status: domain.ProductStatusArchived},
		{ID: 903, SKU: "123456789012", Name: "Pan", Price: 9, Barcodes: []string{"012000001291"}, Status: domain.ProductStatusActive},
		{ID: 904, SKU: "=CUP", Name: "-10 Energy", Brand: "@Home", Price: 3, Status: domain.ProductStatusActive},
	}
}

func reviewDetails(t *testing.T, src string, only *bool, updates ...string) ImportReview {
	t.Helper()
	ctx := context.Background()
	file, err := readUploaded(ctx, strings.NewReader(src))
	if err != nil {
		t.Fatal(err)
	}
	m := ImportMapping{Only: only}
	for _, f := range updates {
		if m.Update == nil {
			m.Update = map[string]bool{}
		}
		m.Update[f] = true
	}
	mapping, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	s := NewProductImports(nil, NewProductService(fixedCatalog{products: detailsCatalog()}))
	r, err := s.Review(ctx, domain.ProductImport{WorkspaceID: 1, File: file, Mapping: mapping})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// The export comes back as it is, and only what is ticked and different is a
// change (#1714).
func TestImportDetailsFromTheExport(t *testing.T) {
	row := func(id, sku, name, brand, category, description, figures, status string) string {
		return strings.Join([]string{id, sku, name, brand, category, `"` + description + `"`, "each", figures, "0", status, "2026-12-24 10:00:00+00", "", "", "", "", `"{""Size"": ""20 oz""}"`, "", "false", "", "false", "false", "false", "false", "false", "false", ""}, ",") + "\n"
	}
	texts := []string{"name", "brand", "description", "category"}
	same := exportedColumns + "\n" +
		row("901", "TEA-1", "GREEN TEA ORGANIC 20", "Old", "Drinks", "Line one\nLine two", "2.00,,1.00,5", "active") +
		row("902", "00123", "Mug", "", "", "", "4.00,,0.00,0", "archived") +
		row("903", "123456789012", "Pan", "", "", "", "9.00,,0.00,0", "active") +
		row("904", "'=CUP", "-10 Energy", "'@Home", "", "", "3.00,,0.00,0", "active")
	same = strings.Replace(same, ",-10 Energy", ",'-10 Energy", 1)

	r := reviewDetails(t, same, nil)
	if r.Matched != 4 || r.Create != 0 || r.Update != 0 || r.Errors != 0 || !r.Only {
		t.Errorf("as exported, nothing ticked: %+v", r.ImportPreview)
	}
	r = reviewDetails(t, same, nil, append(texts, "price", "cost", "stock")...)
	if r.Update != 0 || r.Create != 0 || r.Errors != 0 {
		t.Errorf("as exported, everything ticked: %+v", r.ImportPreview)
	}

	edited := exportedColumns + "\n" +
		row("901", "TEA-1", "Green Tea Organic 20 oz", "", "", "", "77.00,,oops,-", "active") + // blanks change nothing
		row("902", "123", "Blue Mug", "Acme", "Kitchen", "Holds 12 oz", "4.00,,0.00,0", "archived") + // Excel dropped the zeros
		row("903", "1.23457E+11", "Frying Pan", "", "", "", "9.00,,0.00,0", "active") + // and shortened this one, so nothing confirms its ID
		row("999", "NEW-1", "Bowl", "", "", "", "1.00,,0.00,0", "active") // nobody's
	r = reviewDetails(t, edited, nil, texts...)
	if r.Update != 2 || r.Create != 0 || r.Errors != 1 || r.Skip != 1 || !strings.Contains(r.Rows[2].Reason, "shortened this SKU") {
		t.Fatalf("edited: %+v", r.ImportPreview)
	}
	want := []domain.ImportChange{
		{ProductID: 901, Name: &[2]string{"GREEN TEA ORGANIC 20", "Green Tea Organic 20 oz"}},
		{ProductID: 902, Name: &[2]string{"Mug", "Blue Mug"}, Brand: &[2]string{"", "Acme"}, Category: &[2]string{"", "Kitchen"}, Description: &[2]string{"", "Holds 12 oz"}},
	}
	for n, w := range want {
		got, _ := json.Marshal(r.Rows[n].Change)
		if w, _ := json.Marshal(w); string(got) != string(w) {
			t.Errorf("row %d changes %s, want %s", n, got, w)
		}
	}
	if x := r.Rows[3]; x.Outcome != ImportSkip || !strings.Contains(x.Reason, "No product in your catalog") {
		t.Errorf("a row that matches nothing: %+v", x)
	}
	// One tick is one field.
	if r := reviewDetails(t, edited, nil, "brand"); r.Update != 1 || r.Rows[1].Change.Name != nil || *r.Rows[1].Change.Brand != [2]string{"", "Acme"} {
		t.Errorf("only the brand: %+v", r.Rows)
	}
	// The owner can still have new products added.
	off := false
	if r := reviewDetails(t, edited, &off, "name"); r.Create != 1 || r.Rows[3].Outcome != ImportCreate {
		t.Errorf("update only is off: %+v", r.ImportPreview)
	}
}

func TestImportDetailsMatching(t *testing.T) {
	on, off := true, false
	for name, x := range map[string]struct {
		src     string
		only    *bool
		updates []string
		outcome string
		reason  string
	}{
		"the ID alone":                 {"id,name\n901,Tea\n", nil, []string{"name"}, ImportSkip, "no SKU or barcode to confirm it"},
		"the ID alone, with a price":   {"id,price\n901,99\n", nil, []string{"price"}, ImportSkip, "no SKU or barcode to confirm it"},
		"the ID, a price, empty codes": {"id,sku,upc,name,price\n901,,,Lamp,99\n", &off, []string{"price"}, ImportSkip, "no SKU or barcode to confirm it"},
		"the ID and its SKU":           {"id,sku,price\n901,TEA-1,99\n", nil, []string{"price"}, ImportUpdate, ""},
		"the ID and its barcode":       {"id,upc,price\n903,012000001291,99\n", nil, []string{"price"}, ImportUpdate, ""},
		"no name column":               {"id,sku,brand\n901,TEA-1,Acme\n", nil, []string{"brand"}, ImportUpdate, ""},
		"an unknown ID, a known SKU":   {"id,sku,name\n5,TEA-1,Tea\n", nil, []string{"name"}, ImportUpdate, ""},
		"by barcode":                   {"UPC,Name\n12000001291,Frying pan\n", nil, []string{"name"}, ImportUpdate, ""},
		"one's ID, another's SKU":      {"id,sku,name\n901,00123,Tea\n", nil, []string{"name"}, ImportError, "belong to different products"},
		"one's ID, a SKU of nobody":    {"id,sku,name\n901,ZZZ,Tea\n", nil, []string{"name"}, ImportError, "The ID in this row is that of GREEN TEA"},
		"another system's ID":          {"ID,Name\n901,Lamp\n", nil, []string{"name"}, ImportCreate, ""},
		"another system's ID and SKU":  {"id,sku,name\n901,ZZZ,Lamp\n", nil, nil, ImportCreate, ""},
		"a list without IDs adds":      {"SKU,Name\nZZZ,Lamp\n", nil, []string{"name"}, ImportCreate, ""},
		"unless it is told not to":     {"SKU,Name\nZZZ,Lamp\n", &on, []string{"name"}, ImportSkip, "No product in your catalog"},
		"with nothing ticked either":   {"SKU,Name,Price\nZZZ,Lamp,x\n", &on, nil, ImportSkip, "No product in your catalog"},
		"a name that is too long":      {"SKU,Name\nTEA-1," + strings.Repeat("a", 201) + "\n", nil, []string{"name"}, ImportError, "under 200 characters"},
		"a long name that isn't used":  {"SKU,Name,Brand\nTEA-1," + strings.Repeat("a", 201) + ",Acme\n", nil, []string{"brand"}, ImportUpdate, ""},
		"a price that isn't used":      {"SKU,Name,Price\nTEA-1,Tea,ask\n", nil, []string{"name"}, ImportUpdate, ""},
		"a price that is used":         {"SKU,Name,Price\nTEA-1,Tea,ask\n", nil, []string{"name", "price"}, ImportError, "Price must be"},
		"an ID, without anything on":   {"id,sku,name\n901,TEA-1,Tea\n", nil, nil, ImportSkip, "Choose above"},
		"a product that isn't for you": {"id,sku,name\n77,ZZZ,Tea\n", &on, []string{"name"}, ImportSkip, "No product in your catalog"},
	} {
		r := reviewDetails(t, x.src, x.only, x.updates...)
		if len(r.Rows) != 1 || r.Rows[0].Outcome != x.outcome || !strings.Contains(r.Rows[0].Reason, x.reason) {
			t.Errorf("%s: %+v", name, r.Rows)
		}
	}
}

// The founder's challenge (#1714): 2,000 products get better names, brands,
// descriptions and categories from one edited export. None is added, nothing
// else about them changes, and an undo puts all of it back.
func TestProductImportUpdatesDetailsOf2000Products(t *testing.T) {
	const many = 2000
	ctx, pool, ws, other := importTestDB(t)
	repos := repository.New(pool)
	products := NewProductService(repository.NewProductRepository(repos))
	s := NewProductImports(repository.NewProductImportRepository(repos), products)
	by := domain.User{Email: "o@example.com"}
	for _, w := range []int{ws, other} {
		if _, err := pool.Exec(ctx, `
			INSERT INTO products (workspace_id, sku, name, brand, description, category, price, wholesale_price, cost, stock_quantity, status, attributes, online_published, online_price, online_pickup)
			SELECT $1::bigint, 'SKU-' || n, left('REGISTER PRODUCT NUMBER ' || n, 20), CASE WHEN n = 1 THEN 'Kept' ELSE '' END, '', '', 1 + n % 50, 1, 0.5, n % 30,
			       CASE WHEN n % 100 = 0 THEN 'archived' ELSE 'active' END, '{"Size": "20 oz"}', n % 2 = 0, 3 + n % 50, n % 2 = 0
			FROM generate_series(1, $2::int) n`, w, many); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `
			INSERT INTO product_codes (workspace_id, product_id, kind, code)
			SELECT workspace_id, id, 'barcode', (400000000000 + row_number() OVER (ORDER BY id))::text FROM products WHERE workspace_id = $1`, w); err != nil {
			t.Fatal(err)
		}
	}
	state := func(sql string, w int) string {
		t.Helper()
		var out string
		if err := pool.QueryRow(ctx, sql, w).Scan(&out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	const (
		// Every column but the four, and when it was last saved.
		rest  = `SELECT md5(string_agg((to_jsonb(p) - '{name,brand,description,category,updated_at}'::text[])::text, '|' ORDER BY id)) FROM products p WHERE workspace_id = $1`
		four  = `SELECT md5(string_agg(jsonb_build_array(id, name, brand, description, category)::text, '|' ORDER BY id)) FROM products WHERE workspace_id = $1`
		codes = `SELECT md5(string_agg(concat_ws(' ', id, product_id, pack_id, kind, code), '|' ORDER BY id)) FROM product_codes WHERE workspace_id = $1`
		moves = `SELECT count(*)::text FROM stock_movements WHERE workspace_id = $1`
	)
	before := map[string]string{}
	for _, q := range []string{rest, four, codes, moves} {
		before[q] = state(q, ws)
	}
	neighbour := state(four, other)
	untouched := func(when string) {
		t.Helper()
		for _, q := range []string{rest, codes, moves} {
			if state(q, ws) != before[q] {
				t.Errorf("%s: something else changed: %s", when, q)
			}
		}
		if state(four, other) != neighbour {
			t.Errorf("%s: another business's products changed", when)
		}
	}

	// The real export, edited.
	var file bytes.Buffer
	list := export.NewListWriter(&file)
	if err := repository.ExportWorkspaceList(ctx, repos, ws, "products", export.Access{Owner: true}, list); err != nil {
		t.Fatal(err)
	}
	if err := list.Close(); err != nil {
		t.Fatal(err)
	}
	rows, err := csv.NewReader(strings.NewReader(strings.TrimPrefix(file.String(), "\uFEFF"))).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(rows[0], ","); got != exportedColumns {
		t.Fatalf("the export's columns are now %s", got)
	}
	col := func(name string) int { return slices.Index(rows[0], name) }
	number := func(sku string) int {
		n, err := strconv.Atoi(strings.TrimPrefix(sku, "SKU-"))
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	for _, r := range rows[1:] {
		n := number(r[col("sku")])
		r[col("name")] = fmt.Sprintf("Register product number %d, 12 oz", n)
		r[col("description")] = fmt.Sprintf("Product %d.\nSold by the can.", n)
		r[col("category")] = fmt.Sprintf("Aisle %d", n%9)
		if n > 1 { // the first one's brand is left blank in the file
			r[col("brand")] = fmt.Sprintf("Brand %d", n%40)
		} else {
			r[col("brand")] = ""
		}
		// Not ticked, so not read.
		r[col("price")], r[col("cost")], r[col("stock_quantity")] = "999.00", "998.00", "997"
		r[col("online_price")], r[col("online_published")], r[col("min_age")] = "996.00", "false", "21"
	}
	// Another business's product, and one that nobody has.
	var theirs int
	if err := pool.QueryRow(ctx, `SELECT min(id) FROM products WHERE workspace_id = $1`, other).Scan(&theirs); err != nil {
		t.Fatal(err)
	}
	for id, sku := range map[int]string{theirs: "THEIRS-1", 1 << 40: "NOBODY-1"} {
		r := slices.Clone(rows[1])
		r[col("id")], r[col("sku")], r[col("name")] = strconv.Itoa(id), sku, "Not in this catalog"
		rows = append(rows, r)
	}
	file.Reset()
	w := csv.NewWriter(&file)
	if err := w.WriteAll(rows); err != nil {
		t.Fatal(err)
	}

	id, err := s.Upload(ctx, ws, by, "products.csv", &file)
	if err != nil {
		t.Fatal(err)
	}
	ticks := map[string]bool{"name": true, "brand": true, "description": true, "category": true, ImportUpdateOnly: true}
	if err := s.SetUpdates(ctx, getImport(t, ctx, s, ws, id), ticks); err != nil {
		t.Fatal(err)
	}
	i := getImport(t, ctx, s, ws, id)
	r, err := s.Review(ctx, i)
	if err != nil {
		t.Fatal(err)
	}
	if r.Update != many || r.Create != 0 || r.Skip != 2 || r.Errors != 0 {
		t.Fatalf("%d to update, %d to add, %d skipped, %d to fix", r.Update, r.Create, r.Skip, r.Errors)
	}
	if err := s.Start(ctx, i, i.Revision, r.Digest(), false); err != nil {
		t.Fatal(err)
	}
	began := time.Now()
	work(t, ctx, s)
	if took := time.Since(began); took > time.Minute {
		t.Errorf("%d products took %v", many, took)
	}
	if i = getImport(t, ctx, s, ws, id); i.Status != domain.ImportDone || i.Updated != many || i.Created != 0 || i.Skipped != 2 {
		t.Fatalf("result: %+v", i)
	}
	untouched("after the import")
	catalog, err := products.ListProducts(ctx, ws)
	if err != nil || len(catalog) != many {
		t.Fatalf("%d products, %v", len(catalog), err)
	}
	for _, p := range catalog {
		n := number(p.SKU)
		brand := fmt.Sprintf("Brand %d", n%40)
		if n == 1 {
			brand = "Kept"
		}
		if p.Name != fmt.Sprintf("Register product number %d, 12 oz", n) || p.Brand != brand || p.Category != fmt.Sprintf("Aisle %d", n%9) || p.Description != fmt.Sprintf("Product %d.\nSold by the can.", n) {
			t.Fatalf("%s is %q, %q, %q, %q", p.SKU, p.Name, p.Brand, p.Category, p.Description)
		}
	}

	if err := s.Undo(ctx, ws, id); err != nil {
		t.Fatal(err)
	}
	work(t, ctx, s)
	if i = getImport(t, ctx, s, ws, id); i.Status != domain.ImportUndone || i.Restored != many || i.Removed != 0 {
		t.Fatalf("undo: %+v", i)
	}
	untouched("after the undo")
	if state(four, ws) != before[four] {
		t.Error("the undo didn't put every name, brand, description and category back")
	}
}

// A name edited by hand is not written over, by the import or by its undo,
// and an approval counts only for the texts that were shown.
func TestProductImportDetailsLeaveLaterEditsAlone(t *testing.T) {
	ctx, pool, ws, _ := importTestDB(t)
	repos := repository.New(pool)
	products := NewProductService(repository.NewProductRepository(repos))
	s := NewProductImports(repository.NewProductImportRepository(repos), products)
	by := domain.User{Email: "o@example.com"}
	startImport(t, ctx, s, ws, "SKU,Name,Price\nA,Tea,2\nB,Mug,4\nC,Pan,9\n")
	work(t, ctx, s)
	rename := func(sku, name string) {
		t.Helper()
		if _, err := pool.Exec(ctx, `UPDATE products SET name = $3 WHERE workspace_id = $1 AND sku = $2`, ws, sku, name); err != nil {
			t.Fatal(err)
		}
	}
	names := func() string {
		t.Helper()
		var out string
		if err := pool.QueryRow(ctx, `SELECT string_agg(name, ', ' ORDER BY sku) FROM products WHERE workspace_id = $1`, ws).Scan(&out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	id, err := s.Upload(ctx, ws, by, "names.csv", strings.NewReader("SKU,Name\nA,Green tea\nB,Blue mug\nC,Frying pan\n"))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetUpdates(ctx, getImport(t, ctx, s, ws, id), map[string]bool{"name": true, ImportUpdateOnly: true}); err != nil {
		t.Fatal(err)
	}
	// Choosing columns again keeps "update only".
	if err := s.SetColumns(ctx, ws, id, ImportMapping{Custom: true, Update: map[string]bool{"name": true}, Columns: map[string]int{"sku": 0, "name": 1, "brand": 1}}); err != nil {
		t.Fatal(err)
	}
	i := getImport(t, ctx, s, ws, id)
	r, err := s.Review(ctx, i)
	if err != nil || r.Update != 3 || !r.Only {
		t.Fatalf("%+v %v", r.ImportPreview, err)
	}
	seen := r.Digest()
	rename("A", "Tea by hand")
	if err := s.Start(ctx, i, i.Revision, seen, false); err != ErrImportStale {
		t.Fatalf("started on a name nobody saw: %v", err)
	}
	if r, err = s.Review(ctx, i); err != nil {
		t.Fatal(err)
	}
	if err := s.Start(ctx, i, i.Revision, r.Digest(), false); err != nil {
		t.Fatal(err)
	}
	rename("B", "Mug by hand")
	work(t, ctx, s)
	if got := names(); got != "Green tea, Mug by hand, Frying pan" {
		t.Errorf("after the import: %s", got)
	}
	rename("C", "Pan by hand")
	if err := s.Undo(ctx, ws, id); err != nil {
		t.Fatal(err)
	}
	work(t, ctx, s)
	if got := names(); got != "Tea by hand, Mug by hand, Pan by hand" {
		t.Errorf("after the undo: %s", got)
	}
}
