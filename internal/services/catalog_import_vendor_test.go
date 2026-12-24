package services

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"aumkeeper/internal/domain"
)

// The fixtures follow each vendor's documented export layout (see
// catalog_import_vendor.go for the sources).
func importFixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "import", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func planFixture(t *testing.T, repo *fakeProductRepo, name string) ImportPreview {
	t.Helper()
	plan, err := NewProductService(repo).PlanImport(context.Background(), 1, importFixture(t, name))
	if err != nil {
		t.Fatalf("PlanImport(%s): %v", name, err)
	}
	return plan
}

func rowBySKU(t *testing.T, plan ImportPreview, sku string) ImportRow {
	t.Helper()
	for _, r := range plan.Rows {
		if strings.EqualFold(r.SKU, sku) {
			return r
		}
	}
	t.Fatalf("no row with SKU %s in %+v", sku, plan.Rows)
	return ImportRow{}
}

func TestVendorExportDetection(t *testing.T) {
	cases := map[string]string{
		"Title,URL handle,Description,SKU,Price\n":                         SourceShopify,
		"Handle,Title,Body (HTML),Variant SKU,Variant Price\n":             SourceShopify,
		"handle,title,variant price\n":                                     SourceShopify,
		"Token,Item Name,Variation Name,SKU,Price\n":                       SourceSquare,
		"Item name,Variation name,SKU,Price\n":                             SourceSquare,
		"name,sku,barcode,price,cost,opening stock\n":                      "",
		"Product Name,Title,Price\n":                                       "", // no handle: not Shopify
		"Item Name,Price\n":                                                "", // no variation or token: not Square
		"name,sku,barcode,price,cost,opening stock,family,variant,brand\n": "",
	}
	for header, want := range cases {
		tab, err := parseImportTable([]byte(header))
		if want == "" && errors.Is(err, ErrImportFile) {
			continue // not a vendor file, and AumKeeper's columns need a name
		}
		if err != nil {
			t.Errorf("%q: %v", header, err)
			continue
		}
		if tab.source != want {
			t.Errorf("%q read as %q, want %q", header, tab.source, want)
		}
	}
}

func TestShopifyExportMapping(t *testing.T) {
	plan := planFixture(t, &fakeProductRepo{}, "shopify_products_export.csv")
	if plan.Source != SourceShopify {
		t.Fatalf("source = %q", plan.Source)
	}
	if len(plan.Rows) != 5 || plan.Create != 5 || plan.Errors != 0 {
		t.Fatalf("rows=%d create=%d errors=%d: %+v", len(plan.Rows), plan.Create, plan.Errors, plan.Rows)
	}
	// The image-only row (line 5) is left out and said so.
	lines := []int{}
	for _, r := range plan.Rows {
		lines = append(lines, r.Line)
	}
	if !slices.Equal(lines, []int{2, 3, 4, 6, 7}) {
		t.Fatalf("lines = %v", lines)
	}
	if len(plan.Notes) != 1 || !strings.Contains(plan.Notes[0], "image") {
		t.Fatalf("notes = %v", plan.Notes)
	}

	small := rowBySKU(t, plan, "TEE-S-BLK").product
	if small.Name != "Organic Cotton Tee" || small.Family != "Organic Cotton Tee" || small.Variant != "S / Black" {
		t.Fatalf("first variant = %+v", small)
	}
	if small.Price != 24 || small.Cost != 9.5 || small.StockQuantity != 10 || small.Brand != "Sample Threads" || small.Category != "T-Shirts" {
		t.Fatalf("first variant details = %+v", small)
	}
	if want := "Soft organic cotton & recycled thread.\n• Machine wash\n• Made in Texas"; small.Description != want {
		t.Fatalf("description = %q, want %q", small.Description, want)
	}
	if !slices.Equal(small.Barcodes, []string{"012345678905"}) {
		t.Fatalf("typed barcode = %v", small.Barcodes)
	}
	if r := rowBySKU(t, plan, "TEE-S-BLK"); r.Name != "Organic Cotton Tee · S / Black" {
		t.Fatalf("preview name = %q", r.Name)
	}

	// Variant rows carry the product's title, details and description.
	medium := rowBySKU(t, plan, "TEE-M-BLK").product
	if medium.Name != "Organic Cotton Tee" || medium.Variant != "M / Black" || medium.Brand != "Sample Threads" || medium.Description != small.Description || medium.StockQuantity != 7 {
		t.Fatalf("second variant = %+v", medium)
	}
	if !slices.Equal(medium.Barcodes, []string{"00012345678912", "INTERNAL-77"}) {
		t.Fatalf("several barcodes = %v", medium.Barcodes)
	}
	if large := rowBySKU(t, plan, "TEE-L-BLK").product; large.Price != 26 || len(large.Barcodes) != 0 {
		t.Fatalf("third variant = %+v", large)
	}

	// "Default Title" means a product with no variants.
	mug := rowBySKU(t, plan, "MUG-CAMP").product
	if mug.Family != "" || mug.Variant != "" || mug.Name != "Enamel Camp Mug" {
		t.Fatalf("single product = %+v", mug)
	}
	if mug.Category != "Mugs" || mug.Status != domain.ProductStatusDraft || mug.Description != "Holds 12 oz. Hand wash only." {
		t.Fatalf("single product details = %+v (description %q)", mug, mug.Description)
	}
	poster := rowBySKU(t, plan, "POSTER-1").product
	if poster.Status != domain.ProductStatusArchived || len(poster.Barcodes) != 0 || poster.Description != "Plain text, no tags." {
		t.Fatalf("archived product = %+v", poster)
	}

	for _, col := range []string{"Tags", "Compare-at price", "Product image URL", "Published on online store", "SEO title"} {
		if !slices.Contains(plan.Ignored, col) {
			t.Errorf("%q should be listed as ignored: %v", col, plan.Ignored)
		}
	}
	for _, col := range []string{"Title", "URL handle", "Description", "SKU", "Barcodes", "Price", "Cost per item", "Inventory quantity", "Vendor", "Type", "Option1 value"} {
		if slices.Contains(plan.Ignored, col) {
			t.Errorf("%q is used but listed as ignored", col)
		}
	}
}

