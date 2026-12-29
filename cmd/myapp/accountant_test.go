package main

// #1537: an outside accountant reads the books and nothing else.

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"aumkeeper/api/handlers"
	"aumkeeper/db"
	"aumkeeper/internal/config"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"

	"github.com/jackc/pgx/v5/pgxpool"
)

// books is a business with something on every page an accountant opens.
type books struct {
	t          *testing.T
	ctx        context.Context
	pool       *pgxpool.Pool
	app        http.Handler
	mail       *captureMailer
	owner      *browser
	acct       domain.Account
	ws         int
	accountant *browser
	accID      int
	// Records of the business.
	order, openOrder, invoice, product, customer, staff, purchase, supplier, ledger int
}

const accountantEmail = "books@ledger.test"

func newBooks(t *testing.T, schema string) *books {
	t.Helper()
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	t.Setenv("BASE_URL", "https://app.test")
	// Everything that is mounted only when configured is mounted.
	t.Setenv("ANTHROPIC_API_KEY", "test-key")
	t.Setenv("AI_SPEND_KILL", "true")
	t.Setenv("STOREFRONT_ORDERS_ENABLED", "true")
	t.Setenv("CHECKOUT_SIGNING_KEY", strings.Repeat("k", 40))
	t.Setenv("STORE_PIN_KEY", "test-store-pin-key-0123456789abcdef")
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, schema)
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	b := &books{t: t, ctx: ctx, pool: pool, mail: &captureMailer{}}
	b.acct = newAccount(t, ctx, pool, "owner@shop.test")
	b.ws = b.acct.Workspace.ID
	b.exec(`UPDATE workspaces SET name = 'Tea Corner', sales_tax_rate = 8.25 WHERE id = $1`, b.ws)
	b.acct.Workspace.Name = "Tea Corner"

	repos := repository.New(pool)
	carl, err := services.NewCustomerService(repository.NewCustomerRepository(repos)).CreateCustomer(ctx, domain.Customer{WorkspaceID: b.ws, FirstName: "Carl", LastName: "Buyer", Email: "carl@client.test"})
	b.must(err)
	tea, err := services.NewProductService(repository.NewProductRepository(repos)).CreateProduct(ctx, domain.Product{WorkspaceID: b.ws, SKU: "TEA", Name: "Green tea", Price: 10, Cost: 4, StockQuantity: 50})
	b.must(err)
	orders := services.NewOrderService(repository.NewOrderRepository(repos), nil)
	o, err := orders.CreateOrder(ctx, domain.Order{WorkspaceID: b.ws, CustomerID: carl.ID, Items: []domain.OrderItem{{ProductID: tea.ID, Quantity: 2}}})
	b.must(err)
	open, err := orders.CreateOrder(ctx, domain.Order{WorkspaceID: b.ws, CustomerID: carl.ID, Items: []domain.OrderItem{{ProductID: tea.ID, Quantity: 1}}})
	b.must(err)
	inv, err := services.NewInvoiceService(repository.NewInvoiceRepository(repos), nil).CreateInvoice(ctx, b.ws, o.ID)
	b.must(err)
	b.customer, b.product, b.order, b.openOrder, b.invoice = carl.ID, tea.ID, o.ID, open.ID, inv.ID
	b.exec(`UPDATE orders SET status = 'fulfilled' WHERE id = $1`, o.ID)
	// Dated the business's day, as the pages read it: the database's day is
	// UTC, a day ahead for some hours of every night.
	day := time.Now().In(config.Location())
	b.exec(`INSERT INTO invoice_payments (workspace_id, invoice_id, paid_on, amount, method) VALUES ($1, $2, $3::date, 5, 'cash')`, b.ws, inv.ID, day)
	b.ledger = b.id(`INSERT INTO ledger_entries (workspace_id, entry_date, kind, category, description, amount) VALUES ($1, $2::date, 'expense', 'Rent', 'Shop rent', 700) RETURNING id`, b.ws, day)

	// Two people whose pay an accountant must not see, and their pay run.
	b.staff = b.id(`INSERT INTO staff (workspace_id, first_name, last_name, job_role, email, status, wage, payment_frequency) VALUES ($1, 'Pema', 'Wagesworth', 'Clerk', 'pema@shop.test', 'active', 23.77, 'hourly') RETURNING id`, b.ws)
	b.id(`INSERT INTO staff (workspace_id, first_name, last_name, job_role, email, status, wage, payment_frequency) VALUES ($1, 'Tashi', 'Paysworth', 'Clerk', 'tashi@shop.test', 'active', 31.13, 'hourly') RETURNING id`, b.ws)
	b.id(`INSERT INTO payroll_runs (workspace_id, period_start, period_end, total_gross, status, paid_on) VALUES ($1, $2::date - 7, $2::date - 1, 549.00, 'paid', $2::date) RETURNING id`, b.ws, day)

	sup, err := repository.CreateSupplier(ctx, pool, b.ws, repository.SupplierInput{Name: "Hill Leaf"}, b.acct.User)
	b.must(err)
	po, err := repository.CreatePurchaseOrder(ctx, pool, b.ws, repository.PurchaseOrderInput{SupplierID: sup.ID, Key: "books-order-key-000001",
		Lines: []repository.POLineInput{{ProductID: tea.ID, Units: 10, UnitCostCents: 300}}}, b.acct.User)
	b.must(err)
	_, err = repository.ApprovePurchaseOrder(ctx, pool, b.ws, po.ID, b.acct.User)
	b.must(err)
	po, err = repository.GetPurchaseOrder(ctx, pool, b.ws, po.ID)
	b.must(err)
	_, err = repository.ReceivePurchaseOrder(ctx, pool, b.ws, po.ID, repository.POReceiveInput{Key: "books-receive-key-0001", Lines: []repository.POReceiveLine{{LineID: po.Lines[0].ID, Units: 6}}}, b.acct.User)
	b.must(err)
	_, err = repository.RecordSupplierBill(ctx, pool, b.ws, po.ID, repository.POBillInput{Cents: 1800, InvoiceRef: "HL-77", Key: "books-bill-key-000001", On: time.Now().In(config.Location())}, b.acct.User)
	b.must(err)
	b.purchase, b.supplier = int(po.ID), int(sup.ID)

	b.app = secureHandler(buildRoutesWithMailer(nprRenderer(t), pool, b.mail), false)
	b.owner = b.signIn(b.acct.User)
	// Invited and accepted as in real life.
	b.invite(accountantEmail, domain.RoleAccountant)
	b.accountant = b.accept()
	b.accID = b.id(`SELECT id FROM users WHERE email = $1`, accountantEmail)
	return b
}

