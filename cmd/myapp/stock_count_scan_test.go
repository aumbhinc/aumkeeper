package main

// Scanning on Count stock (#1651): the lookup a scanner uses and the page.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"aumkeeper/db"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

func TestStockCountScan(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_stock_count_scan")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	repos := repository.New(pool)
	accounts := repository.NewAccountRepository(repos)
	products := services.NewProductService(repository.NewProductRepository(repos))
	owner := newAccount(t, ctx, pool, "scan-owner@example.test")
	neighbor := newAccount(t, ctx, pool, "scan-neighbor@example.test")
	ws := owner.Workspace.ID

	product := func(wsID int, name, sku string) int {
		t.Helper()
		var id int
		if err := pool.QueryRow(ctx, `INSERT INTO products (workspace_id, sku, name, stock_quantity) VALUES ($1, $2, $3, 50) RETURNING id`,
			wsID, sku, name).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	barcode := func(wsID, id int, code string) {
		t.Helper()
		if _, err := pool.Exec(ctx, `INSERT INTO product_codes (workspace_id, product_id, kind, code) VALUES ($1, $2, 'barcode', $3)`,
			wsID, id, code); err != nil {
			t.Fatal(err)
		}
	}
	cola, chips := product(ws, "Cola", "COLA"), product(ws, "Chips", "CHIPS")
	barcode(ws, cola, "049000028911")   // saved as UPC-A
	barcode(ws, chips, "0028400090001") // saved as EAN-13
	if _, err := products.SavePack(ctx, ws, cola, services.PackInput{Name: "Case of 24", Units: 24, Price: 20, Barcodes: []string{"10049000028918"}, Active: true},
		owner.User, true); err != nil {
		t.Fatal(err)
	}
	theirs := product(neighbor.Workspace.ID, "Their secret", "THEIRS-SKU")
	barcode(neighbor.Workspace.ID, theirs, "012345678905")

	handler := secureHandler(buildRoutes(render.NewRenderer(loadTemplates(t), false), pool), false)
	login := func(userID int, ch string) *browser {
		t.Helper()
		token := strings.Repeat(ch, 43)
		if err := accounts.CreateSession(ctx, userID, scheduleTokenHash(token), time.Now().Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
		return &browser{t: t, app: handler, cookies: map[string]string{"aumkeeper_session": token}}
	}
	office, other := login(owner.User.ID, "s"), login(neighbor.User.ID, "n")

	type answer struct {
		Found      bool
		ID, Units  int
		Name, Pack string
	}
	look := func(b *browser, code, scan string) answer {
		t.Helper()
		var a answer
		body := b.page("/products/lookup?code=" + url.QueryEscape(code) + scan)
		if err := json.Unmarshal([]byte(body), &a); err != nil {
			t.Fatalf("lookup %q: %v: %s", code, err, body)
		}
		return a
	}

	if a := look(office, "10049000028918", "&scan=1"); a.ID != cola || a.Pack != "Case of 24" || a.Units != 24 {
		t.Errorf("pack barcode: %+v", a)
	}
	if a := look(office, "049000028911", "&scan=1"); a.ID != cola || a.Units != 0 || a.Pack != "" {
		t.Errorf("single barcode: %+v", a)
	}
	// A scanner may send either spelling of the same barcode.
	if a := look(office, "0049000028911", "&scan=1"); a.ID != cola {
		t.Errorf("EAN-13 form of a saved UPC-A: %+v", a)
	}
	if a := look(office, "028400090001", "&scan=1"); a.ID != chips {
		t.Errorf("UPC-A form of a saved EAN-13: %+v", a)
	}
	// The duplicate checks on Add product stay exact.
	if a := look(office, "0049000028911", ""); a.Found {
		t.Errorf("lookup without scan should be exact: %+v", a)
	}
	for _, code := range []string{"999999999999", "00049000028911", "49000028911"} {
		if a := look(office, code, "&scan=1"); a.Found {
			t.Errorf("%s should be unknown: %+v", code, a)
		}
	}
	// Another business's codes never match, in either form.
	for _, code := range []string{"012345678905", "0012345678905", "THEIRS-SKU"} {
		if a := look(office, code, "&scan=1"); a.Found || a.Name != "" {
			t.Errorf("%s matched another business: %+v", code, a)
		}
		if a := look(other, code, "&scan=1"); a.ID != theirs {
			t.Errorf("%s should match its own business: %+v", code, a)
		}
	}

	page := office.page("/products/counts")
	for _, want := range []string{`id="scan-box"`, `id="scan-camera"`, `id="scan-adds"`, `/static/js/stock-count.js`,
		`data-business="` + strconv.Itoa(ws) + `"`} {
		if !strings.Contains(page, want) {
			t.Errorf("count page is missing %s", want)
		}
	}

	// A posted count is named to the device so it drops what it kept; the
	// other business is told nothing about it.
	rec := office.do(http.MethodPost, "/products/counts", url.Values{"token": {"scan-token-1"}, "count-" + strconv.Itoa(cola): {"48"}})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("create: %d", rec.Code)
	}
	review := rec.Header().Get("Location")
	if strings.Contains(office.page("/products/counts"), "scan-token-1") {
		t.Error("a draft count must not be named as closed")
	}
	if rec := office.do(http.MethodPost, review, url.Values{"action": {"post"}}); rec.Code != http.StatusSeeOther {
		t.Fatalf("post: %d", rec.Code)
	}
	for _, path := range []string{review, "/products/counts"} {
		if !strings.Contains(office.page(path), `data-closed="scan-token-1 "`) {
			t.Errorf("%s should name the posted count's token", path)
		}
	}
	if strings.Contains(other.page("/products/counts"), "scan-token-1") {
		t.Error("another business saw the count's token")
	}
	var stock int
	if err := pool.QueryRow(ctx, `SELECT stock_quantity FROM products WHERE id = $1`, cola).Scan(&stock); err != nil || stock != 48 {
		t.Errorf("cola stock %d, want 48: %v", stock, err)
	}
}
