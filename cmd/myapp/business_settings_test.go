package main

// #1535: Business settings, from the page to the sale it changes.

import (
	"context"
	"encoding/csv"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

const settingsPath = "/settings/business"

func TestBusinessSettingsPermissions(t *testing.T) {
	t.Setenv("STORE_PIN_KEY", "test-store-pin-key-0123456789abcdef")
	ctx := context.Background()
	owner, acct, pool := currencyOwner(t, ctx, "e2e_biz_roles", "NP", "NPR")
	ws := acct.Workspace.ID
	admin := memberBrowser(t, owner.app, pool, ws, domain.RoleAdmin)
	member := memberBrowser(t, owner.app, pool, ws, domain.RoleMember)
	var adminID int
	if err := pool.QueryRow(ctx, `SELECT user_id FROM workspace_members WHERE workspace_id = $1 AND role = 'admin'`, ws).Scan(&adminID); err != nil {
		t.Fatal(err)
	}
	// A store device with a staff member signed in by PIN.
	var staffID int
	if err := pool.QueryRow(ctx, `INSERT INTO staff (workspace_id, first_name, last_name, job_role, email, status) VALUES ($1, 'Sam', 'Lee', 'Clerk', 'sam@tax.test', 'active') RETURNING id`, ws).Scan(&staffID); err != nil {
		t.Fatal(err)
	}
	owner.expect(http.MethodPost, "/store/pins/"+strconv.Itoa(staffID), url.Values{"pin": {"4831"}}, "/store/setup", "msg", "pin_set")
	store := &browser{t: t, app: owner.app, cookies: map[string]string{"aumkeeper_session": owner.cookies["aumkeeper_session"]}}
	store.expect(http.MethodPost, "/store/setup", url.Values{"name": {"Front till"}}, "/store", "msg", "ready")
	store.expect(http.MethodPost, "/store/signin", url.Values{"pin": {"4831"}}, "/myday", "msg", "store_hi")
	owner = &browser{t: t, app: owner.app, cookies: map[string]string{}}
	token := strings.Repeat("o", 43)
	if err := repository.NewAccountRepository(repository.New(pool)).CreateSession(ctx, acct.User.ID, scheduleTokenHash(token), nowPlusHour()); err != nil {
		t.Fatal(err)
	}
	owner.cookies["aumkeeper_session"] = token

	if _, err := services.NewProductService(repository.NewProductRepository(repository.New(pool))).CreateProduct(ctx, domain.Product{WorkspaceID: ws, SKU: "TEA", Name: "Tea", Price: 100, StockQuantity: 9}); err != nil {
		t.Fatal(err)
	}

	form := settingsForm(owner, "rate", "13", "number", "stolen")
	refused := func(who string, b *browser, get, post int) {
		t.Helper()
		for _, path := range []string{settingsPath, settingsPath + "/summary", settingsPath + "/summary.csv", settingsPath + "/summary?download=1"} {
			if rec := b.do(http.MethodGet, path, nil); rec.Code != get || strings.Contains(rec.Body.String(), "PAN/VAT") {
				t.Errorf("%s GET %s: %d", who, path, rec.Code)
			}
		}
		for path, f := range map[string]url.Values{settingsPath: form, settingsPath + "/preview": form,
			settingsPath + "/access": {"user": {strconv.Itoa(adminID)}, "allow": {"1"}}, "/addorder/tax": {"rate": {"9"}}} {
			if rec := b.do(http.MethodPost, path, f); rec.Code != post {
				t.Errorf("%s POST %s: %d", who, path, rec.Code)
			}
		}
		if got := taxOf(t, pool, ws); got != "||0.000" {
			t.Fatalf("%s changed the settings: %q", who, got)
		}
	}
	refused("admin", admin, http.StatusForbidden, http.StatusForbidden)
	refused("member", member, http.StatusForbidden, http.StatusForbidden)
	refused("store PIN", store, http.StatusSeeOther, http.StatusForbidden)
	for who, b := range map[string]*browser{"admin": admin, "member": member} {
		if page := b.page("/addorder"); strings.Contains(page, settingsPath) || !strings.Contains(page, `data-can-tax=""`) {
			t.Errorf("%s is offered the settings on New sale", who)
		} else if told := strings.Contains(page, "Only an owner can change the VAT rate"); told != (who == "admin") {
			t.Errorf("%s is told who can change the rate: %v", who, told)
		}
	}
	if !strings.Contains(owner.page("/dashboard"), `href="`+settingsPath+`"`) || !strings.Contains(owner.page("/addorder"), `data-can-tax="1"`) {
		t.Error("the owner isn't led to the settings")
	}

	// The owner allows the admin, who can then do everything but allow others.
	owner.expect(http.MethodPost, settingsPath+"/access", url.Values{"user": {strconv.Itoa(adminID)}, "allow": {"1"}}, settingsPath, "access", "1")
	saveSettings(admin, "rate", "13", "number", "42")
	if rec := admin.do(http.MethodPost, "/addorder/tax", url.Values{"rate": {"12"}}); rec.Code != http.StatusSeeOther {
		t.Errorf("allowed admin sets the rate: %d", rec.Code)
	}
	if got := taxOf(t, pool, ws); got != "|42|12.000" {
		t.Errorf("allowed admin saved %q", got)
	}
	if rec := admin.do(http.MethodPost, settingsPath+"/access", url.Values{"user": {strconv.Itoa(adminID)}, "allow": {"0"}}); rec.Code != http.StatusForbidden {
		t.Errorf("an admin chose who is allowed: %d", rec.Code)
	}
	if page := admin.page(settingsPath); strings.Contains(page, `action="/settings/business/access"`) {
		t.Error("an admin is offered the choice of who is allowed")
	}

	// Revoked with the page open: the save is refused.
	open := settingsForm(admin, "rate", "1")
	owner.expect(http.MethodPost, settingsPath+"/access", url.Values{"user": {strconv.Itoa(adminID)}, "allow": {"0"}}, settingsPath, "access", "1")
	if rec := admin.do(http.MethodPost, settingsPath, open); rec.Code != http.StatusForbidden {
		t.Errorf("save after the permission ended: %d", rec.Code)
	}
	if got := taxOf(t, pool, ws); got != "|42|12.000" {
		t.Errorf("a revoked admin saved %q", got)
	}
	page := owner.page(settingsPath)
	for _, want := range []string{"VAT rate</strong>: 0% → 13%", "VAT rate</strong>: 13% → 12%", "admin@tax.test: no → admin@tax.test: yes", "admin@tax.test (admin)", "Nobody has confirmed these settings as they are now"} {
		if !strings.Contains(page, want) {
			t.Errorf("history on the page is missing %q", want)
		}
	}

	// Another business's owner reaches only their own.
	other := newAccount(t, ctx, pool, "neighbour@tax.test")
	if err := repository.NewAccountRepository(repository.New(pool)).CreateSession(ctx, other.User.ID, scheduleTokenHash(strings.Repeat("z", 43)), nowPlusHour()); err != nil {
		t.Fatal(err)
	}
	neighbour := &browser{t: t, app: owner.app, cookies: map[string]string{"aumkeeper_session": strings.Repeat("z", 43)}}
	if rec := neighbour.do(http.MethodPost, settingsPath+"/access", url.Values{"user": {strconv.Itoa(adminID)}, "allow": {"1"}}); rec.Code != http.StatusForbidden {
		t.Errorf("another owner allowed this business's admin: %d", rec.Code)
	}
	saveSettings(neighbour, "rate", "7")
	if taxOf(t, pool, ws) != "|42|12.000" || taxOf(t, pool, other.Workspace.ID) != "||7.000" {
		t.Error("a save reached the wrong business")
	}
}

// The example works without a script, a change to money asks first, and a
// page that is out of date can't save.
func TestBusinessSettingsPreviewAndConfirm(t *testing.T) {
	ctx := context.Background()
	b, acct, pool := currencyOwner(t, ctx, "e2e_biz_confirm", "NP", "NPR")
	ws := acct.Workspace.ID
	if err := repository.SaveStorefront(ctx, pool, ws, repository.Storefront{WorkspaceID: ws, Slug: "biz", DisplayName: "Biz", PickupAddress: "1 Main St", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	post := func(want int, changes ...string) string {
		t.Helper()
		rec := b.do(http.MethodPost, settingsPath, settingsForm(b, changes...))
		if rec.Code != want {
			t.Fatalf("%v: status %d, want %d", changes, rec.Code, want)
		}
		return rec.Body.String()
	}
	has := func(what, page string, want ...string) {
		t.Helper()
		for _, w := range want {
			if !strings.Contains(page, w) {
				t.Errorf("%s: missing %q", what, w)
			}
		}
	}
	unsaved := func(want string) {
		t.Helper()
		if got := taxOf(t, pool, ws); got != want {
			t.Fatalf("stored %q, want %q", got, want)
		}
	}
	has("preview", post(http.StatusOK, "step", "preview", "rate", "13"), `value="13"`, "<strong>Rs 113.00</strong>", "now <span>Rs 100.00", "Rs 13.00", "With 10% off", "<strong>Rs 101.70</strong>", "With no VAT")
	unsaved("||0.000")
	// The same from the endpoint the script uses.
	rec := b.do(http.MethodPost, settingsPath+"/preview", settingsForm(b, "rate", "13", "inclusive", "1", "no_tax", "reduce"))
	if body := rec.Body.String(); strings.Contains(body, "<html") || !strings.Contains(body, "<strong>Rs 88.50</strong>") || !strings.Contains(body, "Rs 11.50") {
		t.Errorf("live example: %s", body)
	}
	if rec := b.do(http.MethodPost, settingsPath+"/preview", settingsForm(b, "rate", "99")); !strings.Contains(rec.Body.String(), "Enter a rate from 0 to 30") {
		t.Errorf("live example of a bad rate: %s", rec.Body.String())
	}
	unsaved("||0.000")

	asked := post(http.StatusOK, "step", "save", "rate", "13")
	has("question", asked, "Check this change", "customers will pay Rs 113.00 instead of Rs 100.00", "already made stay as they are", "Your online store uses this too", `value="confirm"`)
	unsaved("||0.000")
	if strings.Contains(asked, `id="bsForm"`) {
		t.Error("the question is lost among the settings")
	}
	has("going back", post(http.StatusOK, "step", "edit", "rate", "13"), `name="rate" type="text" inputmode="decimal" autocomplete="off" maxlength="8" value="13"`)
	saveSettings(b, "rate", "13")
	unsaved("||13.000")
	has("inclusive", post(http.StatusOK, "step", "save", "inclusive", "1"), "customers will pay Rs 100.00 instead of Rs 113.00", "inside them instead of added at checkout")
	saveSettings(b, "inclusive", "1")
	has("no tax", post(http.StatusOK, "step", "save", "no_tax", "reduce"), "On a sale marked as having no VAT, the same item will cost Rs 88.50 instead of Rs 100.00")
	// Nothing about money: saved at once.
	b.expect(http.MethodPost, settingsPath, settingsForm(b, "step", "save", "number", "301", "registration", "registered"), settingsPath, "saved", "1")
	unsaved("|301|13.000")

	// Two tabs: the second is told, shown what is saved, and saves nothing.
	first, second := settingsForm(b, "number", "111"), settingsForm(b, "number", "222")
	b.expect(http.MethodPost, settingsPath, first, settingsPath, "saved", "1")
	rec = b.do(http.MethodPost, settingsPath, second)
	if rec.Code != http.StatusConflict {
		t.Errorf("stale save: %d", rec.Code)
	}
	has("stale page", rec.Body.String(), "Someone changed these settings", `value="111"`)
	unsaved("|111|13.000")
	for _, version := range []string{"", "-1", "x", "999"} {
		if rec := b.do(http.MethodPost, settingsPath, settingsForm(b, "number", "9", "version", version)); rec.Code != http.StatusConflict {
			t.Errorf("version %q: %d", version, rec.Code)
		}
	}
	// A double press of the same button is one save.
	b.expect(http.MethodPost, settingsPath, first, settingsPath, "saved", "1")
}

func TestBusinessSettingsSummary(t *testing.T) {
	ctx := context.Background()
	b, acct, pool := currencyOwner(t, ctx, "e2e_biz_summary", "NP", "NPR")
	seedMoney(t, ctx, b, acct.Workspace.ID, pool)
	saveSettings(b, "rate", "5", "registration", "registered", "year_month", "7", "year_day", "17")
	email := acct.User.Email
	rec := b.do(http.MethodGet, settingsPath+"/summary?download=1", nil)
	page := rec.Body.String()
	if rec.Header().Get("Cache-Control") != "private, no-store" || !strings.HasPrefix(rec.Header().Get("Content-Disposition"), `attachment; filename="business-settings-`) {
		t.Errorf("headers: %v", rec.Header())
	}
	for _, want := range []string{"5%, added to your prices", "Nepal, Nepalese rupee (NPR)", "July 17", "by " + email, "Is 5% the rate for what you sell?",
		"no registration number is entered", "not certified by Nepal", "It is not tax or legal advice", "Moving average"} {
		if !strings.Contains(page, strings.ReplaceAll(want, "'", "&#39;")) {
			t.Errorf("summary missing %q", want)
		}
	}
	// A saved copy stands alone, and holds nothing else about the business.
	for _, not := range []string{"<script", "/static/", "Saffron", "Carl", "customer"} {
		if strings.Contains(page, not) {
			t.Errorf("summary holds %q", not)
		}
	}
	rec = b.do(http.MethodGet, settingsPath+"/summary.csv", nil)
	rows, err := csv.NewReader(rec.Body).ReadAll()
	if err != nil || rec.Header().Get("Cache-Control") != "private, no-store" {
		t.Fatal(err, rec.Header())
	}
	if !slices.ContainsFunc(rows, func(r []string) bool {
		return r[0] == "History" && r[1] == "VAT rate" && r[2] == "5%" && r[3] == "0%" && r[4] == email+" (owner)"
	}) {
		t.Errorf("CSV history: %v", rows)
	}
}

// The whole of a sale with no tax in a business whose prices include it and
// whose owner takes the tax off, as the customer and the owner see it.
func TestNoTaxSaleOnPages(t *testing.T) {
	ctx := context.Background()
	b, acct, pool := currencyOwner(t, ctx, "e2e_biz_no_tax", "NP", "NPR")
	ws := acct.Workspace.ID
	saveSettings(b, "rate", "13", "inclusive", "1", "no_tax", "reduce")
	p, err := services.NewProductService(repository.NewProductRepository(repository.New(pool))).CreateProduct(ctx, domain.Product{WorkspaceID: ws, SKU: "SHAWL", Name: "Shawl", Price: 113, Cost: 50, StockQuantity: 9})
	if err != nil {
		t.Fatal(err)
	}
	sale := func(pay string) (string, int) {
		t.Helper()
		page := b.page("/addorder")
		token := regexp.MustCompile(`name="token" id="token" value="([^"]+)"`).FindStringSubmatch(page)[1]
		if !strings.Contains(page, `data-no-tax-reduces="1"`) || !strings.Contains(page, "The VAT inside the price comes off.") {
			t.Error("New sale doesn't say the price drops")
		}
		rec := b.do(http.MethodPost, "/addorder", url.Values{"token": {token}, "customer": {"walkin"}, "action": {"charge"}, "taxExempt": {"1"},
			"product": {strconv.Itoa(p.ID)}, "quantity": {"1"}, "payMethod": {"cash"}, "payAmount": {pay}, "tendered": {pay}})
		return rec.Header().Get("Location"), rec.Code
	}
	if _, code := sale("113.00"); code == http.StatusSeeOther {
		t.Error("charged the shelf price for a sale with no tax")
	}
	receipt, code := sale("100.00")
	if code != http.StatusSeeOther {
		t.Fatalf("sale: %d", code)
	}
	// The setting moves on; the sale doesn't.
	saveSettings(b, "rate", "5", "no_tax", "keep")
	for _, path := range []string{receipt, "/orders", "/invoices"} {
		page := b.page(path)
		for _, want := range []string{"VAT removed", "Rs 13.00", "Rs 113.00", "Rs 100.00"} {
			if !strings.Contains(page, want) {
				t.Errorf("%s: missing %q", path, want)
			}
		}
		if strings.Contains(page, "Order discount") || strings.Contains(page, "<span>Discount</span>") || strings.Contains(page, "Includes VAT") {
			t.Errorf("%s calls the VAT a discount, or still counts it", path)
		}
	}
	csvText := businessExport(t, b)["orders.csv"]
	if !strings.Contains(csvText, "tax_inclusive,tax_removed,currency") || !strings.Contains(csvText, ",true,13.00,NPR") {
		t.Errorf("orders.csv: %s", csvText)
	}
	sales := b.page("/executive/export.csv?kind=sales&from=" + time.Now().AddDate(0, -1, 0).Format(time.DateOnly) + "&to=" + time.Now().AddDate(0, 1, 0).Format(time.DateOnly))
	if !strings.Contains(sales, "Tax removed (in discount)") || !strings.Contains(sales, ",13.00,NPR") {
		t.Errorf("sales export: %s", sales)
	}
}

// Settings and history are in the business's data, and go with it.
func TestBusinessSettingsExportAndDeletion(t *testing.T) {
	ctx := context.Background()
	b, acct, pool := currencyOwner(t, ctx, "e2e_biz_delete", "US", "USD")
	ws := acct.Workspace.ID
	other := newAccount(t, ctx, pool, "neighbour@tax.test")
	finance := repository.NewFinanceRepository(repository.New(pool))
	theirs, err := finance.Get(ctx, other.Workspace.ID)
	if err != nil {
		t.Fatal(err)
	}
	theirs.Number = "NEIGHBOUR"
	if err := finance.Save(ctx, other.Workspace.ID, other.User.ID, theirs); err != nil {
		t.Fatal(err)
	}
	saveSettings(b, "rate", "8.25", "number", "TX-1", "registration", "registered")
	files := businessExport(t, b)
	for name, text := range files {
		if strings.Contains(text, "NEIGHBOUR") {
			t.Errorf("%s holds another business's settings", name)
		}
	}
	if text := files["business_settings.csv"]; !strings.Contains(text, "US,,,TX-1,8.250,false,registered,keep,unset,1,1,") {
		t.Errorf("settings: %s", text)
	}
	if text := files["business_settings_changes.csv"]; !strings.Contains(text, ",owner,tax_rate,0,8.25") {
		t.Errorf("history: %s", text)
	}
	if err := repository.DeleteWorkspace(ctx, repository.New(pool), ws, "owner"); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"business_finance_settings", "business_finance_changes"} {
		var mine, others int
		if err := pool.QueryRow(ctx, `SELECT count(*) FILTER (WHERE workspace_id = $1), count(*) FILTER (WHERE workspace_id <> $1) FROM `+table, ws).Scan(&mine, &others); err != nil {
			t.Fatal(err)
		}
		if mine != 0 || others == 0 {
			t.Errorf("%s after deleting: %d of this business, %d of the other", table, mine, others)
		}
	}
}

// A US business that never opens the page sells exactly as before.
func TestUntouchedUSBusinessIsUnchanged(t *testing.T) {
	ctx := context.Background()
	b, acct, pool := currencyOwner(t, ctx, "e2e_biz_us", "US", "USD")
	ws := acct.Workspace.ID
	// As it stood before this release: a rate, and no settings row.
	if _, err := pool.Exec(ctx, `UPDATE workspaces SET sales_tax_rate = 8.25 WHERE id = $1`, ws); err != nil {
		t.Fatal(err)
	}
	p, err := services.NewProductService(repository.NewProductRepository(repository.New(pool))).CreateProduct(ctx, domain.Product{WorkspaceID: ws, SKU: "RICE", Name: "Rice", Price: 10, StockQuantity: 9})
	if err != nil {
		t.Fatal(err)
	}
	page := b.page(counterSale(t, b, p.ID, 10.83))
	for _, want := range []string{"Sales tax (8.25%)", "$0.83", "$10.83"} {
		if !strings.Contains(page, want) {
			t.Errorf("receipt missing %q", want)
		}
	}
	if strings.Contains(page, "removed") {
		t.Error("receipt mentions removed tax")
	}
	if page := b.page("/addorder"); strings.Contains(page, "data-no-tax-reduces") || strings.Contains(page, "The price stays the same") {
		t.Error("New sale mentions prices that include tax")
	}
	if text := businessExport(t, b)["orders.csv"]; text == "" || strings.Contains(text, "tax_removed") {
		t.Errorf("orders.csv changed: %s", text)
	}
	settings := b.page(settingsPath)
	for _, want := range []string{"8.25%, added to your prices", "This is right", "January 1", "United States, US dollar (USD)"} {
		if !strings.Contains(settings, want) {
			t.Errorf("settings missing %q", want)
		}
	}
	for _, not := range []string{"Check this.", "Ask your accountant.</strong>", "VAT", "Shrawan", `id="change" open`} {
		if strings.Contains(settings, not) {
			t.Errorf("a plain US business is shown %q", not)
		}
	}
	var rows int
	if err := pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM business_finance_settings) + (SELECT count(*) FROM business_finance_changes)`).Scan(&rows); err != nil || rows != 0 {
		t.Errorf("looking at pages and selling wrote %d settings rows, %v", rows, err)
	}
}