func (b *books) must(err error) {
	b.t.Helper()
	if err != nil {
		b.t.Fatal(err)
	}
}

func (b *books) exec(sql string, args ...any) {
	b.t.Helper()
	_, err := b.pool.Exec(b.ctx, sql, args...)
	b.must(err)
}

func (b *books) id(sql string, args ...any) (n int) {
	b.t.Helper()
	if err := b.pool.QueryRow(b.ctx, sql, args...).Scan(&n); err != nil {
		b.t.Fatalf("%s: %v", sql, err)
	}
	return n
}

func (b *books) signIn(u domain.User) *browser {
	b.t.Helper()
	token := fmt.Sprintf("%043d", time.Now().UnixNano())
	b.must(repository.NewAccountRepository(repository.New(b.pool)).CreateSession(b.ctx, u.ID, scheduleTokenHash(token), nowPlusHour()))
	return &browser{t: b.t, app: b.app, cookies: map[string]string{handlers.SessionCookie: token}}
}

func (b *books) invite(email, role string) {
	b.t.Helper()
	b.owner.expect(http.MethodPost, "/team/invite", url.Values{"email": {email}, "role": {role}}, "/team", "msg", "sent")
}

// accept opens the last invitation sent and joins.
func (b *books) accept() *browser {
	b.t.Helper()
	token := regexp.MustCompile(`/invite\?token=(\S+)`).FindStringSubmatch(b.mail.sent[len(b.mail.sent)-1].Body)[1]
	who := &browser{t: b.t, app: b.app, cookies: map[string]string{}}
	who.expect(http.MethodPost, "/invite", url.Values{"token": {token}}, handlers.AccountantHome, "", "")
	return who
}

// refusal is what the guard answers, so a handler's own 403 isn't mistaken
// for it, nor the guard's for a handler's.
var refusal = regexp.MustCompile(`accountant's access|An accountant can read the books`)

func isRefusal(code int, body string) bool {
	return code == http.StatusForbidden && refusal.MatchString(body)
}

