package main

// #1339, part 1: what a business calls its tax, its registration number, and
// a rate that is only ever offered.

import (
	"context"
	"html"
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

// taxOf reads what a business has stored: name, number and rate.
func taxOf(t *testing.T, pool *pgxpool.Pool, ws int) string {
	t.Helper()
	var name, number, rate string
	if err := pool.QueryRow(context.Background(), `SELECT tax_name, tax_number, sales_tax_rate::text FROM workspaces WHERE id = $1`, ws).Scan(&name, &number, &rate); err != nil {
		t.Fatal(err)
	}
	return name + "|" + number + "|" + rate
}

// memberBrowser signs in another person of the business with role.
func memberBrowser(t *testing.T, app http.Handler, pool *pgxpool.Pool, ws int, role string) *browser {
	t.Helper()
	ctx := context.Background()
	accounts := repository.NewAccountRepository(repository.New(pool))
	u, err := accounts.UpsertUser(ctx, role+"@tax.test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO workspace_members (workspace_id, user_id, role) VALUES ($1, $2, $3)`, ws, u.ID, role); err != nil {
		t.Fatal(err)
	}
	token := (role + strings.Repeat("m", 43))[:43]
	if err := accounts.CreateSession(ctx, u.ID, scheduleTokenHash(token), time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	return &browser{t: t, app: app, cookies: map[string]string{"aumkeeper_session": token}}
}

// settingsForm is the Business settings form as b's page shows it, with the
// given fields changed: pairs of name and value.
func settingsForm(b *browser, changes ...string) url.Values {
	b.t.Helper()
	page := b.page("/settings/business")
	form := url.Values{"step": {"confirm"}, "no_tax": {"keep"}, "inclusive": {"0"}, "registration": {"unset"}, "purchase_tax": {"unset"}}
	for _, name := range []string{"version", "rate", "name", "number", "year_day"} {
		m := regexp.MustCompile(`name="` + name + `"[^>]*value="([^"]*)"`).FindStringSubmatch(page)
		if m == nil {
			b.t.Fatalf("Business settings has no %q", name)
		}
		form.Set(name, html.UnescapeString(m[1]))
	}
	form.Set("year_month", regexp.MustCompile(`<option value="(\d+)" selected>`).FindStringSubmatch(page)[1])
	for name := range form {
		if m := regexp.MustCompile(`type="radio" name="` + name + `" value="([^"]+)" checked`).FindStringSubmatch(page); m != nil {
			form.Set(name, m[1])
		}
	}
	for i := 0; i < len(changes); i += 2 {
		form.Set(changes[i], changes[i+1])
	}
	return form
}

func saveSettings(b *browser, changes ...string) {
	b.t.Helper()
	b.expect(http.MethodPost, "/settings/business", settingsForm(b, changes...), "/settings/business", "saved", "1")
}

func TestTaxSettingsOfferNepalsRateWithoutSavingIt(t *testing.T) {
	ctx := context.Background()
	b, acct, pool := currencyOwner(t, ctx, "e2e_tax_settings_np", "NP", "NPR")
	ws := acct.Workspace.ID

	page := b.page("/settings/business")
	for _, want := range []string{"PAN/VAT no.", `value="VAT"`, "The standard VAT rate in Nepal is 13%", "not registered charges none", "Use 13%", "never sets a rate",
		"not the only one", "Use July 17", "confirm it each year with your accountant"} {
		if !strings.Contains(page, want) {
			t.Errorf("settings page missing %q", want)
		}
	}
	// The rate box itself is empty: 13 is an offer.
	if !strings.Contains(page, `maxlength="8" value=""`) {
		t.Error("the rate is filled in before the owner chose it")
	}
	b.page("/addorder")
	if got := taxOf(t, pool, ws); got != "||0.000" {
		t.Fatalf("looking at the pages saved %q", got)
	}
	// Confirming the page as it is doesn't take the offer either.
	saveSettings(b)
	if got := taxOf(t, pool, ws); got != "||0.000" {
		t.Fatalf("confirming saved %q", got)
	}
	// An owner who is not registered saves the page with no rate.
	saveSettings(b, "number", "301234567", "registration", "not_registered")
	if got := taxOf(t, pool, ws); got != "|301234567|0.000" {
		t.Fatalf("saved %q, want the number and no rate", got)
	}
	saveSettings(b, "rate", "13", "name", "")
	if got := taxOf(t, pool, ws); got != "|301234567|13.000" {
		t.Fatalf("confirmed rate: %q", got)
	}

	// Problems keep what was typed and save nothing.
	for _, bad := range [][]string{
		{"rate", "31"}, {"rate", "thirteen"}, {"rate", "NaN"}, {"rate", "-1"}, {"name", "मूअक"}, {"name", strings.Repeat("V", 31)},
		{"number", "<b>1</b>"}, {"number", strings.Repeat("9", 41)}, {"registration", "maybe"},
		{"year_day", "31", "year_month", "4"}, {"year_day", "29", "year_month", "2"}, {"year_day", "0"}, {"year_month", "13"},
	} {
		rec := b.do(http.MethodPost, "/settings/business", settingsForm(b, append(bad, "step", "save")...))
		if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "field-error") {
			t.Errorf("%v: status %d", bad, rec.Code)
		}
		if got := taxOf(t, pool, ws); got != "|301234567|13.000" {
			t.Fatalf("%v saved %q", bad, got)
		}
	}
}

func TestOldTaxPageLeadsToBusinessSettings(t *testing.T) {
	ctx := context.Background()
	b, acct, pool := currencyOwner(t, ctx, "e2e_tax_settings_old", "NP", "NPR")
	if rec := b.do(http.MethodGet, "/addorder/tax", nil); rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/settings/business" {
		t.Errorf("old page: %d to %q", rec.Code, rec.Header().Get("Location"))
	}
	// A form opened before the page moved must not save half of itself.
	rec := b.do(http.MethodPost, "/addorder/tax", url.Values{"settings": {"1"}, "rate": {"13"}, "name": {"VAT"}, "number": {"7"}, "inclusive": {"1"}})
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/settings/business?moved=1" {
		t.Errorf("old form: %d to %q", rec.Code, rec.Header().Get("Location"))
	}
	if got := taxOf(t, pool, acct.Workspace.ID); got != "||0.000" {
		t.Errorf("old form saved %q", got)
	}
	if !strings.Contains(b.page("/settings/business?moved=1"), "Nothing was saved. Tax settings are now on this page.") {
		t.Error("the owner isn't told the old form saved nothing")
	}
}

