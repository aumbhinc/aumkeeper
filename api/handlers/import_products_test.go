package handlers

import (
	"bytes"
	"context"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"

	"github.com/jackc/pgx/v5/pgxpool"
)

func TestImportSampleCSV(t *testing.T) {
	h := NewImportProductsHandler(featureRenderer(t), nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/products/import/sample.csv", nil))
	if rec.Code != http.StatusOK || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/csv") {
		t.Fatalf("status %d, type %q", rec.Code, rec.Header().Get("Content-Type"))
	}
	if !strings.HasPrefix(rec.Body.String(), "name,sku,barcode,price,cost,opening stock") {
		t.Fatalf("sample header: %q", rec.Body.String())
	}
}

func TestImportFormAndMissingService(t *testing.T) {
	h := NewImportProductsHandler(featureRenderer(t), nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/products/import", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `type="file"`) {
		t.Fatalf("form: status %d", rec.Code)
	}
	// Without a catalog service, previewing and committing are refused, not crashed.
	for _, path := range []string{"/products/import", "/products/import/commit"} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, path, strings.NewReader("")))
		if rec.Code != http.StatusServiceUnavailable {
			t.Errorf("%s without a service: status %d", path, rec.Code)
		}
	}
}

func TestImportPreviewStageRendersTheCommitForm(t *testing.T) {
	v := render.ImportProductsView{
		Stage: "preview", Create: 1, Skip: 1, Errors: 1,
		CSV: "name,sku\r\nMug,\"MUG-01\"\r\n",
		Rows: []render.ImportProductsRow{
			{Line: 2, Name: "Mug", SKU: "MUG-01", Label: "Will add"},
			{Line: 3, Name: "Tea", SKU: "TEA-1", Label: "Skipped", Reason: "SKU is already used by Tea"},
			{Line: 4, Name: "", Label: "Fix this row", Reason: "Enter the product's name."},
		},
	}
	rec := httptest.NewRecorder()
	featureRenderer(t).OK(rec, "importproducts", &render.RenderData{ImportProducts: v})
	body := rec.Body.String()
	for _, want := range []string{"1 to add", "Will add", "Fix this row", `action="/products/import/commit" enctype="multipart/form-data"`, `name="csv"`, "Add 1 product"} {
		if !strings.Contains(body, want) {
			t.Errorf("preview missing %q", want)
		}
	}
	if strings.Contains(body, `"MUG-01"`) {
		t.Error("the CSV must be attribute-escaped in the hidden field")
	}
}

func TestImportPreviewWithNoProductsDisablesAdd(t *testing.T) {
	rec := httptest.NewRecorder()
	featureRenderer(t).OK(rec, "importproducts", &render.RenderData{ImportProducts: render.ImportProductsView{Stage: "preview", Errors: 2, CSV: "name\nX\n"}})
	if !strings.Contains(rec.Body.String(), "disabled") {
		t.Error("the add button should be disabled when nothing can be added")
	}
}

func TestImportDoneStageReportsCounts(t *testing.T) {
	rec := httptest.NewRecorder()
	featureRenderer(t).OK(rec, "importproducts", &render.RenderData{ImportProducts: render.ImportProductsView{Stage: "done", Created: 3, Skipped: 1, Failed: 2}})
	if !strings.Contains(rec.Body.String(), "3 added") || !strings.Contains(rec.Body.String(), "2 failed") {
		t.Fatalf("result counts missing: %s", rec.Body.String())
	}
}

// importMain is the page's own content, without the shared navigation.
func importMain(t *testing.T, body string) string {
	t.Helper()
	start, end := strings.Index(body, "<main"), strings.Index(body, "</main>")
	if start < 0 || end < start {
		t.Fatalf("no main element in %s", body)
	}
	return body[start:end]
}