// TestAccountantRoutes tries every route the app registers, with every
// method, as an accountant. testdata/accountant_routes.txt says what each is;
// a route that isn't there fails the test.
func TestAccountantRoutes(t *testing.T) {
	b := newBooks(t, "e2e_acct_routes")
	file, err := os.ReadFile("testdata/accountant_routes.txt")
	b.must(err)
	class := map[string]string{}
	for _, line := range strings.Split(string(file), "\n") {
		if line = strings.TrimSpace(line); line == "" || line[0] == '#' {
			continue
		}
		kind, pattern, _ := strings.Cut(line, " ")
		class[strings.TrimSpace(pattern)] = kind
	}
	supplier := b.id(`SELECT id FROM suppliers WHERE workspace_id = $1`, b.ws)
	// What an accountant may do on the open routes. Everything else on them
	// is refused.
	allowed := map[string]bool{
		"GET /executive": true, "GET /executive/export.csv": true, "GET /executive/tax": true, "GET /settings/business/tax-categories": true, "GET /ledger": true,
		"GET /cash-drawer": true, "GET /cash-opening": true,
		"GET /orders": true, "GET " + fmt.Sprintf("/orders/%d/receipt", b.order): true,
		"GET /invoices": true, "GET " + fmt.Sprintf("/invoices/%d.pdf", b.invoice): true,
		"GET /purchasing": true, "GET " + fmt.Sprintf("/purchasing/orders/%d", b.purchase): true,
		"GET /purchasing/suppliers": true, "GET " + fmt.Sprintf("/purchasing/suppliers/%d", supplier): true,
		"GET /purchasing/payables": true, "GET /purchasing/payables.csv": true, "GET " + fmt.Sprintf("/purchasing/suppliers/%d/statement", b.supplier): true,
		"GET /settings/business": true, "GET /settings/business/summary": true, "GET /settings/business/summary.csv": true,
		"POST /settings/business/preview": true,
		"GET /account/two-factor":         true, "POST /account/two-factor/setup": true, "POST /account/two-factor/confirm": true,
		"POST /account/two-factor/recovery-codes": true, "POST /account/two-factor/disable": true,
	}
	paths := map[string][]string{ // the pages under a pattern that takes a subtree or an id
		"/orders/":        {fmt.Sprintf("/orders/%d/receipt", b.order), fmt.Sprintf("/orders/%d/status", b.openOrder), "/orders/x/receipt"},
		"/invoices/":      {fmt.Sprintf("/invoices/%d.pdf", b.invoice), fmt.Sprintf("/invoices/%d/status", b.invoice), fmt.Sprintf("/invoices/%d/payments", b.invoice), fmt.Sprintf("/invoices/%d/payments/1/delete", b.invoice), fmt.Sprintf("/invoices/%d/email", b.invoice), "/invoices/reminders"},
		"/ledger/":        {fmt.Sprintf("/ledger/%d/delete", b.ledger), "/ledger/close-books", "/ledger/reopen-books"},
		"/customers/":     {fmt.Sprintf("/customers/%d", b.customer), fmt.Sprintf("/customers/%d/statement", b.customer), fmt.Sprintf("/customers/%d/edit", b.customer)},
		"/products/":      {fmt.Sprintf("/products/%d", b.product), fmt.Sprintf("/products/%d/edit", b.product)},
		"/data/":          {"/data/export.zip", "/data/delete", "/data/timezone"},
		"/team/":          {"/team/invite", "/team/revoke", "/team/remove", "/team/role"},
		"/billing/":       {"/billing/portal", "/billing/checkout", "/billing/order"},
		"/payroll/":       {"/payroll/1/paid"},
		"/myday/":         {"/myday/clock"},
		"/addorder/":      {"/addorder/tax", "/addorder/placed"},
		"/admin/billing/": {"/admin/billing/activate"}, "/admin/feedback/": {"/admin/feedback/1"},
		"/account/two-factor/":                     {"/account/two-factor/setup", "/account/two-factor/confirm", "/account/two-factor/recovery-codes", "/account/two-factor/disable", "/account/two-factor/require"},
		"GET /purchasing/suppliers/{id}":           {fmt.Sprintf("/purchasing/suppliers/%d", supplier)},
		"POST /purchasing/suppliers/{id}":          {fmt.Sprintf("/purchasing/suppliers/%d", supplier)},
		"GET /purchasing/orders/{id}":              {fmt.Sprintf("/purchasing/orders/%d", b.purchase)},
		"POST /purchasing/orders/{id}":             {fmt.Sprintf("/purchasing/orders/%d", b.purchase)},
		"GET /purchasing/suppliers/{id}/statement": {fmt.Sprintf("/purchasing/suppliers/%d/statement", b.supplier)},
		"/auth/":                         {"/auth/verify"},
		"/static/":                       {"/static/css/tokens.css"},
		"GET /assistant/practice/":       {"/assistant/practice/"},
		"POST /admin/success/incidents/": {"/admin/success/incidents/1/done"},
	}
	placeholder := regexp.MustCompile(`\{[^}]+\}`)
	before := b.snapshot()
	tried, reached := 0, map[string]bool{}
	seen := map[string]bool{}
	for _, mux := range *appRoutes.Load() {
		for _, pattern := range mux.patterns {
			seen[pattern] = true
			kind := class[pattern]
			if kind == "" {
				t.Errorf("route %q isn't classified: decide whether an accountant may use it and add it to testdata/accountant_routes.txt", pattern)
				continue
			}
			method, path, only := strings.Cut(pattern, " ")
			if !only {
				path = pattern
			}
			methods := []string{http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete}
			if only && method == http.MethodGet {
				methods = []string{http.MethodGet, http.MethodHead}
			} else if only {
				methods = []string{method}
			}
			for _, p := range append(paths[pattern], placeholder.ReplaceAllString(path, "1")) {
				for _, m := range methods {
					if kind == "public" {
						// Not the business's: signing in isn't asked for.
						if m == http.MethodGet && path != "/onboarding" {
							out := &browser{t: t, app: b.app, cookies: map[string]string{}}
							if loc := out.do(m, p, nil).Header().Get("Location"); strings.Contains(loc, "err=signin") {
								t.Errorf("%s %s is called public but asks for sign-in", m, p)
							}
						}
						continue
					}
					tried++
					// A session for each try: confirming or signing out ends one.
					who := b.signIn(domain.User{ID: b.accID})
					rec := who.do(m, p, nil)
					refused := isRefusal(rec.Code, rec.Body.String())
					if m == http.MethodHead {
						refused = rec.Code == http.StatusForbidden
					}
					key := strings.Replace(m, http.MethodHead, http.MethodGet, 1) + " " + p
					switch {
					case p == "/dashboard" && (m == http.MethodGet || m == http.MethodHead):
						if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != handlers.AccountantHome {
							t.Errorf("%s %s: %d %q, want the reports", m, p, rec.Code, rec.Header().Get("Location"))
						}
					case kind == "open" && allowed[key]:
						reached[key] = true
						if refused {
							t.Errorf("%s %s should be open to an accountant", m, p)
						}
					case !refused:
						t.Errorf("%s %s (%s): got %d %q, want it refused", m, p, kind, rec.Code, rec.Header().Get("Location"))
					}
				}
			}
		}
	}
	for pattern := range class {
		if !seen[pattern] {
			t.Errorf("testdata/accountant_routes.txt lists %q, which the app doesn't register", pattern)
		}
	}
	for key := range allowed {
		if !reached[key] {
			t.Errorf("%s is meant for accountants but no open route serves it", key)
		}
	}
	if after := b.snapshot(); after != before {
		t.Errorf("an accountant changed the business:\n%s\n%s", before, after)
	}
	if len(seen) < 250 || tried < 500 {
		t.Errorf("only %d routes and %d requests tried", len(seen), tried)
	}

	// A role this release doesn't know, as a later one might add, opens
	// nothing at all.
	b.exec(`UPDATE workspace_members SET role = 'auditor' WHERE user_id = $1`, b.accID)
	for _, p := range []string{"/dashboard", "/executive", "/orders", "/customers", "/team", "/account/two-factor"} {
		if rec := b.signIn(domain.User{ID: b.accID}).do(http.MethodGet, p, nil); rec.Code != http.StatusForbidden {
			t.Errorf("unknown role GET %s: %d", p, rec.Code)
		}
	}
}

