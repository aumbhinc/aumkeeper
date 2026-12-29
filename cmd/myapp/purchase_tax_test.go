package main

// #1538: tax on purchases, from the choice on Business settings to the bill,
// the report and the accountant's files, as the owner sees it.

import (
	"context"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"

	"github.com/jackc/pgx/v5/pgxpool"
)

// taxOrder is an order of ten shawls at the unit cost given, delivered.
func taxOrder(t *testing.T, ctx context.Context, pool *pgxpool.Pool, acct domain.Account, unitCents int64) (path string, product int) {
	t.Helper()
	ws, by := acct.Workspace.ID, acct.User
	stamp := strconv.FormatInt(time.Now().UnixNano(), 10)
	p, err := services.NewProductService(repository.NewProductRepository(repository.New(pool))).CreateProduct(ctx, domain.Product{WorkspaceID: ws, SKU: "SHAWL" + stamp, Name: "Shawl", Price: 200})
	if err != nil {
		t.Fatal(err)
	}
	s, err := repository.CreateSupplier(ctx, pool, ws, repository.SupplierInput{Name: "Patan Weavers " + stamp}, by)
	if err != nil {
		t.Fatal(err)
	}
	o, err := repository.CreatePurchaseOrder(ctx, pool, ws, repository.PurchaseOrderInput{SupplierID: s.ID, Key: "order-key-" + stamp,
		Lines: []repository.POLineInput{{ProductID: p.ID, Units: 10, UnitCostCents: unitCents}}}, by)
	if err != nil {
		t.Fatal(err)
	}
	if o, err = repository.ApprovePurchaseOrder(ctx, pool, ws, o.ID, by); err != nil {
		t.Fatal(err)
	}
	if _, err := repository.ReceivePurchaseOrder(ctx, pool, ws, o.ID, repository.POReceiveInput{Key: "receive-key-" + stamp,
		Lines: []repository.POReceiveLine{{LineID: o.Lines[0].ID, Units: 10}}}, by); err != nil {
		t.Fatal(err)
	}
	return "/purchasing/orders/" + strconv.FormatInt(o.ID, 10), p.ID
}

var formTokenRE = regexp.MustCompile(`name="token" value="([^"]+)"`)