// The page offers vendor files as export files and never as a connection
// or an integration (#1104; docs/commerce-release-scope.md).
func TestImportPageSaysExportFileNeverConnect(t *testing.T) {
	pages := map[string]render.ImportProductsView{
		"form": {Stage: "form"},
		"preview": {Stage: "preview", Source: services.SourceShopify, Create: 1, CSV: "x",
			Ignored: []string{"Tags", "Compare-at price"}, Notes: []string{"1 row that only adds a product image was left out. Images are not imported."},
			Rows: []render.ImportProductsRow{{Line: 2, Name: "Tee · S / Black", SKU: "TEE-S-BLK", Label: "Will add"}}},
		"square preview": {Stage: "preview", Source: services.SourceSquare, CSV: "x"},
		"done":           {Stage: "done", Created: 1},
	}
	for name, v := range pages {
		rec := httptest.NewRecorder()
		featureRenderer(t).OK(rec, "importproducts", &render.RenderData{ImportProducts: v})
		page := strings.ToLower(importMain(t, rec.Body.String()))
		for _, banned := range []string{"connect", "integrat", "sync"} {
			if strings.Contains(page, banned) {
				t.Errorf("%s: the page says %q", name, banned)
			}
		}
		if name != "done" && !strings.Contains(page, "export file") {
			t.Errorf("%s: the page should say export file", name)
		}
	}
	rec := httptest.NewRecorder()
	featureRenderer(t).OK(rec, "importproducts", &render.RenderData{ImportProducts: pages["preview"]})
	body := rec.Body.String()
	for _, want := range []string{"Shopify product export file", "Columns ignored (2): Tags, Compare-at price.", "Images are not imported"} {
		if !strings.Contains(body, want) {
			t.Errorf("preview missing %q", want)
		}
	}
}