// snapshot is what an accountant must never change.
func (b *books) snapshot() (s string) {
	b.t.Helper()
	b.must(b.pool.QueryRow(b.ctx, `SELECT concat_ws('|',
		(SELECT string_agg(id || status || total, ',' ORDER BY id) FROM orders WHERE workspace_id = $1),
		(SELECT string_agg(id || status || amount_paid, ',' ORDER BY id) FROM invoices WHERE workspace_id = $1),
		(SELECT count(*) FROM invoice_payments WHERE workspace_id = $1),
		(SELECT string_agg(id || name || price || stock_quantity, ',' ORDER BY id) FROM products WHERE workspace_id = $1),
		(SELECT count(*) FROM customers WHERE workspace_id = $1), (SELECT count(*) FROM staff WHERE workspace_id = $1),
		(SELECT count(*) FROM ledger_entries WHERE workspace_id = $1), (SELECT count(*) FROM tasks WHERE workspace_id = $1),
		(SELECT string_agg(user_id || role || finance_settings, ',' ORDER BY user_id) FROM workspace_members WHERE workspace_id = $1),
		(SELECT count(*) FROM invitations WHERE workspace_id = $1), (SELECT count(*) FROM storefronts WHERE workspace_id = $1),
		(SELECT string_agg(id || status, ',' ORDER BY id) FROM purchase_orders WHERE workspace_id = $1),
		(SELECT count(*) FROM accounting_journals WHERE workspace_id = $1),
		(SELECT count(*) FROM payroll_runs WHERE workspace_id = $1), (SELECT count(*) FROM cash_drawer_days WHERE workspace_id = $1),
		(SELECT count(*) FROM business_finance_changes WHERE workspace_id = $1),
		(SELECT name || sales_tax_rate || prices_include_tax || tax_number || require_two_factor FROM workspaces WHERE id = $1),
		(SELECT status || plan FROM subscriptions WHERE workspace_id = $1), (SELECT count(*) FROM audit_events WHERE workspace_id = $1))`, b.ws).Scan(&s))
	return s
}