// The tax's name and the seller's number reach every page that shows a
// sale, for Nepal; a US business that sets no number reads as before.
func TestTaxNameAndNumberOnSales(t *testing.T) {
	ctx := context.Background()
	t.Setenv("BASE_URL", "https://app.test")
	t.Setenv("STOREFRONT_BASE_DOMAIN", "")
	t.Setenv("STOREFRONT_ORDERS_ENABLED", "true")
	t.Setenv("CHECKOUT_SIGNING_KEY", strings.Repeat("k", 32))
	for _, tc := range []struct{ schema, country, code, number, rate, line string }{
		{"e2e_tax_names_np", "NP", "NPR", "301234567", "13", "VAT (13%)"},
		{"e2e_tax_names_us", "US", "USD", "", "8.25", "Sales tax (8.25%)"},
	} {
		t.Run(tc.country, func(t *testing.T) {
			b, acct, pool := currencyOwner(t, ctx, tc.schema, tc.country, tc.code)
			ws := acct.Workspace.ID
			if tc.number != "" {
				saveSettings(b, "rate", tc.rate, "number", tc.number)
			} else if rec := b.do(http.MethodPost, "/addorder/tax", url.Values{"rate": {tc.rate}}); rec.Code != http.StatusSeeOther {
				t.Fatalf("rate: %d", rec.Code)
			}
			repos := repository.New(pool)
			p, err := services.NewProductService(repository.NewProductRepository(repos)).CreateProduct(ctx, domain.Product{WorkspaceID: ws, SKU: "TEA", Name: "Tea", Price: 100, StockQuantity: 9})
			if err != nil {
				t.Fatal(err)
			}
			rate, _ := strconv.ParseFloat(tc.rate, 64)
			receipt := counterSale(t, b, p.ID, 100+rate)

			// Customer-facing store: cart and checkout.
			if err := repository.SaveOnlinePublishing(ctx, pool, ws, p.ID, repository.OnlinePublishing{Published: true, PriceCents: 10000, Pickup: true}); err != nil {
				t.Fatal(err)
			}
			if err := repository.SaveStorefront(ctx, pool, ws, repository.Storefront{WorkspaceID: ws, Slug: "tea", DisplayName: "Tea", PickupAddress: "1 Main St", Enabled: true}); err != nil {
				t.Fatal(err)
			}
			shopper := &browser{t: t, app: b.app, cookies: map[string]string{}}
			shopper.do(http.MethodPost, "/shop/tea/cart", url.Values{"qty_" + strconv.Itoa(p.ID): {"1"}})

			name, inline := "VAT", "VAT"
			if tc.country == "US" {
				name, inline = "Sales tax", "sales tax"
			}
			pages := map[string][]string{
				receipt:                   {tc.line},
				"/orders":                 {tc.line},
				"/invoices":               {tc.line},
				"/addorder":               {`data-tax-name="` + name + `"`, `<span id="lTax">` + name + `</span>`, "No " + inline + " on this sale"},
				"/executive":              {"Net " + inline + " recorded"},
				"/shop/tea/cart":          {name + " is added at checkout."},
				"/shop/tea/cart/checkout": {"<dt>" + name + "</dt>", "today's prices, including " + inline + "."},
			}
			for path, want := range pages {
				who := b
				if strings.HasPrefix(path, "/shop/") {
					who = shopper
				}
				page := who.page(path)
				for _, w := range want {
					if !strings.Contains(page, w) {
						t.Errorf("%s missing %q", path, w)
					}
				}
				if tc.country == "NP" && strings.Contains(strings.ToLower(page), "sales tax") {
					t.Errorf("%s still says sales tax", path)
				}
				if tc.country == "US" && (strings.Contains(page, "VAT") || strings.Contains(page, "registration no")) {
					t.Errorf("%s mentions VAT or a number", path)
				}
				// Never on public store pages; there the owner didn't choose to show it.
				shows := strings.Contains(page, "PAN/VAT no. "+tc.number)
				if wantNumber := tc.number != "" && (path == receipt || path == "/invoices"); shows != wantNumber {
					t.Errorf("%s shows the seller's number: %v, want %v", path, shows, wantNumber)
				}
			}
		})
	}
}