func importUpload(t *testing.T, h http.Handler, ws int, path string) *httptest.ResponseRecorder {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	fw, err := mw.CreateFormFile("file", filepath.Base(path))
	if err != nil {
		t.Fatal(err)
	}
	fw.Write(data)
	mw.Close()
	req := httptest.NewRequest(http.MethodPost, "/products/import", &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	return importServe(h, req, ws)
}

func importServe(h http.Handler, req *http.Request, ws int) *httptest.ResponseRecorder {
	acct := domain.Account{User: domain.User{ID: 0, Email: "owner-1104@example.test"}, Workspace: &domain.Workspace{ID: ws}, Role: domain.RoleOwner}
	req = req.WithContext(WithAccount(req.Context(), acct))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// importResult follows a commit's redirect to its result page (#1356).
func importResult(t *testing.T, h http.Handler, rec *httptest.ResponseRecorder, ws int) string {
	t.Helper()
	to := rec.Header().Get("Location")
	if rec.Code != http.StatusSeeOther || !strings.HasPrefix(to, "/products/import?added=") {
		t.Fatalf("commit: status %d to %q %s", rec.Code, to, rec.Body.String())
	}
	page := importServe(h, httptest.NewRequest(http.MethodGet, to, nil), ws)
	if page.Code != http.StatusOK {
		t.Fatalf("result page: status %d", page.Code)
	}
	return page.Body.String()
}

// The result page shows only counts that an import could produce.
func TestImportResultIgnoresOddCounts(t *testing.T) {
	h := NewImportProductsHandler(featureRenderer(t), nil)
	for query, done := range map[string]bool{
		"added=3&skipped=1&failed=0": true, "added=3": false, "added=-1&skipped=0&failed=0": false,
		"added=501&skipped=0&failed=0": false, "added=x&skipped=0&failed=0": false,
	} {
		body := importServe(h, httptest.NewRequest(http.MethodGet, "/products/import?"+query, nil), 1).Body.String()
		if strings.Contains(body, "Import finished") != done || strings.Contains(body, `type="file"`) == done {
			t.Errorf("%s: result shown = %t, want %t", query, !done, done)
		}
	}
}

// Uploading a vendor export file previews it, and adding it twice adds
// nothing the second time, in one workspace only (#1104).
func TestImportVendorExportFilesTwice(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	svc := services.NewProductService(repository.NewProductRepository(repository.New(pool)))
	h := NewImportProductsHandler(featureRenderer(t), svc)

	cases := []struct {
		file, source string
		added        int
	}{
		{"shopify_products_export.csv", "Shopify product export file", 5},
		{"shopify_products_export_older_columns.csv", "Shopify product export file", 2},
		{"square_item_library_export.csv", "Square item library export file", 4},
	}
	for _, c := range cases {
		t.Run(c.file, func(t *testing.T) {
			var ws, other int
			for _, id := range []*int{&ws, &other} {
				name := fmt.Sprintf("Import 1104 %s %d", c.file, time.Now().UnixNano())
				if err := pool.QueryRow(ctx, `INSERT INTO workspaces (name) VALUES ($1) RETURNING id`, name).Scan(id); err != nil {
					t.Fatal(err)
				}
			}
			t.Cleanup(func() {
				pool.Exec(context.Background(), `DELETE FROM workspaces WHERE id = ANY($1)`, []int{ws, other})
			})
			count := func(id int) int {
				var n int
				if err := pool.QueryRow(ctx, `SELECT count(*) FROM products WHERE workspace_id=$1`, id).Scan(&n); err != nil {
					t.Fatal(err)
				}
				return n
			}

			path := filepath.Join("..", "..", "internal", "services", "testdata", "import", c.file)
			rec := importUpload(t, h, ws, path)
			if rec.Code != http.StatusOK {
				t.Fatalf("preview: status %d %s", rec.Code, rec.Body.String())
			}
			body := rec.Body.String()
			if !strings.Contains(body, c.source) || !strings.Contains(body, fmt.Sprintf("%d to add", c.added)) || !strings.Contains(body, "Columns ignored") {
				t.Fatalf("preview does not show the file as read: %s", importMain(t, body))
			}
			if count(ws) != 0 {
				t.Fatal("the preview saved products")
			}
			data, _ := os.ReadFile(path)
			commit := func() string {
				req := httptest.NewRequest(http.MethodPost, "/products/import/commit", strings.NewReader(url.Values{"csv": {string(data)}}.Encode()))
				req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
				return importResult(t, h, importServe(h, req, ws), ws)
			}
			if body := commit(); !strings.Contains(body, fmt.Sprintf("%d added", c.added)) {
				t.Fatalf("first commit: %s", importMain(t, body))
			}
			if n := count(ws); n != c.added {
				t.Fatalf("first commit saved %d products, want %d", n, c.added)
			}
			if body := commit(); !strings.Contains(body, "0 added") || !strings.Contains(body, fmt.Sprintf("%d skipped", c.added)) {
				t.Fatalf("second commit: %s", importMain(t, body))
			}
			if n := count(ws); n != c.added {
				t.Fatalf("the same file twice saved %d products, want %d", n, c.added)
			}
			if n := count(other); n != 0 {
				t.Fatalf("another workspace got %d products", n)
			}
		})
	}
}

// #1285: an import sets prices, costs and status, so only an owner or
// administrator may open or use it.
func TestImportIsForOwnersAndAdmins(t *testing.T) {
	h := NewImportProductsHandler(featureRenderer(t), nil)
	for _, role := range []string{domain.RoleMember} {
		for _, req := range []*http.Request{
			httptest.NewRequest(http.MethodGet, "/products/import", nil),
			httptest.NewRequest(http.MethodPost, "/products/import", nil),
			httptest.NewRequest(http.MethodPost, "/products/import/commit", nil),
			httptest.NewRequest(http.MethodGet, "/products/import/sample.csv", nil),
		} {
			acct := domain.Account{User: domain.User{ID: 7}, Workspace: &domain.Workspace{ID: 1}, Role: role}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req.WithContext(WithAccount(req.Context(), acct)))
			if rec.Code != http.StatusForbidden {
				t.Errorf("%s %s %s: status %d, want 403", role, req.Method, req.URL.Path, rec.Code)
			}
		}
	}
	for _, role := range []string{domain.RoleOwner, domain.RoleAdmin} {
		req := httptest.NewRequest(http.MethodGet, "/products/import", nil)
		acct := domain.Account{User: domain.User{ID: 7}, Workspace: &domain.Workspace{ID: 1}, Role: role}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req.WithContext(WithAccount(req.Context(), acct)))
		if rec.Code == http.StatusForbidden {
			t.Errorf("%s may import", role)
		}
	}
}