func TestShopifyExportOlderColumns(t *testing.T) {
	plan := planFixture(t, &fakeProductRepo{}, "shopify_products_export_older_columns.csv")
	if plan.Source != SourceShopify || len(plan.Rows) != 3 {
		t.Fatalf("source %q, rows %+v", plan.Source, plan.Rows)
	}
	one := rowBySKU(t, plan, "CBK-1L").product
	if one.Family != "Cold Brew Kit" || one.Variant != "1 L" || one.Price != 34 || one.StockQuantity != 6 || one.Cost != 15 {
		t.Fatalf("older layout variant = %+v", one)
	}
	if !slices.Equal(one.Barcodes, []string{"0712345678911"}) || one.Category != "Kitchen Tools & Utensils" {
		t.Fatalf("barcode %v, category %q", one.Barcodes, one.Category)
	}
	if want := "What's inside\nA 1 L jar, a filter & a scoop."; one.Description != want {
		t.Fatalf("description = %q, want %q", one.Description, want)
	}
	if two := rowBySKU(t, plan, "CBK-2L").product; two.Name != "Cold Brew Kit" || two.Variant != "2 L" || two.Description != one.Description {
		t.Fatalf("older layout second variant = %+v", two)
	}
	if bad := rowBySKU(t, plan, "FILTER-100"); bad.Outcome != ImportError || !strings.Contains(bad.Reason, "Price") {
		t.Fatalf("an unreadable price must be a row error like today: %+v", bad)
	}
	if len(plan.Notes) != 1 || !strings.HasPrefix(plan.Notes[0], "2 rows") {
		t.Fatalf("notes = %v", plan.Notes)
	}
	if !slices.Contains(plan.Ignored, "Image Src") || !slices.Contains(plan.Ignored, "Variant Grams") {
		t.Fatalf("ignored = %v", plan.Ignored)
	}
}