// Before a Nepal business charges VAT, its customers are not told about any.
func TestUnregisteredNepalStoreSaysNothingAboutVAT(t *testing.T) {
	t.Setenv("BASE_URL", "https://app.test")
	t.Setenv("STOREFRONT_BASE_DOMAIN", "")
	ctx := context.Background()
	b, acct, pool := currencyOwner(t, ctx, "e2e_tax_quiet", "NP", "NPR")
	ws := acct.Workspace.ID
	p, err := services.NewProductService(repository.NewProductRepository(repository.New(pool))).CreateProduct(ctx, domain.Product{WorkspaceID: ws, SKU: "TEA", Name: "Tea", Price: 100, StockQuantity: 9})
	if err != nil {
		t.Fatal(err)
	}
	if err := repository.SaveOnlinePublishing(ctx, pool, ws, p.ID, repository.OnlinePublishing{Published: true, PriceCents: 10000, Pickup: true}); err != nil {
		t.Fatal(err)
	}
	if err := repository.SaveStorefront(ctx, pool, ws, repository.Storefront{WorkspaceID: ws, Slug: "tea", DisplayName: "Tea", PickupAddress: "1 Main St", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	shopper := &browser{t: t, app: b.app, cookies: map[string]string{}}
	shopper.do(http.MethodPost, "/shop/tea/cart", url.Values{"qty_" + strconv.Itoa(p.ID): {"1"}})
	for _, path := range []string{"/shop/tea/cart", "/shop/tea/cart/checkout"} {
		if page := shopper.page(path); strings.Contains(page, "VAT") || strings.Contains(strings.ToLower(page), "sales tax") {
			t.Errorf("%s mentions a tax the business does not charge", path)
		}
	}
}

func nowPlusHour() time.Time { return time.Now().Add(time.Hour) }

// businessExport downloads the business's data: file name to contents.
func businessExport(t *testing.T, b *browser) map[string]string {
	t.Helper()
	return exportFiles(t, b.do(http.MethodGet, "/data/export.zip", nil).Body.Bytes())
}