// Each page opens with its figures, and without a form or link the server
// would refuse, anyone's pay, or Aum.
func TestAccountantPages(t *testing.T) {
	b := newBooks(t, "e2e_acct_pages")
	pages := map[string]string{ // and something it must show
		"/executive": "Net sales",
		"/ledger":    "Shop rent",
		"/orders":    "Green tea",
		fmt.Sprintf("/orders/%d/receipt", b.order): "Green tea",
		"/invoices":   "Carl Buyer",
		"/purchasing": "Hill Leaf",
		fmt.Sprintf("/purchasing/orders/%d", b.purchase):              "HL-77",
		"/purchasing/payables":                                        "What you owe",
		fmt.Sprintf("/purchasing/suppliers/%d/statement", b.supplier): "Hill Leaf",
		"/cash-drawer":        "No opening cash is recorded",
		"/cash-opening":       "Opening cash adjustment",
		"/settings/business":  "Business settings",
		"/account/two-factor": "Two-factor sign-in",
	}
	links := regexp.MustCompile(`(?:href|action)="(/[^"#]*)`)
	forms := regexp.MustCompile(`(?is)<form\b[^>]*>`)
	ownLinks := func(path string) (out []string) {
		page := b.accountant.page(path)
		for _, m := range links.FindAllStringSubmatch(page, -1) {
			if p := strings.ReplaceAll(m[1], "&amp;", "&"); !strings.HasPrefix(p, "/static/") {
				out = append(out, p)
			}
		}
		return out
	}
	for path, shows := range pages {
		page := b.accountant.page(path)
		if !strings.Contains(page, shows) {
			t.Errorf("%s doesn't show %q", path, shows)
		}
		for _, private := range []string{"Wagesworth", "Paysworth", "23.77", "31.13", "pema@", "ask-aum", "/assistant/", `action="/feedback"`, "Hours worked"} {
			if strings.Contains(page, private) {
				t.Errorf("%s shows %q", path, private)
			}
		}
		for _, form := range forms.FindAllString(page, -1) {
			if !regexp.MustCompile(`(?i)method="?get|action="/(auth/logout|account/two-factor/setup)"`).MatchString(form) {
				t.Errorf("%s has a form for something an accountant can't do: %s", path, form)
			}
		}
		for _, link := range ownLinks(path) {
			if strings.HasPrefix(link, "/auth/") || strings.HasPrefix(link, "/account/two-factor/") {
				continue // forms, checked above
			}
			if rec := b.accountant.do(http.MethodGet, link, nil); rec.Code == http.StatusForbidden || rec.Code == http.StatusNotFound {
				t.Errorf("%s links to %s, which answers %d", path, link, rec.Code)
			}
		}
	}
	if page := b.accountant.page("/ledger"); !strings.Contains(page, "Pay run") || !strings.Contains(page, "549.00") || strings.Contains(page, `href="/payroll`) {
		t.Error("the ledger should show the pay run as one total, with no way into payroll")
	}
	// Downloads.
	today := time.Now()
	period := "from=" + today.AddDate(0, 0, -30).Format(time.DateOnly) + "&to=" + today.AddDate(0, 0, 1).Format(time.DateOnly)
	for path, want := range map[string]string{
		"/executive/export.csv?kind=sales&" + period:    "Net sales",
		"/executive/export.csv?kind=payments&" + period: "Cash",
		"/ledger?format=csv&" + period:                  "Shop rent",
		"/settings/business/summary.csv":                "Tea Corner",
		"/settings/business/summary?download=1":         "Tea Corner",
		fmt.Sprintf("/invoices/%d.pdf", b.invoice):      "%PDF",
	} {
		if body := b.accountant.page(path); !strings.Contains(body, want) || strings.Contains(body, "Wagesworth") {
			t.Errorf("GET %s: missing %q or shows staff", path, want)
		}
	}
	// The owner's pages kept what the accountant's lost.
	for path, want := range map[string]string{
		"/executive": "Hours worked", "/ledger": `action="/ledger"`, "/orders": `action="/invoices"`, "/invoices": "Record a payment",
		"/purchasing": "Add a supplier", "/cash-drawer": "Record opening cash", "/settings/business": "Change these settings",
		fmt.Sprintf("/purchasing/orders/%d", b.purchase): "Receive delivery", fmt.Sprintf("/orders/%d/receipt", b.order): "New sale",
	} {
		if !strings.Contains(b.owner.page(path), want) {
			t.Errorf("the owner's %s lost %q", path, want)
		}
	}

	// A person's browser gets a page with a way back; a script gets text.
	req := func(method, path string) string {
		r, _ := http.NewRequest(method, "https://app.test"+path, nil)
		r.Header.Set("Accept", "text/html")
		r.Header.Set("Origin", "https://app.test")
		r.AddCookie(&http.Cookie{Name: handlers.SessionCookie, Value: b.accountant.cookies[handlers.SessionCookie]})
		rec := httptest.NewRecorder()
		b.app.ServeHTTP(rec, r)
		return rec.Body.String()
	}
	if page := req(http.MethodGet, "/customers"); !strings.Contains(page, `href="/executive"`) || !strings.Contains(page, "part of an accountant") {
		t.Error("a refused page has no way back")
	}
	if page := req(http.MethodPost, "/products"); !strings.Contains(page, "Nothing was saved") {
		t.Error("a refused save doesn't say so")
	}
}

