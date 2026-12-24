package main

import (
	"archive/zip"
	"bufio"
	"context"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"aumkeeper/db"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"

	"github.com/jackc/pgx/v5/pgxpool"
)

// memoryWatch samples how much memory this process really uses.
type memoryWatch struct{ peak atomic.Int64 }

func rssMB() int64 {
	b, _ := os.ReadFile("/proc/self/statm")
	f := strings.Fields(string(b))
	if len(f) < 2 {
		return 0
	}
	n, _ := strconv.ParseInt(f[1], 10, 64)
	return n * int64(os.Getpagesize()) >> 20
}

func watchMemory(t *testing.T) *memoryWatch {
	m, stop := &memoryWatch{}, make(chan struct{})
	t.Cleanup(func() { close(stop) })
	go func() {
		for {
			select {
			case <-stop:
				return
			case <-time.After(10 * time.Millisecond):
				m.peak.Store(max(m.peak.Load(), rssMB()))
			}
		}
	}()
	return m
}

// step runs f and logs how long it took and the most memory in use.
func (m *memoryWatch) step(t *testing.T, name string, f func()) time.Duration {
	t.Helper()
	debug.FreeOSMemory()
	before := rssMB()
	m.peak.Store(before)
	t0 := time.Now()
	f()
	took := time.Since(t0)
	t.Logf("%-34s %9s  %4d MB before, peak %4d MB", name, took.Round(time.Millisecond), before, max(m.peak.Load(), rssMB()))
	return took
}

// Synthetic product lists, written to disk so that they don't count as the
// app's memory.
const largeListHead = "Item #,UPC,Description,Dept,Retail,Unit Cost,Qty On Hand,Vendor"

func largeListRow(n int, price string) string {
	return fmt.Sprintf("I%d,%d,Convenience product number %d,Dept %d,%s,1.20,12,Vendor %d", n, 400000000000+n, n, n%40, price, n%25)
}

func writeLargeCSV(t *testing.T, rows int, price string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "list.csv")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	w := bufio.NewWriter(f)
	fmt.Fprintln(w, largeListHead)
	for n := range rows {
		fmt.Fprintln(w, largeListRow(n, price))
	}
	if err := w.Flush(); err != nil {
		t.Fatal(err)
	}
	return path
}

// writeLargeWorkbook is writeLargeCSV as Excel writes it: texts in a shared
// table, figures as numbers.
func writeLargeWorkbook(t *testing.T, rows int, price string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "list.xlsx")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	z := zip.NewWriter(f)
	part := func(name string) *bufio.Writer {
		w, err := z.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		return bufio.NewWriter(w)
	}
	texts, index := []string{}, map[string]int{}
	w := part("xl/worksheets/sheet1.xml")
	fmt.Fprint(w, `<?xml version="1.0" encoding="UTF-8" standalone="yes"?><worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><sheetData>`)
	line := func(r int, cells []string) {
		fmt.Fprintf(w, `<row r="%d" spans="1:8">`, r)
		for c, v := range cells {
			ref := string(rune('A'+c)) + strconv.Itoa(r)
			if _, err := strconv.ParseFloat(v, 64); err == nil {
				fmt.Fprintf(w, `<c r="%s"><v>%s</v></c>`, ref, v)
				continue
			}
			n, ok := index[v]
			if !ok {
				n = len(texts)
				index[v], texts = n, append(texts, v)
			}
			fmt.Fprintf(w, `<c r="%s" t="s"><v>%d</v></c>`, ref, n)
		}
		fmt.Fprint(w, `</row>`)
	}
	line(1, strings.Split(largeListHead, ","))
	for n := range rows {
		line(n+2, strings.Split(largeListRow(n, price), ","))
	}
	fmt.Fprint(w, `</sheetData></worksheet>`)
	w.Flush()
	w = part("xl/sharedStrings.xml")
	fmt.Fprint(w, `<sst xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main">`)
	for _, s := range texts {
		fmt.Fprintf(w, `<si><t>%s</t></si>`, s)
	}
	fmt.Fprint(w, `</sst>`)
	w.Flush()
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

