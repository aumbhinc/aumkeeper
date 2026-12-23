package main

import (
	"context"
	"fmt"
	"html"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"aumkeeper/db"
	"aumkeeper/internal/config"
	"aumkeeper/internal/digest"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/invoicemail"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

const (
	usBaselineDir    = "testdata/us_baseline"
	usBaselineUpdate = "UPDATE_US_BASELINE"
)

// TestUSBaseline records what a US business and its customers see wherever
// the app shows money, and fails when any of it changes (#1344). Making the
// app work in other currencies (#1332) must leave a US business exactly as
// it was.
//
// A made-up shop sells through the real routes. Each page's amounts, and the
// whole text of the invoice PDF, the catalog PDF and every email, are
// compared with a file in testdata/us_baseline. Dates, times and secret
// links are replaced by their kind, so the day of the run doesn't matter.
//
// After a change that is meant to show, rewrite the files and read the diff:
//
//	UPDATE_US_BASELINE=1 TEST_DATABASE_URL=... go test ./cmd/myapp -run '^TestUSBaseline$'
//
// Without a database, copy the new text from the failed CI run, which prints
// it in full. Amounts that scripts write in the browser aren't covered here;
// internal/dollarguard watches those.
func TestUSBaseline(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	const origin = "https://app.test"
	t.Setenv("BASE_URL", origin)
	t.Setenv("APP_ENV", "production")
	t.Setenv("STOREFRONT_BASE_DOMAIN", "")
	t.Setenv("STOREFRONT_ORDERS_ENABLED", "true")
	t.Setenv("CHECKOUT_SIGNING_KEY", strings.Repeat("u", 32))
	t.Setenv("ADMIN_EMAILS", "")
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_us_baseline")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}

	// The shop: four products, one of them over $1,000, a customer on
	// account, 8.25% sales tax and a live online store.
	repos := repository.New(pool)
	acct := newAccount(t, ctx, pool, "owner@baseline.example")
	ws := acct.Workspace.ID
	exec(`UPDATE workspaces SET name = 'Baseline Goods', sales_tax_rate = 8.25 WHERE id = $1`, ws)
	// New-order alerts go only to an owner whose email is confirmed.
	exec(`UPDATE users SET email_verified_at = now() WHERE id = $1`, acct.User.ID)
	products := repository.NewProductRepository(repos)
	ids := map[string]string{}
	for _, p := range []domain.Product{
		{SKU: "TEA", Name: "Breakfast tea", Price: 10, Cost: 4, StockQuantity: 50},
		{SKU: "MACHINE", Name: "Espresso machine", Price: 1234.5, Cost: 800.25, StockQuantity: 9},
		{SKU: "MINT", Name: "Mint", Price: 0.99, Cost: 0.1, StockQuantity: 200},
		{SKU: "HONEY", Name: "Honey", Price: 7.5, Cost: 3, StockQuantity: 1, ReorderLevel: 5},
	} {
		p.WorkspaceID, p.Unit, p.Category, p.Status = ws, "each", "Pantry", domain.ProductStatusActive
		made, err := products.Create(ctx, p, acct.User)
		must(err)
		ids[p.SKU] = strconv.Itoa(made.ID)
		must(repository.SaveOnlinePublishing(ctx, pool, ws, made.ID, repository.OnlinePublishing{
			Published: true, PriceCents: int64(p.Price*100 + 0.5), Pickup: true}))
	}
	must(repository.SaveStorefront(ctx, pool, ws, repository.Storefront{WorkspaceID: ws, Slug: "baseline-goods",
		DisplayName: "Baseline Goods", Description: "Tea and coffee.", ContactEmail: "hello@baseline.example",
		PickupAddress: "12 Main St, Austin, TX 78701", Enabled: true}))
	carl, err := repository.NewCustomerRepository(repos).Create(ctx, domain.Customer{WorkspaceID: ws, FirstName: "Carl", LastName: "Client",
		Company: "Client Cafe", Email: "carl@client.example", Street: "1 Elm St", City: "Austin", State: "Texas", ZipCode: "78701", Status: "active"})
	must(err)

	mailer := &captureMailer{}
	app := secureHandler(buildRoutesWithMailer(render.NewRenderer(loadTemplates(t), false), pool, mailer), false)
	token := strings.Repeat("u", 40) + "101"
	must(repository.NewAccountRepository(repos).CreateSession(ctx, acct.User.ID, scheduleTokenHash(token), time.Now().Add(time.Hour)))
	owner := &browser{t: t, app: app, cookies: map[string]string{"aumkeeper_session": token}}
	shopper := &browser{t: t, app: app, cookies: map[string]string{}}

	got := map[string]string{}
	record := func(name, text string) {
		t.Helper()
		if strings.TrimSpace(text) == "" {
			t.Errorf("%s: found nothing to compare", name)
		}
		got[name] = steadyText(text)
	}
	page := func(name string, b *browser, path string) string {
		t.Helper()
		body := b.page(path)
		record(name, pageMoney(body))
		return body
	}
	pdf := func(name, path string) {
		t.Helper()
		rec := owner.do(http.MethodGet, path, nil)
		if rec.Code != http.StatusOK || !strings.HasPrefix(rec.Body.String(), "%PDF") {
			t.Fatalf("GET %s: status %d, not a PDF", path, rec.Code)
		}
		record(name, pdfWords(t, rec.Body.Bytes()))
	}
	post := func(path string, form url.Values, want string) string {
		t.Helper()
		rec := owner.do(http.MethodPost, path, form)
		loc := rec.Header().Get("Location")
		if rec.Code != http.StatusSeeOther || !strings.HasPrefix(loc, want) || strings.Contains(loc, "error=") {
			t.Fatalf("POST %s: status %d, redirect %q, want 303 to %q\n%s", path, rec.Code, loc, want, pageMoney(rec.Body.String()))
		}
		return loc
	}
	number := regexp.MustCompile(`[0-9]+`)
	saleToken := func() string {
		t.Helper()
		m := regexp.MustCompile(`name="token" id="token" value="([^"]+)"`).FindStringSubmatch(owner.page("/addorder"))
		if m == nil {
			t.Fatal("the sale page has no submission token")
		}
		return m[1]
	}
	day := config.BusinessDate(time.Now(), config.Location())
	today := day.Format(time.DateOnly)
	between := "?" + url.Values{"from": {today}, "to": {today}}.Encode()

	// A cash sale at the counter: 2 teas and a mint, 20.99 + 1.73 tax.
	page("sale", owner, "/addorder")
	receipt := post("/addorder", url.Values{
		"token": {saleToken()}, "customer": {"walkin"}, "action": {"charge"},
		"product": {ids["TEA"], ids["MINT"]}, "quantity": {"2", "1"},
		"payMethod": {"cash"}, "payAmount": {"22.72"}, "tendered": {"40.00"},
	}, "/orders/")
	page("receipt", owner, receipt)

	// Two orders on account, both invoiced, the large one with discounts and
	// a part payment.
	invoice := func(form url.Values) string {
		t.Helper()
		form.Set("token", saleToken())
		form.Set("customer", strconv.Itoa(carl.ID))
		order := number.FindString(post("/addorder", form, "/orders?id="))
		return number.FindString(post("/invoices", url.Values{"order": {order}}, "/invoices?id="))
	}
	invoice(url.Values{"product": {ids["TEA"]}, "quantity": {"3"}})
	large := invoice(url.Values{"product": {ids["MACHINE"], ids["TEA"]}, "quantity": {"2", "5"}, "discount": {"10%", ""}, "orderDiscount": {"5.00"}})
	post("/invoices/"+large+"/payments", url.Values{
		"amount": {"1000"}, "method": {"check"}, "reference": {"1042"}, "paid_on": {today}, "requestKey": {"us-baseline-payment"},
	}, "/invoices")
	page("orders", owner, "/orders")
	page("invoices", owner, "/invoices?id="+large)
	pdf("invoice_pdf", "/invoices/"+large+".pdf")
	pdf("catalog_pdf", "/products/catalog.pdf")
	page("customer_statement", owner, "/customers/"+strconv.Itoa(carl.ID)+"/statement"+between)

	// A customer orders online.
	page("storefront", shopper, "/shop/baseline-goods")
	page("storefront_product", shopper, "/shop/baseline-goods/p/"+ids["MACHINE"])
	if rec := shopper.do(http.MethodPost, "/shop/baseline-goods/cart", url.Values{"qty_" + ids["MACHINE"]: {"1"}, "qty_" + ids["TEA"]: {"2"}}); rec.Code != http.StatusOK {
		t.Fatalf("add to cart: status %d", rec.Code)
	}
	page("storefront_cart", shopper, "/shop/baseline-goods/cart")
	quote := regexp.MustCompile(`name="quote" value="([^"]+)"`).FindStringSubmatch(page("storefront_checkout", shopper, "/shop/baseline-goods/cart/checkout"))
	if quote == nil {
		t.Fatal("checkout has no quote")
	}
	placed := shopper.do(http.MethodPost, "/shop/baseline-goods/cart/checkout", url.Values{
		"quote": {html.UnescapeString(quote[1])}, "name": {"Ana Lee"}, "email": {"ana@shopper.example"}, "phone": {"555-0100"},
	})
	if placed.Code != http.StatusCreated {
		t.Fatalf("place pickup order: status %d", placed.Code)
	}
	record("storefront_order_placed", pageMoney(placed.Body.String()))
	status := regexp.MustCompile(`href="(/shop/baseline-goods/order\?t=[^"]+)"`).FindStringSubmatch(placed.Body.String())
	if status == nil {
		t.Fatal("the order page has no status link")
	}
	page("storefront_order_status", shopper, html.UnescapeString(status[1]))
	for _, m := range mailer.sent {
		switch m.To {
		case "ana@shopper.example":
			record("email_pickup_customer", mailText(m))
		case acct.User.Email:
			record("email_pickup_owner", mailText(m))
		default:
			t.Errorf("unexpected email to %s: %s", m.To, m.Subject)
		}
	}

	// The books.
	post("/ledger", url.Values{"kind": {"expense"}, "date": {today}, "category": {"Rent"}, "description": {"Shop rent"}, "amount": {"$1,200.50"}}, "/ledger")
	page("ledger", owner, "/ledger"+between)
	page("reports", owner, "/executive"+between)
	page("dashboard", owner, "/dashboard")
	page("products", owner, "/products")
	page("product", owner, "/products/"+ids["MACHINE"])
	page("customers", owner, "/customers?customer="+strconv.Itoa(carl.ID))
	post("/cash-drawer", url.Values{"action": {"open"}, "date": {today}, "token": {"us-baseline-open"}, "amount": {"100"}}, "/cash-drawer")
	page("cash_drawer", owner, "/cash-drawer?date="+today)

	// Pay for a week that has ended wherever the clock stands now.
	week := services.NewPayrollService(repository.NewPayrollRepository(repos), repository.NewTimeEntryRepository(repos), nil).
		LastFullWeek(ctx).AddDate(0, 0, -7)
	var staff int
	must(pool.QueryRow(ctx, `INSERT INTO staff (workspace_id, first_name, last_name, job_role, email, wage, payment_frequency, status)
		VALUES ($1, 'Ann', 'Lee', 'Cashier', 'ann@baseline.example', 187.5, 'hourly', 'active') RETURNING id`, ws).Scan(&staff))
	in := week.AddDate(0, 0, 1).Add(17 * time.Hour)
	exec(`INSERT INTO time_entries (staff_id, clock_in, clock_out) VALUES ($1, $2, $3)`, staff, in, in.Add(7*time.Hour+30*time.Minute))
	page("payroll", owner, post("/payroll", url.Values{"start": {week.Format(time.DateOnly)}, "weeks": {"1"}}, "/payroll?id="))

	// Invoice emails sent by hand, then the two the app sends on its own once
	// the invoice is two days overdue.
	noon := day.Add(12 * time.Hour)
	box := &captureMailer{}
	sentMail := func(name string) {
		t.Helper()
		if len(box.sent) != 1 {
			t.Fatalf("%s: %d emails were sent, want 1", name, len(box.sent))
		}
		record(name, mailText(box.sent[0]))
		box.sent = nil
	}
	invoiceEmails := repository.NewInvoiceEmailStore(repos)
	invoiceMailer := &invoicemail.Mailer{Store: invoiceEmails, Mail: box, Now: func() time.Time { return noon },
		Invoices: services.InvoiceMailSource{InvoiceService: services.NewInvoiceService(repository.NewInvoiceRepository(repos), config.Location())}}
	largeID, err := strconv.Atoi(large)
	must(err)
	for _, reminder := range []bool{false, true} {
		_, err := invoiceMailer.Send(ctx, invoicemail.Request{WorkspaceID: ws, InvoiceID: largeID, Business: "Baseline Goods", Reminder: reminder, SentBy: acct.User.Email})
		must(err)
		sentMail(map[bool]string{false: "email_invoice", true: "email_invoice_reminder"}[reminder])
	}
	exec(`UPDATE invoices SET issue_date = $2, due_date = $3 WHERE id = $1`, largeID, day.AddDate(0, 0, -32), day.AddDate(0, 0, -2))
	post("/invoices/reminders", url.Values{"on": {"1"}}, "/invoices")
	_, err = invoiceMailer.RunReminders(ctx)
	must(err)
	sentMail("email_invoice_overdue")
	digests := &digest.Sender{Store: repository.NewDigestStore(repos), Mail: box, BaseURL: origin, Loc: time.UTC, Now: func() time.Time { return noon }}
	_, err = digests.RunOnce(ctx)
	must(err)
	sentMail("email_daily_digest")

	compareUSBaseline(t, got)
}

// compareUSBaseline checks each text against its file, both ways: a file
// nothing produces any more is a failure too.
func compareUSBaseline(t *testing.T, got map[string]string) {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(usBaselineDir, "*.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if os.Getenv(usBaselineUpdate) != "" {
		if err := os.MkdirAll(usBaselineDir, 0o755); err != nil {
			t.Fatal(err)
		}
		for _, f := range files {
			if err := os.Remove(f); err != nil {
				t.Fatal(err)
			}
		}
		for name, text := range got {
			if err := os.WriteFile(filepath.Join(usBaselineDir, name+".txt"), []byte(text), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		return
	}
	for _, f := range files {
		if name := strings.TrimSuffix(filepath.Base(f), ".txt"); got[name] == "" {
			t.Errorf("%s: the test no longer produces this text", f)
		}
	}
	names := make([]string, 0, len(got))
	for name := range got {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		text := got[name]
		file := filepath.Join(usBaselineDir, name+".txt")
		want, err := os.ReadFile(file)
		if err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		if string(want) != text {
			t.Errorf("a US business now sees something different: %s\n%s\nIf that is intended, this is the new file:\n%s",
				file, changedLines(string(want), text), text)
		}
	}
}

// changedLines lists the lines only one of the two texts has.
func changedLines(want, got string) string {
	count := map[string]int{}
	for _, l := range strings.Split(want, "\n") {
		count[l]++
	}
	var added, removed strings.Builder
	for _, l := range strings.Split(got, "\n") {
		if count[l] > 0 {
			count[l]--
			continue
		}
		fmt.Fprintf(&added, "+ %s\n", l)
	}
	for _, l := range strings.Split(want, "\n") {
		if count[l] > 0 {
			count[l]--
			fmt.Fprintf(&removed, "- %s\n", l)
		}
	}
	if added.Len()+removed.Len() == 0 {
		return "(the same lines in another order)"
	}
	return removed.String() + added.String()
}