// The financial settings: read always, changed only while an owner allows it.
func TestAccountantFinanceSettings(t *testing.T) {
	b := newBooks(t, "e2e_acct_finance")
	allow := func(who *browser, id int, on string) int {
		t.Helper()
		return who.do(http.MethodPost, settingsPath+"/access", url.Values{"user": {itoa(id)}, "allow": {on}}).Code
	}
	form := settingsForm(b.owner, "rate", "9")
	refuse := func(when string) {
		t.Helper()
		before := b.snapshot()
		if rec := b.accountant.do(http.MethodPost, settingsPath, form); rec.Code != http.StatusForbidden {
			t.Errorf("%s: save answered %d", when, rec.Code)
		}
		if allow(b.accountant, b.accID, "1") != http.StatusForbidden {
			t.Errorf("%s: an accountant allowed themselves", when)
		}
		if rec := b.accountant.do(http.MethodPost, "/addorder/tax", url.Values{"rate": {"1"}}); rec.Code != http.StatusForbidden {
			t.Errorf("%s: the rate on New sale answered %d", when, rec.Code)
		}
		if after := b.snapshot(); after != before {
			t.Errorf("%s: something changed:\n%s\n%s", when, before, after)
		}
	}
	refuse("before")
	if page := b.accountant.page(settingsPath); !strings.Contains(page, "What a sale looks like") || strings.Contains(page, `name="rate"`) {
		t.Error("an accountant who may not change the settings should see the example and no form")
	}
	if rec := b.accountant.do(http.MethodPost, settingsPath+"/preview", form); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "109.00") {
		t.Errorf("preview: %d", rec.Code)
	}
	if !strings.Contains(b.owner.page(settingsPath), accountantEmail+", accountant") {
		t.Error("the owner isn't offered the accountant")
	}

	if code := allow(b.owner, b.accID, "1"); code != http.StatusSeeOther {
		t.Fatalf("allow: %d", code)
	}
	saveSettings(b.accountant, "rate", "9")
	if allow(b.accountant, b.accID, "0") != http.StatusForbidden {
		t.Error("an allowed accountant chose who is allowed")
	}
	if rec := b.accountant.do(http.MethodPost, "/addorder/tax", url.Values{"rate": {"1"}}); rec.Code != http.StatusForbidden {
		t.Errorf("an allowed accountant reached New sale: %d", rec.Code)
	}
	if n := b.id(`SELECT count(*) FROM business_finance_changes WHERE workspace_id = $1 AND actor_label = $2 AND actor_role = 'accountant' AND new_value = '9'`, b.ws, accountantEmail); n != 1 {
		t.Errorf("the change is recorded %d times as the accountant's", n)
	}
	if !strings.Contains(b.owner.page(settingsPath), accountantEmail+" (accountant)") {
		t.Error("the history doesn't say an accountant changed it")
	}

	// Stopped with the page open: the save is refused.
	form = settingsForm(b.accountant, "rate", "2")
	allow(b.owner, b.accID, "0")
	refuse("after the owner stopped it")

	// What they were allowed doesn't follow them into another role.
	allow(b.owner, b.accID, "1")
	b.owner.expect(http.MethodPost, "/team/role", url.Values{"user": {itoa(b.accID)}, "role": {"admin"}}, "/team", "msg", "changed")
	if b.id(`SELECT count(*) FROM workspace_members WHERE user_id = $1 AND finance_settings`, b.accID) != 0 {
		t.Error("the permission followed the accountant into the admin role")
	}
	if rec := b.accountant.do(http.MethodGet, "/customers", nil); rec.Code != http.StatusOK {
		t.Errorf("made an admin, customers answer %d", rec.Code)
	}
	b.owner.expect(http.MethodPost, "/team/role", url.Values{"user": {itoa(b.accID)}, "role": {"accountant"}}, "/team", "msg", "changed")
	if rec := b.accountant.do(http.MethodGet, "/customers", nil); rec.Code != http.StatusForbidden {
		t.Errorf("made an accountant again, the same session still opens customers: %d", rec.Code)
	}
}