func TestPurchaseTaxOnPages(t *testing.T) {
	ctx := context.Background()
	b, acct, pool := currencyOwner(t, ctx, "e2e_ptax", "NP", "NPR")
	ws := acct.Workspace.ID
	has := func(what, page string, want ...string) {
		t.Helper()
		for _, w := range want {
			if !strings.Contains(page, strings.ReplaceAll(w, "'", "&#39;")) && !strings.Contains(page, w) {
				t.Errorf("%s: missing %q", what, w)
			}
		}
	}
	hasNot := func(what, page string, not ...string) {
		t.Helper()
		for _, w := range not {
			if strings.Contains(page, w) {
				t.Errorf("%s: shows %q", what, w)
			}
		}
	}
	order, product := taxOrder(t, ctx, pool, acct, 10000)
	productPage := "/products/" + strconv.Itoa(product)
	// Nothing is asked until the owner chooses.
	for _, path := range []string{order, "/purchasing", productPage, "/addproduct", "/executive"} {
		hasNot(path+" before a choice", b.page(path), `name="tax"`, `name="treatment"`, "Enter it with", "on sales and purchases")
	}

	// The choice says what it does and is confirmed on a second press.
	has("settings", b.page(settingsPath), "VAT on what you buy", "I can claim the VAT on purchases back", "I can't claim it back", "Confirm your choice with your accountant", "Some purchases are limited")
	rec := b.do(http.MethodPost, settingsPath, settingsForm(b, "step", "save", "purchase_tax", "recoverable"))
	has("question", rec.Body.String(), "Check this change", "from the next supplier bill on", "without VAT", "Bills already recorded stay as they are", "Check any order you have started", `name="purchase_tax" value="recoverable"`)
	hasNot("question about bills only", rec.Body.String(), "customers will pay", "An item priced")
	var saved int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM business_finance_settings`).Scan(&saved); err != nil || saved != 0 {
		t.Fatalf("saved before it was confirmed: %d, %v", saved, err)
	}
	if rec := b.do(http.MethodPost, settingsPath, settingsForm(b, "purchase_tax", "half")); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("an unknown answer: %d", rec.Code)
	}
	saveSettings(b, "purchase_tax", "recoverable", "registration", "not_registered")
	has("not registered", b.page(settingsPath), "VAT on purchases", "Claimed back, not a cost", "also that the business is not registered", "doesn't split it")
	saveSettings(b, "registration", "registered", "rate", "13")
	page := b.page(settingsPath)
	has("history", page, "VAT on purchases</strong>: Not recorded separately → Claimed back, not a cost")
	hasNot("registered", page, "also that the business is not registered")
	summary := b.page(settingsPath + "/summary")
	has("summary", summary, "Claimed back, not a cost", "how VAT on purchases is treated")
	if strings.Contains(summary[:strings.Index(summary, "Recent changes")], "Not recorded separately") {
		t.Error("the summary gives both answers")
	}

	// Where costs are typed, the page says how.
	for path, want := range map[string]string{"/purchasing": "Unit cost: Enter it without VAT", productPage + "?receive=1": "Enter it without VAT, which you claim back.", "/addproduct": "Enter it without VAT"} {
		has(path, b.page(path), want)
	}
	page = b.page(order)
	has("bill form", page, `name="tax" inputmode="decimal" value=""`, `name="treatment" value="recoverable"`, "Rs 1,000.00 arrived and isn't billed yet, and 13% of that is Rs 130.00, Rs 1,130.00 together", "The costs on this order should be without VAT", `name="amount" inputmode="decimal" value="" required`)
	bill := func(b *browser, fields ...string) (int, string, string) {
		t.Helper()
		form := url.Values{"action": {"bill"}, "token": {strings.Repeat("k", 10) + strconv.FormatInt(time.Now().UnixNano(), 10)}, "treatment": {"recoverable"}, "amount": {"1130.00"}, "tax": {"130.00"}, "invoice": {"PW-7"}}
		for i := 0; i < len(fields); i += 2 {
			form.Set(fields[i], fields[i+1])
		}
		rec := b.do(http.MethodPost, order, form)
		return rec.Code, rec.Header().Get("Location"), rec.Body.String()
	}
	for _, tc := range []struct {
		name string
		form []string
		code int
		want string
	}{
		{"not a number", []string{"tax", "abc"}, http.StatusBadRequest, "Enter the VAT on the bill"},
		{"negative", []string{"tax", "-1"}, http.StatusBadRequest, "Enter the VAT on the bill"},
		{"above the total", []string{"tax", "1130.01"}, http.StatusBadRequest, "The VAT can't be more than the bill's total."},
		{"tax forgotten", []string{"tax", ""}, http.StatusConflict, "If the total includes VAT, enter that too"},
		{"an old page", []string{"treatment", "in_cost"}, http.StatusConflict, "changed in Business settings after this page opened"},
		{"a page with no tax box", []string{"treatment", "", "tax", ""}, http.StatusConflict, "changed in Business settings after this page opened"},
	} {
		code, _, body := bill(b, tc.form...)
		if code != tc.code {
			t.Errorf("%s: %d", tc.name, code)
		}
		has(tc.name, body, tc.want, `name="amount" inputmode="decimal" value="1130.00"`, `value="PW-7"`)
	}
	token := formTokenRE.FindStringSubmatch(page)[1]
	for _, want := range []string{order + "?done=billed", order + "?done=billedDup"} {
		if code, loc, _ := bill(b, "token", token); code != http.StatusSeeOther || loc != want {
			t.Errorf("bill: %d %s, want %s", code, loc, want)
		}
	}
	page = b.page(order)
	has("order with its bill", page, "Rs 1,130.00", "VAT Rs 130.00, claimed back", "Rs 1,130.00 owed")
	hasNot("order with its bill", page, "probably entered")

	// Costs typed with VAT by mistake are pointed out, not hidden.
	wrong, _ := taxOrder(t, ctx, pool, acct, 11300)
	first := order
	order = wrong
	if code, _, _ := bill(b, "invoice", "PW-8"); code != http.StatusSeeOther {
		t.Fatalf("second bill: %d", code)
	}
	has("costs typed with VAT", b.page(wrong), "What arrived is Rs 130.00 more than the bills without VAT", "Correct the cost on each product")

	// The report, and the same numbers in the books.
	counterSale(t, b, product, 226)
	report := b.page("/executive")
	section := report[strings.Index(report, `id="tax-on-books"`):]
	section = section[:strings.Index(section, "</section>")]
	has("report", section, "VAT on sales and purchases", "From your records. Not a tax return.", "Rs 26.00", "Rs 260.00", "More to claim back than collected", "Rs 234.00")
	hasNot("report", section, "Other entries")
	files := businessExport(t, b)
	has("bills file", files["supplier_bills.csv"], "tax_cents,tax_treatment", ",13000,recoverable")
	has("settings file", files["business_settings.csv"], ",recoverable,")
	has("accounts file", files["accounting_accounts.csv"], "Tax recoverable on purchases")

	// Changing the choice leaves both bills as they were.
	saveSettings(b, "purchase_tax", "in_cost")
	has("old bill", b.page(first), "VAT Rs 130.00, claimed back", "The costs on this order should be with VAT included")
	has("report after the change", b.page("/executive"), `id="tax-on-books"`)
	kept, _ := taxOrder(t, ctx, pool, acct, 10000)
	order = kept
	code, _, body := bill(b, "treatment", "in_cost", "invoice", "PW-9")
	if code != http.StatusConflict {
		t.Errorf("bill above costs typed without VAT: %d", code)
	}
	has("costs typed without VAT", body, "when the order's costs were entered without VAT")
	if code, _, _ := bill(b, "treatment", "in_cost", "invoice", "PW-9", "ahead", "yes", "aheadReason", "Costs were without VAT"); code != http.StatusSeeOther {
		t.Errorf("accepted with a reason: %d", code)
	}
	has("costs typed without VAT", b.page(kept), "VAT Rs 130.00, part of the cost", "probably entered without VAT")

	// Others can't reach any of it.
	member := memberBrowser(t, b.app, pool, ws, domain.RoleMember)
	if code, _, _ := bill(member); code != http.StatusForbidden {
		t.Errorf("a member records a bill: %d", code)
	}
	// An admin keeps the books but can't change the rule without permission.
	admin := memberBrowser(t, b.app, pool, ws, domain.RoleAdmin)
	if rec := admin.do(http.MethodPost, settingsPath, settingsForm(b, "purchase_tax", "recoverable")); rec.Code != http.StatusForbidden {
		t.Errorf("an admin changed how tax is treated: %d", rec.Code)
	}
	has("admin's order page", admin.page(first), "claimed back")
	other := newAccount(t, ctx, pool, "neighbour@tax.test")
	if err := repository.NewAccountRepository(repository.New(pool)).CreateSession(ctx, other.User.ID, scheduleTokenHash(strings.Repeat("z", 43)), nowPlusHour()); err != nil {
		t.Fatal(err)
	}
	neighbour := &browser{t: t, app: b.app, cookies: map[string]string{"aumkeeper_session": strings.Repeat("z", 43)}}
	if code, _, _ := bill(neighbour, "treatment", ""); code != http.StatusNotFound {
		t.Errorf("another business bills this order: %d", code)
	}
	hasNot("another business's report", neighbour.page("/executive"), "tax-on-books")
}