func TestSquareExportMapping(t *testing.T) {
	plan := planFixture(t, &fakeProductRepo{}, "square_item_library_export.csv")
	if plan.Source != SourceSquare || len(plan.Rows) != 4 || plan.Create != 4 {
		t.Fatalf("source %q: %+v", plan.Source, plan.Rows)
	}
	small := rowBySKU(t, plan, "COF-12").product
	if small.Name != "House Blend Coffee" || small.Family != "House Blend Coffee" || small.Variant != "12 oz" {
		t.Fatalf("variation = %+v", small)
	}
	if small.Price != 12.5 || small.Cost != 7.2 || small.StockQuantity != 14 || small.Category != "Coffee" || small.Description != "Medium roast, whole bean." {
		t.Fatalf("variation details = %+v", small)
	}
	if !slices.Equal(small.Barcodes, []string{"0123456789012"}) {
		t.Fatalf("GTIN = %v", small.Barcodes)
	}
	if big := rowBySKU(t, plan, "COF-32").product; big.Variant != "2 lb" || big.Price != 30 || big.StockQuantity != 3 {
		t.Fatalf("second variation = %+v", big)
	}
	// A single "Regular" variation is a product with no variants; the
	// reporting category wins over the category.
	mug := rowBySKU(t, plan, "MUG-01").product
	if mug.Family != "" || mug.Variant != "" || mug.Category != "Merch" || mug.StockQuantity != 7 {
		t.Fatalf("single variation = %+v", mug)
	}
	tea := rowBySKU(t, plan, "TEA-S").product
	if tea.Status != domain.ProductStatusArchived || tea.StockQuantity != 1 {
		t.Fatalf("archived item = %+v", tea)
	}
	if len(plan.Notes) != 1 || !strings.Contains(plan.Notes[0], "total") || !strings.Contains(plan.Notes[0], "Main Street, Airport") {
		t.Fatalf("notes = %v", plan.Notes)
	}
	for _, col := range []string{"Token", "New Quantity Main Street", "Price Main Street", "Default Vendor Name", "Tax - Sales (7%)", "Unit and Precision"} {
		if !slices.Contains(plan.Ignored, col) {
			t.Errorf("%q should be listed as ignored: %v", col, plan.Ignored)
		}
	}
	for _, col := range []string{"Item Name", "Variation Name", "SKU", "GTIN", "Price", "Current Quantity Airport", "Default Unit Cost", "Reporting Category"} {
		if slices.Contains(plan.Ignored, col) {
			t.Errorf("%q is used but listed as ignored", col)
		}
	}
}

func TestSquareExportEdgeCases(t *testing.T) {
	src := "Item Name,Variation Name,SKU,Price,Categories,Current Quantity [Shop]\n" +
		"Latte,12 oz,LAT-12,Variable,\"Drinks > Coffee, Hot\",2.5\n" +
		"Scone,Regular,SCO-1,3.25,Bakery,-2\n"
	plan, err := NewProductService(&fakeProductRepo{}).PlanImport(context.Background(), 1, []byte(src))
	if err != nil {
		t.Fatal(err)
	}
	latte := plan.Rows[0]
	// A single variation with its own name keeps it; Variable is a blank
	// price; the first of several categories is used.
	if latte.product.Variant != "12 oz" || latte.product.Price != 0 || latte.product.Category != "Drinks > Coffee" {
		t.Fatalf("latte = %+v", latte.product)
	}
	// Part units and negative stock are row errors, as in today's import.
	if latte.Outcome != ImportError || plan.Rows[1].Outcome != ImportError {
		t.Fatalf("stock errors: %+v", plan.Rows)
	}
	if !strings.Contains(plan.Notes[0], "for Shop.") {
		t.Fatalf("one location note = %v", plan.Notes)
	}
}

func TestVendorExportImportTwiceAddsNothingTwice(t *testing.T) {
	for _, name := range []string{"shopify_products_export.csv", "shopify_products_export_older_columns.csv", "square_item_library_export.csv"} {
		t.Run(name, func(t *testing.T) {
			repo := &fakeProductRepo{}
			svc := NewProductService(repo)
			src := importFixture(t, name)
			plan, err := svc.PlanImport(context.Background(), 1, src)
			if err != nil {
				t.Fatal(err)
			}
			first, err := svc.CommitImport(context.Background(), 1, src, domain.User{})
			if err != nil {
				t.Fatal(err)
			}
			if first.Created != plan.Create || first.Created == 0 {
				t.Fatalf("first commit %+v, preview %d", first, plan.Create)
			}
			second, err := svc.CommitImport(context.Background(), 1, src, domain.User{})
			if err != nil {
				t.Fatal(err)
			}
			if second.Created != 0 || second.Skipped != first.Created {
				t.Fatalf("second commit %+v after %+v", second, first)
			}
			if len(repo.created) != first.Created {
				t.Fatalf("%d products saved, want %d", len(repo.created), first.Created)
			}
			// Another workspace is not affected by the first one's catalog.
			other, err := svc.PlanImport(context.Background(), 2, src)
			if err != nil || other.Create != plan.Create {
				t.Fatalf("other workspace plan %+v %v", other, err)
			}
		})
	}
}