// uploadFile sends a file to the import page as a browser does.
func (c shopClient) uploadFile(path string) *httptest.ResponseRecorder {
	c.t.Helper()
	f, err := os.Open(path)
	if err != nil {
		c.t.Fatal(err)
	}
	defer f.Close()
	r, w := io.Pipe()
	m := multipart.NewWriter(w)
	go func() {
		part, _ := m.CreateFormFile("file", filepath.Base(path))
		_, err := io.Copy(part, f)
		m.Close()
		w.CloseWithError(err)
	}()
	req := httptest.NewRequest(http.MethodPost, "https://app.test/products/import", r)
	req.AddCookie(&http.Cookie{Name: "aumkeeper_session", Value: c.token})
	req.Header.Set("Content-Type", m.FormDataContentType())
	req.Header.Set("Origin", "https://app.test")
	rec := httptest.NewRecorder()
	c.app.ServeHTTP(rec, req)
	return rec
}

// importApp is the app as it runs in production, with two businesses.
type importApp struct {
	pool        *pgxpool.Pool
	owner, next shopClient
	ws, nextWS  int
	imports     *services.ProductImports
}

func newImportApp(t *testing.T, ctx context.Context, schema string) importApp {
	t.Helper()
	dbURL := largeCatalogDB(t)
	t.Setenv("BASE_URL", "https://app.test") // the host that serves /shop
	isolatedPool(t, ctx, dbURL, schema)
	cfg, err := db.PoolConfig(dbURL, os.Getenv) // production's connections and timeouts
	if err != nil {
		t.Fatal(err)
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	app := secureHandler(buildRoutes(render.NewRenderer(loadTemplates(t), false), pool), true)
	signIn := func(acct domain.Account, letter string) shopClient {
		t.Helper()
		token := strings.Repeat(letter, 43)
		if err := repository.NewAccountRepository(repository.New(pool)).CreateSession(ctx, acct.User.ID, scheduleTokenHash(token), time.Now().Add(6*time.Hour)); err != nil {
			t.Fatal(err)
		}
		return shopClient{t: t, app: app, token: token}
	}
	a, b := newAccount(t, ctx, pool, "large@example.com"), newAccount(t, ctx, pool, "next@example.com")
	return importApp{pool: pool, owner: signIn(a, "l"), next: signIn(b, "n"), ws: a.Workspace.ID, nextWS: b.Workspace.ID, imports: newProductImports(pool)}
}

var (
	importRevision = regexp.MustCompile(`name="revision" value="(\d+)"`)
	importSeen     = regexp.MustCompile(`name="seen" value="([^"]*)"`)
)

// approve presses the button on the check page.
func approve(c shopClient, at, page string) {
	c.t.Helper()
	form := url.Values{}
	if m := importRevision.FindStringSubmatch(page); m != nil {
		form.Set("revision", m[1])
	}
	if m := importSeen.FindStringSubmatch(page); m != nil {
		form.Set("seen", m[1])
	}
	if rec := c.do(http.MethodPost, at+"/start", form); rec.Code != http.StatusSeeOther {
		c.t.Fatalf("start: %d", rec.Code)
	}
}

func (a importApp) status(t *testing.T, ctx context.Context, at string) (status string, created, updated, restored, removed int) {
	t.Helper()
	if err := a.pool.QueryRow(ctx, `SELECT status, created, updated, restored, removed FROM product_imports WHERE id = $1`, filepath.Base(at)).
		Scan(&status, &created, &updated, &restored, &removed); err != nil {
		t.Fatal(err)
	}
	return
}

func (a importApp) await(t *testing.T, ctx context.Context, at string) {
	t.Helper()
	for {
		switch s, _, _, _, _ := a.status(t, ctx, at); s {
		case domain.ImportDone, domain.ImportUndone:
			return
		case domain.ImportFailed:
			t.Fatalf("import %s stopped", at)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// TestLargeImport measures the largest product file end to end through the
// real app: PERF=1, and IMPORT_ROWS for another size. For figures like a
// production machine's, run it on one CPU in a 1 GB control group
// (docs/performance-verification.md).
func TestLargeImport(t *testing.T) {
	if os.Getenv("PERF") != "1" {
		t.Skip("set PERF=1 to run")
	}
	rows := services.MaxUploadRows
	if n, err := strconv.Atoi(os.Getenv("IMPORT_ROWS")); err == nil {
		rows = n
	}
	ctx, cancel := context.WithCancel(context.Background())
	a := newImportApp(t, ctx, "large_import")
	mem := watchMemory(t)
	var workers sync.WaitGroup
	t.Cleanup(func() { cancel(); workers.Wait() })

	csvFile, xlsxFile, priceFile := writeLargeCSV(t, rows, "2.99"), writeLargeWorkbook(t, rows, "2.99"), writeLargeCSV(t, rows, "3.09")
	small := writeLargeCSV(t, 200, "4.99")
	upload := func(c shopClient, path string) string {
		t.Helper()
		rec := c.uploadFile(path)
		if rec.Code != http.StatusSeeOther {
			t.Fatalf("upload of %s: %d %.300s", path, rec.Code, regexp.MustCompile(`role="alert">[^<]*`).FindString(rec.Body.String()))
		}
		return rec.Header().Get("Location")
	}
	size := func(path string) string {
		s, _ := os.Stat(path)
		return fmt.Sprintf("%.1f MB", float64(s.Size())/1e6)
	}
	t.Logf("%d products; CSV %s, xlsx %s", rows, size(csvFile), size(xlsxFile))

	var at, page string
	mem.step(t, "upload xlsx", func() { at = upload(a.owner, xlsxFile) })
	mem.step(t, "check page, xlsx", func() { a.owner.page(at) })
	mem.step(t, "upload csv", func() { at = upload(a.owner, csvFile) })
	mem.step(t, "check page, csv", func() { page = a.owner.page(at) })

	workers.Add(1)
	go func() { defer workers.Done(); a.imports.Run(ctx, 200*time.Millisecond) }()

	// The neighbour uses the app and imports a small file meanwhile, and
	// the business itself goes on selling.
	var tea int
	if err := a.pool.QueryRow(ctx, `INSERT INTO products (workspace_id, sku, name, price, stock_quantity) VALUES ($1, 'TILL', 'Tea at the till', 2, 1000000) RETURNING id`, a.ws).Scan(&tea); err != nil {
		t.Fatal(err)
	}
	busy, stop := make(chan struct{}), make(chan struct{})
	var times, sales []time.Duration
	go func() {
		defer close(busy)
		for {
			t0 := time.Now()
			rec := a.owner.do(http.MethodPost, "/addorder", url.Values{"customer": {"walkin"}, "token": {fmt.Sprintf("sale-%d", len(sales))},
				"product": {strconv.Itoa(tea)}, "quantity": {"1"}, "pack": {"0"}, "discount": {""}})
			if rec.Code != http.StatusSeeOther {
				t.Errorf("a sale during the import: %d", rec.Code)
				return
			}
			sales = append(sales, time.Since(t0))
			for _, p := range []string{"/products", "/addorder", "/dashboard"} {
				select {
				case <-stop:
					return
				case <-time.After(50 * time.Millisecond):
				}
				t0 := time.Now()
				a.next.page(p)
				times = append(times, time.Since(t0))
			}
		}
	}()
	mem.step(t, "approve", func() { approve(a.owner, at, page) })
	mem.step(t, "add in the background", func() {
		time.Sleep(3 * time.Second)
		t0 := time.Now()
		other := upload(a.next, small)
		approve(a.next, other, a.next.page(other))
		t.Logf("  neighbour's upload and check took %v", time.Since(t0).Round(time.Millisecond))
		a.await(t, ctx, other)
		t.Logf("  neighbour's 200 products were in after %v; the large import: %v", time.Since(t0).Round(time.Millisecond), first(a.status(t, ctx, at)))
		a.await(t, ctx, at)
	})
	close(stop)
	<-busy
	for _, x := range []struct {
		name string
		took []time.Duration
	}{{"neighbour's pages", times}, {"the business's own sales", sales}} {
		slices.Sort(x.took)
		t.Logf("  %s meanwhile: %d, median %v, p95 %v, slowest %v", x.name, len(x.took), x.took[len(x.took)/2].Round(time.Millisecond),
			x.took[len(x.took)*95/100].Round(time.Millisecond), x.took[len(x.took)-1].Round(time.Millisecond))
	}
	if _, created, _, _, _ := a.status(t, ctx, at); created != rows {
		t.Fatalf("%d of %d added", created, rows)
	}
	a.pool.Exec(ctx, "ANALYZE") // as autovacuum does within a minute

	if os.Getenv("SKIP_PAGES") == "" {
		a.measurePages(t, ctx, mem)
	}

	var change string
	mem.step(t, "upload a new price list", func() { change = upload(a.owner, priceFile) })
	mem.step(t, "choose to update prices", func() {
		if rec := a.owner.do(http.MethodPost, change+"/updates", url.Values{"update-price": {"1"}}); rec.Code != http.StatusSeeOther {
			t.Fatalf("updates: %d", rec.Code)
		}
	})
	mem.step(t, "check page of the update", func() { page = a.owner.page(change) })
	mem.step(t, "approve the update", func() { approve(a.owner, change, page) })
	mem.step(t, "update in the background", func() { a.await(t, ctx, change) })
	if _, _, updated, _, _ := a.status(t, ctx, change); updated != rows {
		t.Fatalf("%d of %d updated", updated, rows)
	}
	mem.step(t, "undo the update", func() {
		a.owner.do(http.MethodPost, change+"/undo", nil)
		a.await(t, ctx, change)
	})
	if _, _, _, restored, _ := a.status(t, ctx, change); restored != rows {
		t.Fatalf("%d of %d changed back", restored, rows)
	}
	if _, err := a.pool.Exec(ctx, `UPDATE products SET updated_at = created_at, online_published = false`); err != nil {
		t.Fatal(err)
	}
	mem.step(t, "undo the import", func() {
		a.owner.do(http.MethodPost, at+"/undo", nil)
		a.await(t, ctx, at)
	})
	if _, _, _, _, removed := a.status(t, ctx, at); removed != rows {
		t.Errorf("%d of %d removed", removed, rows)
	}
}

func first(s string, _, _, _, _ int) string { return s }

// measurePages opens the pages that show products, with the whole catalog in
// the online store.
func (a importApp) measurePages(t *testing.T, ctx context.Context, mem *memoryWatch) {
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := a.pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%v\n%s", err, sql)
		}
	}
	exec(`INSERT INTO storefronts (workspace_id, slug, display_name, enabled) VALUES ($1, 'large', 'Large', true)
		ON CONFLICT (workspace_id) DO UPDATE SET slug = 'large', enabled = true`, a.ws)
	exec(`INSERT INTO suppliers (workspace_id, name) VALUES ($1, 'Main supplier')`, a.ws)
	open := func(c shopClient, method, path string, form url.Values) {
		t.Helper()
		var rec *httptest.ResponseRecorder
		for range 2 { // the second is with a warm database
			mem.step(t, method+" "+path, func() { rec = c.do(method, path, form) })
		}
		t.Logf("    status %d, %d KB", rec.Code, rec.Body.Len()/1000)
	}
	open(a.owner, http.MethodGet, "/online-store/products", nil)
	open(a.owner, http.MethodGet, "/online-store/products?show=waiting", nil)
	mem.step(t, "put all online", func() {
		rec := a.owner.do(http.MethodPost, "/online-store/products", url.Values{"action": {"all"}})
		t.Logf("    status %d %s", rec.Code, rec.Header().Get("Location"))
	})
	exec(`UPDATE products SET online_published = true, online_price = price, online_pickup = true WHERE workspace_id = $1`, a.ws)
	exec(`ANALYZE products`)
	for _, p := range []string{
		"/dashboard", "/products", "/products/rows?q=number+77777", "/products/rows?q=400000099999", "/addorder", "/addorder/products?q=number+777",
		"/products/counts", "/products/counts?q=number+777", "/purchasing", "/online-store", "/online-store/products", "/online-store/preview",
		"/executive", "/data", "/data/export.zip", "/products/catalog", "/products/catalog.pdf", "/products/import",
	} {
		open(a.owner, http.MethodGet, p, nil)
	}
	// What the assistant's tools still do for each question about a product.
	products := services.NewProductService(repository.NewProductRepository(repository.New(a.pool)))
	mem.step(t, "read every product", func() {
		if _, err := products.ListProducts(ctx, a.ws); err != nil {
			t.Error(err)
		}
	})
	for _, p := range []string{"/shop/large", "/shop/large?q=number+777", "/shop/large?category=Dept+7"} {
		open(a.owner, http.MethodGet, p, nil)
	}
}

// TestLargestImportFiles measures the files that take the most memory of
// those that are accepted: 100,000 rows with many columns or much text.
func TestLargestImportFiles(t *testing.T) {
	if os.Getenv("PERF") != "1" {
		t.Skip("set PERF=1 to run")
	}
	ctx := context.Background()
	a := newImportApp(t, ctx, "largest_files")
	mem := watchMemory(t)
	write := func(head string, row func(n int) string) string {
		path := filepath.Join(t.TempDir(), "list.csv")
		f, err := os.Create(path)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		w := bufio.NewWriter(f)
		fmt.Fprintln(w, head)
		for n := range services.MaxUploadRows {
			fmt.Fprintln(w, row(n))
		}
		w.Flush()
		return path
	}
	blanks := func(n int) string { return strings.Repeat(",", n) }
	for _, f := range []struct{ name, path string }{
		{"59 columns, mostly empty", write("SKU,Name,Price"+strings.Repeat(",Other", 55)+",Last", func(n int) string {
			return fmt.Sprintf("S%d,Product %d,2.99%sx", n, n, blanks(56))
		})},
		{"Shopify export, 59 columns", write("Handle,Title,Vendor,Option1 Name,Option1 Value,Variant SKU,Variant Price"+strings.Repeat(",Google", 51)+",Status", func(n int) string {
			return fmt.Sprintf("p%d,Product %d,V%d,Size,L,S%d,2.99%sactive", n/4, n/4, n%9, n, blanks(52))
		})},
		{"long descriptions", write("SKU,Name,Price,Description", func(n int) string {
			return fmt.Sprintf("S%d,Product %d,2.99,%s", n, n, strings.Repeat("word ", 34))
		})},
	} {
		s, _ := os.Stat(f.path)
		t.Logf("%s: %.1f MB", f.name, float64(s.Size())/1e6)
		var at string
		mem.step(t, "upload", func() {
			rec := a.owner.uploadFile(f.path)
			if at = rec.Header().Get("Location"); at == "" {
				t.Logf("  refused: %d %s", rec.Code, regexp.MustCompile(`role="alert">[^<]*`).FindString(rec.Body.String()))
			}
		})
		if at != "" {
			mem.step(t, "check page", func() { a.owner.page(at) })
		}
	}
}

// TestTwoLargeImports has two businesses add the largest file at once on one
// machine, which is the most work and memory imports can ask of it.
func TestTwoLargeImports(t *testing.T) {
	if os.Getenv("PERF") != "1" {
		t.Skip("set PERF=1 to run")
	}
	rows := services.MaxUploadRows
	if n, err := strconv.Atoi(os.Getenv("IMPORT_ROWS")); err == nil {
		rows = n
	}
	ctx, cancel := context.WithCancel(context.Background())
	a := newImportApp(t, ctx, "two_large_imports")
	mem := watchMemory(t)
	done := make(chan struct{})
	go func() { defer close(done); a.imports.Run(ctx, 200*time.Millisecond) }()
	t.Cleanup(func() { cancel(); <-done })
	file := writeLargeCSV(t, rows, "2.99")
	begin := func(c shopClient) string {
		at := c.uploadFile(file).Header().Get("Location")
		approve(c, at, c.page(at))
		return at
	}
	mem.step(t, "both", func() {
		t0 := time.Now()
		first := begin(a.owner)
		time.Sleep(2 * time.Second)
		second := begin(a.next)
		t.Logf("  second approved after %v", time.Since(t0).Round(time.Millisecond))
		a.await(t, ctx, first)
		t.Logf("  first done after %v", time.Since(t0).Round(time.Millisecond))
		a.await(t, ctx, second)
	})
	for _, ws := range []int{a.ws, a.nextWS} {
		var n, units int
		if err := a.pool.QueryRow(ctx, `SELECT count(*), sum(stock_quantity) FROM products WHERE workspace_id = $1`, ws).Scan(&n, &units); err != nil {
			t.Fatal(err)
		}
		if n != rows || units != 12*rows {
			t.Errorf("business %d has %d products and %d units, want %d and %d", ws, n, units, rows, 12*rows)
		}
	}
}