// #1285: the preview posts the file back as multipart, so a file near the
// 1 MB limit, which grew past it when URL-encoded, is added in full.
func TestImportCommitTakesALargeFileAsMultipart(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	svc := services.NewProductService(repository.NewProductRepository(repository.New(pool)))
	h := NewImportProductsHandler(featureRenderer(t), svc)
	var ws int
	if err := pool.QueryRow(ctx, `INSERT INTO workspaces (name) VALUES ($1) RETURNING id`, fmt.Sprintf("Import 1285 %d", time.Now().UnixNano())).Scan(&ws); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pool.Exec(context.Background(), `DELETE FROM workspaces WHERE id = $1`, ws) })

	// 450 products with long descriptions full of commas and quotes: about
	// 900 KB as a file, well over 1 MB once URL-encoded.
	var b strings.Builder
	b.WriteString("name,sku,price,description\n")
	desc := `"` + strings.Repeat(`Fresh, ""local"", sliced & bagged; `, 55) + `"`
	for i := 0; i < 450; i++ {
		fmt.Fprintf(&b, "Bread %d,B-%d,3.50,%s\n", i, i, desc)
	}
	csv := b.String()
	if len(csv) > services.MaxImportBytes || len(url.Values{"csv": {csv}}.Encode()) <= services.MaxImportBytes+64<<10 {
		t.Fatalf("fixture is %d bytes (%d encoded); want under the limit as a file and over it encoded", len(csv), len(url.Values{"csv": {csv}}.Encode()))
	}

	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	if err := mw.WriteField("csv", csv); err != nil {
		t.Fatal(err)
	}
	mw.Close()
	req := httptest.NewRequest(http.MethodPost, "/products/import/commit", &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	if body := importResult(t, h, importServe(h, req, ws), ws); !strings.Contains(body, "450 added") {
		t.Fatalf("commit: %s", importMain(t, body))
	}
	var n int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM products WHERE workspace_id = $1`, ws).Scan(&n); err != nil || n != 450 {
		t.Fatalf("saved %d products, %v", n, err)
	}
}

// #1298: a restaurant downloads a sample menu, a shop the retail sample; the
// import page names it, and both samples preview with no errors or skips.
func TestImportSampleMenuForRestaurants(t *testing.T) {
	h := NewImportProductsHandler(featureRenderer(t), nil)
	get := func(path, industry string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		acct := domain.Account{User: domain.User{ID: 7}, Workspace: &domain.Workspace{ID: 1, Industry: industry}, Role: domain.RoleOwner}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req.WithContext(WithAccount(req.Context(), acct)))
		return rec
	}
	menu := get("/products/import/sample.csv", services.IndustryRestaurant)
	if body := menu.Body.String(); !strings.HasPrefix(body, "name,sku,barcode,price,cost,opening stock") || !strings.Contains(body, "Chicken curry plate") || strings.Contains(body, "Ceramic mug") {
		t.Errorf("restaurant sample: %q", body)
	}
	// Every sample menu row is labelled as sample data, like the retail
	// sample's "Sample Roasters" brand.
	rows := strings.Split(strings.TrimSuffix(importMenuSampleCSV, "\r\n"), "\r\n")
	header := strings.Split(rows[0], ",")
	brand := -1
	for i, col := range header {
		if col == "brand" {
			brand = i
		}
	}
	if brand < 0 || len(rows) < 2 {
		t.Fatalf("menu sample header %q, %d rows", rows[0], len(rows))
	}
	for _, row := range rows[1:] {
		if f := strings.Split(row, ","); len(f) != len(header) || f[brand] != "Sample Kitchen" {
			t.Errorf("menu sample row not labelled Sample Kitchen: %q", row)
		}
	}
	if cd := menu.Header().Get("Content-Disposition"); !strings.Contains(cd, "aumkeeper-menu-sample.csv") {
		t.Errorf("restaurant file name: %q", cd)
	}
	retail := get("/products/import/sample.csv", "Retail")
	if retail.Body.String() != importSampleCSV || !strings.Contains(retail.Header().Get("Content-Disposition"), "aumkeeper-products-sample.csv") {
		t.Errorf("retail sample changed: %q", retail.Header().Get("Content-Disposition"))
	}
	if body := get("/products/import", services.IndustryRestaurant).Body.String(); !strings.Contains(body, ">sample menu</a>") {
		t.Error("restaurant import page should offer the sample menu")
	}
	if body := get("/products/import", "Retail").Body.String(); !strings.Contains(body, ">sample CSV</a>") {
		t.Error("retail import page should offer the sample CSV")
	}

	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	svc := services.NewProductService(repository.NewProductRepository(repository.New(pool)))
	var ws int
	if err := pool.QueryRow(ctx, `INSERT INTO workspaces (name) VALUES ($1) RETURNING id`, fmt.Sprintf("Import 1298 %d", time.Now().UnixNano())).Scan(&ws); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pool.Exec(context.Background(), `DELETE FROM workspaces WHERE id = $1`, ws) })
	for name, sample := range map[string]string{"menu": importMenuSampleCSV, "retail": importSampleCSV} {
		plan, err := svc.PlanImport(ctx, ws, []byte(sample))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if plan.Errors != 0 || plan.Skip != 0 || plan.Create != strings.Count(sample, "\r\n")-1 {
			t.Errorf("%s sample preview: %+v", name, plan)
		}
	}
}