// Who can invite an accountant, what the invitation says, one email address in
// one business, and removal.
func TestAccountantInvitedAndRemoved(t *testing.T) {
	b := newBooks(t, "e2e_acct_team")
	mail := b.mail.sent[len(b.mail.sent)-1].Body
	if !strings.Contains(mail, "as their accountant") || !strings.Contains(mail, services.AccountantSees) {
		t.Errorf("the invitation doesn't say what they'll see: %s", mail)
	}
	page := b.owner.page("/team")
	if !strings.Contains(page, `<option value="accountant"`) || !strings.Contains(page, "see what each person is paid") {
		t.Error("the owner's form doesn't offer an accountant, or say what they see")
	}
	if row := regexp.MustCompile(`(?s)<tr data-member="` + accountantEmail + `">.*?</tr>`).FindString(page); !strings.Contains(row, "accountant</span>") ||
		!strings.Contains(row, `action="/team/remove"`) || strings.Contains(row, `action="/team/role"`) {
		t.Errorf("the accountant's row on Team: %s", row)
	}

	// An admin can neither invite, cancel, promote nor remove one.
	admin := memberBrowser(t, b.app, b.pool, b.ws, domain.RoleAdmin)
	if strings.Contains(admin.page("/team"), `value="accountant"`) {
		t.Error("an admin is offered the accountant role")
	}
	before := b.snapshot()
	admin.expect(http.MethodPost, "/team/invite", url.Values{"email": {"x@ledger.test"}, "role": {"accountant"}}, "/team", "err", "owneronly")
	admin.expect(http.MethodPost, "/team/remove", url.Values{"user": {itoa(b.accID)}}, "/team", "err", "nochange")
	admin.expect(http.MethodPost, "/team/role", url.Values{"user": {itoa(b.accID)}, "role": {"member"}}, "/team", "err", "nochange")
	if b.snapshot() != before {
		t.Error("an admin changed the accountant")
	}
	b.invite("second@ledger.test", domain.RoleAccountant)
	pending := b.id(`SELECT id FROM invitations WHERE email = 'second@ledger.test'`)
	admin.expect(http.MethodPost, "/team/revoke", url.Values{"id": {itoa(pending)}}, "/team", "err", "owneronly")
	b.owner.expect(http.MethodPost, "/team/revoke", url.Values{"id": {itoa(pending)}}, "/team", "msg", "revoked")

	// Someone with their own business can't be invited to this one, and an
	// invitation sent before they made theirs isn't used: they stay the owner
	// of their business and nothing in this one.
	other := newAccount(t, b.ctx, b.pool, "other-owner@shop.test")
	b.owner.expect(http.MethodPost, "/team/invite", url.Values{"email": {"other-owner@shop.test"}, "role": {"accountant"}}, "/team", "err", "elsewhere")
	if page := b.owner.page("/team?err=elsewhere&role=accountant&email=other-owner@shop.test"); !strings.Contains(page, "ask your accountant for another address") || !strings.Contains(page, `<option value="accountant" selected`) {
		t.Error("the owner isn't told why, or the form forgot what was chosen")
	}
	b.invite("late@ledger.test", domain.RoleAccountant)
	token := regexp.MustCompile(`token=(\S+)`).FindStringSubmatch(b.mail.sent[len(b.mail.sent)-1].Body)[1]
	late := newAccount(t, b.ctx, b.pool, "late@ledger.test")
	joining := &browser{t: t, app: b.app, cookies: map[string]string{}}
	if page := joining.page("/invite?token=" + token); !strings.Contains(page, "as their accountant") || !strings.Contains(page, "see what each person is paid") {
		t.Error("the invitation page doesn't say what they'll see")
	}
	if rec := joining.do(http.MethodPost, "/invite", url.Values{"token": {token}}); rec.Code != http.StatusConflict {
		t.Errorf("an owner of another business joined: %d", rec.Code)
	}
	for _, who := range []domain.Account{other, late} {
		var role string
		var ws int
		b.must(b.pool.QueryRow(b.ctx, `SELECT role, workspace_id FROM workspace_members WHERE user_id = $1`, who.User.ID).Scan(&role, &ws))
		if role != domain.RoleOwner || ws != who.Workspace.ID {
			t.Errorf("%s is %s of %d", who.User.Email, role, ws)
		}
		if rec := b.signIn(who.User).do(http.MethodGet, "/customers", nil); rec.Code != http.StatusOK {
			t.Errorf("%s can't use their own business: %d", who.User.Email, rec.Code)
		}
	}

	// Memberships of two businesses (the app makes none today, but the
	// database can hold them): a session stays in the business it opened and
	// has that business's role only.
	b.exec(`INSERT INTO workspace_members (workspace_id, user_id, role) VALUES ($1, $2, 'accountant')`, b.ws, other.User.ID)
	own := b.signIn(other.User)
	if rec := own.do(http.MethodGet, "/customers", nil); rec.Code != http.StatusOK {
		t.Errorf("in their own business they are the owner: %d", rec.Code)
	}
	client := b.signIn(other.User)
	b.exec(`UPDATE sessions SET workspace_id = $1 WHERE token_hash = $2`, b.ws, scheduleTokenHash(client.cookies[handlers.SessionCookie]))
	if rec := client.do(http.MethodGet, "/customers", nil); rec.Code != http.StatusForbidden {
		t.Errorf("in the client's business they are an accountant: %d", rec.Code)
	}
	if !strings.Contains(client.page("/orders"), "Green tea") || strings.Contains(own.page("/orders"), "Green tea") {
		t.Error("the two businesses' orders are mixed")
	}

	// The accountant of this business and another one's records.
	b.exec(`INSERT INTO customers (workspace_id, first_name, last_name) VALUES ($1, 'Nora', 'Neighbour')`, late.Workspace.ID)
	theirs := b.id(`INSERT INTO orders (workspace_id, customer_id, number, status, subtotal, total, order_date)
		SELECT $1, id, 1, 'fulfilled', 5, 5, CURRENT_DATE FROM customers WHERE workspace_id = $1 RETURNING id`, late.Workspace.ID)
	if rec := b.accountant.do(http.MethodGet, fmt.Sprintf("/orders/%d/receipt", theirs), nil); rec.Code != http.StatusNotFound {
		t.Errorf("another business's receipt: %d", rec.Code)
	}
	for _, p := range []string{"/orders", "/invoices", "/executive", "/ledger"} {
		if strings.Contains(b.accountant.page(p), "Neighbour") {
			t.Errorf("%s shows another business", p)
		}
	}

	// Two-factor, when the business requires it, is required of them too.
	b.exec(`UPDATE workspaces SET require_two_factor = TRUE WHERE id = $1`, b.ws)
	b.accountant.expect(http.MethodGet, "/executive", nil, "/account/two-factor", "", "")
	b.exec(`UPDATE workspaces SET require_two_factor = FALSE WHERE id = $1`, b.ws)

	// Removed: every session they have ends at once.
	second := b.signIn(domain.User{ID: b.accID})
	second.page("/executive")
	b.owner.expect(http.MethodPost, "/team/remove", url.Values{"user": {itoa(b.accID)}}, "/team", "msg", "removed")
	for _, who := range []*browser{b.accountant, second} {
		for _, p := range []string{"/executive", "/ledger", "/settings/business/summary.csv"} {
			if rec := who.do(http.MethodGet, p, nil); rec.Code != http.StatusSeeOther || !strings.Contains(rec.Header().Get("Location"), "err=signin") {
				t.Errorf("removed accountant GET %s: %d %q", p, rec.Code, rec.Header().Get("Location"))
			}
		}
	}
	if rec := b.signIn(domain.User{ID: b.accID}).do(http.MethodGet, "/executive", nil); rec.Header().Get("Location") != "/onboarding" {
		t.Errorf("signing in again after removal: %d %q", rec.Code, rec.Header().Get("Location"))
	}

	// The audit history says each step was about an accountant, and by whom.
	history := b.owner.page("/data/audit")
	for _, want := range []string{"Added accountant invitation", "Changed accountant invitation", "Added accountant role", "Removed accountant role", accountantEmail} {
		if !strings.Contains(history, want) {
			t.Errorf("audit history is missing %q", want)
		}
	}
	if b.id(`SELECT count(*) FROM audit_events WHERE subject = 'accountant role' AND action = 'delete' AND actor_label = 'owner@shop.test' AND subject_id = $1`, b.accID) != 1 {
		t.Error("the removal isn't recorded once as the owner's")
	}
}
