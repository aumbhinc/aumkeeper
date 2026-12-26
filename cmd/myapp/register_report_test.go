package main

import (
	"bytes"
	"context"
	"fmt"
	"log"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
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

// everyTable is the number of rows and a checksum of each table, so that a
// page that says it saves nothing can be held to it.
func everyTable(t *testing.T, ctx context.Context, pool *pgxpool.Pool) map[string]string {
	t.Helper()
	rows, err := pool.Query(ctx, `SELECT table_name FROM information_schema.tables WHERE table_schema = current_schema() AND table_type = 'BASE TABLE'`)
	if err != nil {
		t.Fatal(err)
	}
	var tables []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		tables = append(tables, name)
	}
	rows.Close()
	if len(tables) < 50 {
		t.Fatalf("only %d tables", len(tables))
	}
	out := map[string]string{}
	for _, name := range tables {
		var sum string
		if err := pool.QueryRow(ctx, `SELECT count(*) || ' ' || COALESCE(md5(string_agg(x::text, '|' ORDER BY x::text)), '') FROM "`+name+`" x`).Scan(&sum); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		out[name] = sum
	}
	return out
}

// Another register's report through the real router (#1677): what it means,
// for owners and admins only, from one business's own costs and expenses,
// with nothing saved or logged.
func TestRegisterReport(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_register_report")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	repos := repository.New(pool)
	accounts := repository.NewAccountRepository(repos)
	app := secureHandler(buildRoutes(render.NewRenderer(loadTemplates(t), false), pool), false)
	signIn := func(id int, letter string) *browser {
		t.Helper()
		token := strings.Repeat(letter, 43)
		if err := accounts.CreateSession(ctx, id, scheduleTokenHash(token), time.Now().Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
		return &browser{t: t, app: app, cookies: map[string]string{handlers.SessionCookie: token}}
	}
	owner, other := newAccount(t, ctx, pool, "owner@register.test"), newAccount(t, ctx, pool, "other@register.test")
	staff, err := accounts.UpsertUser(ctx, "member@register.test")
	if err != nil {
		t.Fatal(err)
	}
	ws := owner.Workspace.ID
	if _, err := pool.Exec(ctx, `INSERT INTO workspace_members (workspace_id, user_id, role) VALUES ($1, $2, 'member')`, ws, staff.ID); err != nil {
		t.Fatal(err)
	}

	// The tote bag has no cost in the sample. The owner's business knows it;
	// the other one has the same barcode under another name, without a cost.
	products := services.NewProductService(repository.NewProductRepository(repos))
	add := func(p domain.Product) {
		t.Helper()
		if _, err := products.CreateProduct(ctx, p); err != nil {
			t.Fatal(err)
		}
	}
	add(domain.Product{WorkspaceID: ws, SKU: "TOTE", Name: "House tote", Price: 12, Cost: 5, StockQuantity: 2, Barcodes: []string{"0400000000053"}})
	add(domain.Product{WorkspaceID: other.Workspace.ID, SKU: "RIVAL", Name: "Rival tote", Price: 12, Barcodes: []string{"400000000053"}})
	for _, e := range []struct {
		ws             int
		date, category string
		amount         float64
	}{{ws, "2026-11-02", "Rent", 20}, {ws, "2026-11-07", "Inventory", 500}, {ws, "2026-11-08", "Rent", 77}, {other.Workspace.ID, "2026-11-03", "Rival rent", 999}} {
		if _, err := pool.Exec(ctx, `INSERT INTO ledger_entries (workspace_id, entry_date, kind, category, description, amount) VALUES ($1, $2::date, 'expense', $3, '', $4)`,
			e.ws, e.date, e.category, e.amount); err != nil {
			t.Fatal(err)
		}
	}

	ownerB, otherB, memberB := signIn(owner.User.ID, "o"), signIn(other.User.ID, "p"), signIn(staff.ID, "q")
	upload := func(b *browser, origin, content string) *httptest.ResponseRecorder {
		t.Helper()
		var body bytes.Buffer
		mw := multipart.NewWriter(&body)
		f, _ := mw.CreateFormFile("file", "week.csv")
		f.Write([]byte(content))
		mw.Close()
		req := httptest.NewRequest(http.MethodPost, "https://app.test/register-report", &body)
		req.Header.Set("Content-Type", mw.FormDataContentType())
		req.Header.Set("Origin", origin)
		for name, value := range b.cookies {
			req.AddCookie(&http.Cookie{Name: name, Value: value})
		}
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, req)
		return rec
	}
	const site = "https://app.test"

	if page := ownerB.page("/executive"); !strings.Contains(page, `href="/register-report"`) {
		t.Error("Reports has no link to the page")
	}
	page := ownerB.page("/register-report")
	for _, want := range []string{`href="/register-report/sample.csv"`, `type="file"`, "Nothing from the file is saved"} {
		if !strings.Contains(page, want) {
			t.Errorf("upload page lacks %q", want)
		}
	}
	sample := ownerB.page("/register-report/sample.csv")
	if !strings.HasPrefix(sample, "Date,Barcode,Product") {
		t.Fatalf("sample: %q", sample)
	}
	otherB.page("/register-report")
	if rec := memberB.do(http.MethodGet, "/register-report", nil); rec.Code != http.StatusForbidden {
		t.Errorf("member GET: %d", rec.Code)
	}

	var logged bytes.Buffer
	log.SetOutput(&logged)
	defer log.SetOutput(os.Stderr)
	before := everyTable(t, ctx, pool)

	rec := upload(ownerB, site, sample)
	body := rec.Body.String()
	if rec.Code != http.StatusOK || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("owner: %d %s", rec.Code, rec.Header().Get("Cache-Control"))
	}
	for _, want := range []string{
		"Nothing from this file was saved, and your books, stock and orders didn't change.",
		"Nov 2, 2026 – Nov 7, 2026",
		"$215.75", // sales, a refund of 1.75 taken off
		"Refunds of $1.75",
		"$127.40", // cost: 112.40 in the file and 3 totes at 5.00
		"Today&#39;s cost in AumKeeper is used for 1 row",
		"$88.35",      // gross profit
		"$68.35",      // less the rent of these days, not the stock or the next day's
		"left out",    // the stock bought
		"House tote",  // the catalog's name
		"−$2.40",      // the iced tea's loss
		"6.6% margin", // the notebook
		"Look at the price of Sample iced tea",
		`href="/products/counts"`, // 3 totes sold, 2 counted
		"0 by SKU",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("owner's result lacks %q", want)
		}
	}
	if strings.Contains(body, "Rival") || strings.Contains(body, "999") {
		t.Error("the owner sees another business's records")
	}

	body = upload(otherB, site, sample).Body.String()
	for _, want := range []string{"Rival tote", "Not estimated", "Gross profit on 83.3% of sales", "Add the cost of Rival tote"} {
		if !strings.Contains(body, want) {
			t.Errorf("the other business's result lacks %q", want)
		}
	}
	if strings.Contains(body, "House tote") || strings.Contains(body, "$20.00") {
		t.Error("the other business sees the owner's records")
	}

	if rec := upload(memberB, site, sample); rec.Code != http.StatusForbidden || strings.Contains(rec.Body.String(), "215.75") {
		t.Errorf("member POST: %d", rec.Code)
	}
	if rec := upload(ownerB, "https://elsewhere.test", sample); rec.Code != http.StatusForbidden {
		t.Errorf("a form on another site: %d", rec.Code)
	}

	hostile := "Date,Barcode,Product,Category,Quantity,Net sales,Total cost\n2026-11-02,1,<script>alert(1)</script>,<img src=x onerror=alert(2)>,1,5.00,9.00\n" +
		"2026-11-02,2,Mug,Kitchen,1,5.00,2.00\n"
	rec = upload(ownerB, site, hostile)
	body = rec.Body.String()
	if rec.Code != http.StatusOK || !strings.Contains(body, "&lt;script&gt;alert(1)&lt;/script&gt;") || strings.Contains(body, "<script>alert(1)") || strings.Contains(body, "<img src=x") {
		t.Errorf("hostile names: %d, not shown as text", rec.Code)
	}

	// Headings that mean nothing: the page asks, and saves nothing either.
	rec = upload(ownerB, site, "Foo,Bar\nMug,12.50\nCup,3.00\n")
	if body = rec.Body.String(); rec.Code != http.StatusOK || !strings.Contains(body, `name="col-net"`) || !strings.Contains(body, ">Bar</option>") || strings.Contains(body, "12.50") {
		t.Errorf("unknown headings: %d, no choice of columns", rec.Code)
	}

	big := sample + strings.Repeat("2026-11-02,400000000015,Sample sparkling water,Drinks,1,2.00,0.16,0.90\r\n", handlers.MaxRegisterReportBytes/70)
	if rec := upload(ownerB, site, big); rec.Code != http.StatusRequestEntityTooLarge || !strings.Contains(rec.Body.String(), "larger than 3 MB") {
		t.Errorf("a file of %d bytes: %d", len(big), rec.Code)
	}
	if rec := upload(ownerB, site, ""); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "That file is empty") {
		t.Errorf("an empty file: %d", rec.Code)
	}

	for name, sum := range everyTable(t, ctx, pool) {
		if sum != before[name] {
			t.Errorf("table %s changed: %s, was %s", name, sum, before[name])
		}
	}
	for _, word := range []string{"Sample", "alert", "400000000015", "215.75", "week.csv"} {
		if strings.Contains(logged.String(), word) {
			t.Errorf("the log holds %q from the file", word)
		}
	}
}

// Rupees, not dollars, for a business that keeps its books in them.
func TestRegisterReportCurrency(t *testing.T) {
	ctx := context.Background()
	b, _, _ := currencyOwner(t, ctx, "e2e_register_report_npr", "NP", "NPR")
	page := b.page("/register-report")
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	f, _ := mw.CreateFormFile("file", "week.csv")
	fmt.Fprint(f, b.page("/register-report/sample.csv"), "2026-11-07,400000000060,Sample rug,Gifts,1,150000.00,0,120000.00\r\n")
	mw.Close()
	req := httptest.NewRequest(http.MethodPost, "https://app.test/register-report", &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("Origin", "https://app.test")
	for name, value := range b.cookies {
		req.AddCookie(&http.Cookie{Name: name, Value: value})
	}
	rec := httptest.NewRecorder()
	b.app.ServeHTTP(rec, req)
	page += rec.Body.String()
	if !strings.Contains(page, "Rs 1,50,215.75") {
		t.Error("the sales aren't in rupees")
	}
	if text := scriptOrStyle.ReplaceAllString(page, ""); dollarAmount.MatchString(text) {
		t.Errorf("a dollar amount: %q", dollarAmount.FindString(text))
	}
}