func TestOwnColumnsListIgnoredColumns(t *testing.T) {
	plan, err := NewProductService(&fakeProductRepo{}).PlanImport(context.Background(), 1, []byte("\xEF\xBB\xBFname,sku,colour,sku\nMug,M1,Blue,M2\n"))
	if err != nil {
		t.Fatal(err)
	}
	if plan.Source != "" || !slices.Equal(plan.Ignored, []string{"colour", "sku"}) || plan.Rows[0].SKU != "M1" {
		t.Fatalf("own columns: %+v", plan)
	}
}

func TestHTMLToText(t *testing.T) {
	cases := map[string]string{
		"":                                      "",
		"Plain &amp; simple":                    "Plain & simple",
		"5 < 10 and 10 > 5":                     "5 < 10 and 10 > 5",
		"<p>One</p><p>Two<br>Three</p>":         "One\nTwo\nThree",
		"<div>A&nbsp;&nbsp;B</div>":             "A B",
		"<ul>\n <li>x</li>\n <li>y</li>\n</ul>": "• x\n• y",
		"<style>p{color:red}</style><p>Hi</p>":  "Hi",
		"<p>Hi<!-- note --> there</p><script>alert(1)</script>": "Hi there",
		"<a href=\"/x\">Link</a> &lt;b&gt;":                     "Link <b>",
		"<p>Unclosed <b":                                        "Unclosed",
		"<table><tr><td>a</td><td>b</td></tr></table>":          "a b",
	}
	for in, want := range cases {
		if got := htmlToText(in); got != want {
			t.Errorf("htmlToText(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestShopifyBarcodes(t *testing.T) {
	cases := []struct {
		in, sku string
		want    []string
	}{
		{"", "", nil},
		{"012345678905", "", []string{"012345678905"}},
		{"gtin:00012345678905; upc:012345678905; INTERNAL-123", "", []string{"00012345678905", "012345678905", "INTERNAL-123"}},
		{`ab\;c;x\:y`, "", []string{"ab;c", "x:y"}},
		{"SKU-1; 123", "sku-1", []string{"123"}},
	}
	for _, c := range cases {
		if got := shopifyBarcodes(c.in, c.sku); !slices.Equal(got, c.want) {
			t.Errorf("shopifyBarcodes(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

// An uploaded file must not be able to tie up the server (#1315): 1 MB of
// script tags took over 30 seconds and 1 MB of unfinished tags over 6, because
// each tag rescanned the rest of the text. Read once, they take milliseconds;
// the limit leaves room for a slow machine under -race.
func TestHTMLToTextStaysFastOnHostileInput(t *testing.T) {
	const size = 1 << 20
	for name, in := range map[string]string{
		"script tags":       strings.Repeat("<script></script>", size/17),
		"open script tags":  strings.Repeat("<script>", size/8),
		"other closing":     "<script>" + strings.Repeat("</", size/2),
		"unfinished tags":   strings.Repeat("<a", size/2),
		"unfinished + text": "<b>" + strings.Repeat("<a", size/2),
		"open comments":     strings.Repeat("<!--", size/4),
	} {
		start := time.Now()
		htmlToText(in)
		if took := time.Since(start); took > 3*time.Second {
			t.Errorf("%s: %v for 1 MB", name, took)
		}
	}
	// Case and text around the block are still handled.
	if got := htmlToText("<p>Oak</p><SCRIPT>x</Script><p>\u0130 table</p>"); got != "Oak\n\u0130 table" {
		t.Errorf("got %q", got)
	}
}
