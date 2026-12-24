package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"

	"aumkeeper/api/handlers"
	"aumkeeper/db"
	"aumkeeper/internal/currency"
	"aumkeeper/internal/render"
)

// A business gets its country and currency at setup, and the owner can
// change them until it holds an amount (#1341). While only the United States
// is offered, no page mentions countries and no form can pick another.
func TestCountryAndCurrencyChoice(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	const origin = "https://app.test"
	t.Setenv("BASE_URL", origin)
	t.Setenv("APP_ENV", "production")
	t.Setenv("APP_TIMEZONE", "")
	t.Setenv("STOREFRONT_BASE_DOMAIN", "")
	t.Setenv("ADMIN_EMAILS", "")
	t.Setenv("OFFER_COUNTRIES", "")
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_country_currency")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	mailer := &captureMailer{}
	app := secureHandler(buildRoutesWithMailer(render.NewRenderer(loadTemplates(t), false), pool, mailer), false)
	send := func(method, path string, form url.Values, cookie *http.Cookie) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, origin+path, strings.NewReader(form.Encode()))
		req.RemoteAddr = "192.0.2.41:1234"
		if method == http.MethodPost {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			req.Header.Set("Origin", origin)
			req.Header.Set("Sec-Fetch-Site", "same-origin")
		}
		if cookie != nil {
			req.AddCookie(cookie)
		}
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, req)
		return rec
	}
	signIn := func(email string) *http.Cookie {
		t.Helper()
		if rec := send(http.MethodPost, "/auth/start", url.Values{"email": {email}}, nil); rec.Code != http.StatusSeeOther {
			t.Fatalf("start %s: %d", email, rec.Code)
		}
		m := mailer.sent[len(mailer.sent)-1]
		for _, word := range strings.Fields(m.Body) {
			if u, err := url.Parse(word); err == nil && m.To == email && strings.HasPrefix(word, origin+"/auth/verify?token=") {
				rec := send(http.MethodPost, "/auth/verify", url.Values{"token": {u.Query().Get("token")}}, nil)
				for _, c := range rec.Result().Cookies() {
					if c.Name == handlers.SessionCookie {
						return c
					}
				}
			}
		}
		t.Fatalf("no session for %s", email)
		return nil
	}
	type saved struct {
		country, currency, zone, state string
		rate                           float64
	}
	workspace := func(email string) (id int, s saved) {
		t.Helper()
		if err := pool.QueryRow(ctx, `SELECT w.id, w.country, w.currency, w.time_zone, w.state, w.sales_tax_rate::float8
			FROM workspaces w JOIN users u ON u.id = w.created_by WHERE u.email = $1`, email).
			Scan(&id, &s.country, &s.currency, &s.zone, &s.state, &s.rate); err != nil {
			t.Fatalf("workspace for %s: %v", email, err)
		}
		return id, s
	}
	must := func(what string, rec *httptest.ResponseRecorder, code int, texts ...string) {
		t.Helper()
		if rec.Code != code {
			t.Fatalf("%s: status %d, want %d", what, rec.Code, code)
		}
		for _, text := range texts {
			if !strings.Contains(rec.Body.String(), text) {
				t.Fatalf("%s: page does not say %q", what, text)
			}
		}
	}

	// Nepal not offered: nothing to see, and nothing to force.
	us := signIn("us-owner@example.test")
	for _, path := range []string{"/onboarding", "/onboarding?details=1"} {
		if body := send(http.MethodGet, path, nil, us).Body.String(); strings.Contains(body, `name="country"`) || strings.Contains(body, "Nepal") {
			t.Fatalf("%s offers a country while there is only one", path)
		}
	}
	must("forced country", send(http.MethodPost, "/onboarding", url.Values{"quick": {"1"}, "businessName": {"Forced"}, "country": {"NP"}}, us),
		http.StatusUnprocessableEntity)
	must("US setup", send(http.MethodPost, "/onboarding", url.Values{"fullName": {"Pat Owner"}, "businessName": {"Garland Goods"},
		"state": {"Texas"}, "salesTaxRate": {"8.25"}, "timeZone": {"America/Chicago"}}, us), http.StatusSeeOther)
	if _, got := workspace("us-owner@example.test"); got != (saved{"US", "USD", "America/Chicago", "Texas", 8.25}) {
		t.Fatalf("US business: %+v", got)
	}
	if body := send(http.MethodGet, "/data", nil, us).Body.String(); strings.Contains(body, "Country and currency") {
		t.Fatal("the Data page offers a country while there is only one")
	}
	must("forced change", send(http.MethodPost, "/data/country", url.Values{"country": {"NP"}}, us), http.StatusUnprocessableEntity)

	undo, _ := currency.Offer("NP")
	defer undo()

	// The quick setup, from a phone in Texas: the store is in Nepal, so its
	// days are Nepal's.
	np := signIn("np-owner@example.test")
	must("quick page", send(http.MethodGet, "/onboarding", nil, np), http.StatusOK,
		"Nepal: Nepalese rupee (Rs)", `data-zones="Asia/Kathmandu Asia/Katmandu"`, `<option value="US" data-zones="" selected>`)
	must("NP setup", send(http.MethodPost, "/onboarding", url.Values{"quick": {"1"}, "businessName": {"Kathmandu Fashion"},
		"timeZone": {"America/Chicago"}, "country": {"NP"}}, np), http.StatusSeeOther)
	npID, got := workspace("np-owner@example.test")
	if got != (saved{"NP", "NPR", "Asia/Kathmandu", "", 0}) {
		t.Fatalf("Nepalese business: %+v", got)
	}

	// The full form checks the region against the chosen country.
	full := signIn("np-full@example.test")
	form := url.Values{"fullName": {"Sita Owner"}, "businessName": {"Bagmati Boutique"}, "country": {"NP"}, "state": {"Texas"}, "timeZone": {""}}
	must("Texas in Nepal", send(http.MethodPost, "/onboarding", form, full), http.StatusUnprocessableEntity,
		"Choose a province.", `<option value="NP" data-zones="Asia/Kathmandu Asia/Katmandu" data-region="Province" selected>`)
	form.Set("state", "Bagmati")
	must("full NP setup", send(http.MethodPost, "/onboarding", form, full), http.StatusSeeOther)
	if _, got := workspace("np-full@example.test"); got != (saved{"NP", "NPR", "Asia/Kathmandu", "Bagmati", 0}) {
		t.Fatalf("full form: %+v", got)
	}

	// A customer in Nepal, by Nepal's rules; the US business keeps its own.
	must("customer form", send(http.MethodGet, "/addcustomer", nil, np), http.StatusOK, "+977 9812345678", "Province", "Postal code", "Bagmati")
	must("US customer form", send(http.MethodGet, "/addcustomer", nil, us), http.StatusOK, `placeholder="555-123-4567"`, "ZIP code", "Texas")
	customer := url.Values{"firstName": {"Maya"}, "lastName": {"Shrestha"}, "phoneNumber": {"9812345678"}, "city": {"Lalitpur"}, "state": {"Bagmati"}, "zipCode": {"44700"}}
	must("US business, Nepalese customer", send(http.MethodPost, "/addcustomer", customer, us), http.StatusUnprocessableEntity)
	must("NP customer", send(http.MethodPost, "/addcustomer", customer, np), http.StatusSeeOther)
	var phone string
	if err := pool.QueryRow(ctx, `SELECT phone_number FROM customers WHERE workspace_id = $1`, npID).Scan(&phone); err != nil || phone != "+977 9812345678" {
		t.Fatalf("saved phone %q, %v", phone, err)
	}

	// Settings: an owner with no amounts yet can move the business. The old
	// country's state and tax rate don't come along.
	usID, _ := workspace("us-owner@example.test")
	must("settings", send(http.MethodGet, "/data", nil, us), http.StatusOK, "Country and currency", "Prices and records are in US dollar ($).", `action="/data/country"`)
	must("unknown country", send(http.MethodPost, "/data/country", url.Values{"country": {"XX"}}, us), http.StatusUnprocessableEntity)
	must("move to Nepal", send(http.MethodPost, "/data/country", url.Values{"country": {"NP"}}, us), http.StatusSeeOther)
	if _, got := workspace("us-owner@example.test"); got != (saved{"NP", "NPR", "Asia/Kathmandu", "", 0}) {
		t.Fatalf("moved business: %+v", got)
	}
	must("move back", send(http.MethodPost, "/data/country", url.Values{"country": {"US"}}, us), http.StatusSeeOther)
	if _, got := workspace("us-owner@example.test"); got.country != "US" || got.currency != "USD" {
		t.Fatalf("moved back: %+v", got)
	}

	// One recorded amount fixes it: $25 must never become Rs 25.
	if _, err := pool.Exec(ctx, `INSERT INTO ledger_entries (workspace_id, entry_date, kind, category, amount)
		VALUES ($1, CURRENT_DATE, 'expense', 'Supplies', 25)`, usID); err != nil {
		t.Fatal(err)
	}
	must("fixed currency page", send(http.MethodGet, "/data", nil, us), http.StatusOK, "The currency is fixed because")
	if body := send(http.MethodGet, "/data", nil, us).Body.String(); strings.Contains(body, `action="/data/country"`) {
		t.Fatal("a fixed currency still shows the form")
	}
	must("fixed currency", send(http.MethodPost, "/data/country", url.Values{"country": {"NP"}}, us),
		http.StatusUnprocessableEntity, "Nothing was changed.")
	if _, got := workspace("us-owner@example.test"); got.country != "US" || got.currency != "USD" {
		t.Fatalf("refused change still changed the business: %+v", got)
	}

	// Prices alone don't trap a business: its owner enters each one again
	// (#1530). Nothing changes before the approval.
	shop := signIn("shop-owner@example.test")
	must("shop setup", send(http.MethodPost, "/onboarding", url.Values{"quick": {"1"}, "businessName": {"Garland Fashion"}, "timeZone": {"America/Chicago"}}, shop), http.StatusSeeOther)
	shopID, _ := workspace("shop-owner@example.test")
	var shawl, ring int
	if err := pool.QueryRow(ctx, `INSERT INTO products (workspace_id, sku, name, price, online_price, cost, online_published, stock_quantity)
		VALUES ($1, 'S1', 'Silk shawl', 25, 25, 10, TRUE, 7) RETURNING id`, shopID).Scan(&shawl); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `INSERT INTO products (workspace_id, sku, name, price, online_published)
		VALUES ($1, 'R1', 'Ring', 30, TRUE) RETURNING id`, shopID).Scan(&ring); err != nil {
		t.Fatal(err)
	}
	if rec := send(http.MethodPost, "/data/country", url.Values{"country": {"NP"}}, shop); rec.Header().Get("Location") != handlers.RepricePath+"?country=NP" {
		t.Fatalf("priced business: %d %q, want the page to enter prices", rec.Code, rec.Header().Get("Location"))
	}
	list := send(http.MethodGet, handlers.RepricePath+"?country=NP", nil, shop)
	must("reprice page", list, http.StatusOK, "was $25.00", "was $10.00", "was $30.00")
	if strings.Contains(list.Body.String(), `value="25`) {
		t.Fatal("an old price is filled in for the new one")
	}
	_, after, _ := strings.Cut(list.Body.String(), `name="version" value="`)
	version, _, _ := strings.Cut(after, `"`)
	price, cost, ringPrice := "price-"+itoa(shawl), "cost-"+itoa(shawl), "price-"+itoa(ring)
	answer := url.Values{"country": {"NP"}, "version": {version}, price: {"$25"}, "approve": {"1"}}
	unchanged := func(what string) {
		t.Helper()
		var p, c float64
		_, ws := workspace("shop-owner@example.test")
		if err := pool.QueryRow(ctx, `SELECT price::float8, cost::float8 FROM products WHERE id = $1`, shawl).Scan(&p, &c); err != nil || p != 25 || c != 10 || ws.currency != "USD" {
			t.Fatalf("%s changed something: %v %v %+v %v", what, p, c, ws, err)
		}
	}
	must("dollars typed", send(http.MethodPost, handlers.RepricePath, answer, shop), http.StatusUnprocessableEntity, "not $")
	unchanged("a refused amount")
	answer.Set(price, "Rs 2,500.50")
	must("a product left out", send(http.MethodPost, handlers.RepricePath, answer, shop), http.StatusUnprocessableEntity, "Some products have no new price")
	unchanged("a missing price")
	answer.Set("drafts", "1")
	answer.Set(cost, "10")
	answer.Del("approve")
	must("review", send(http.MethodPost, handlers.RepricePath, answer, shop), http.StatusOK, "Rs 2,500.50", "same number as before", "Made drafts until you price them:")
	unchanged("the review")
	answer.Set("approve", "1")
	if _, err := pool.Exec(ctx, `UPDATE products SET price = 31 WHERE id = $1`, ring); err != nil {
		t.Fatal(err)
	}
	must("a price edited meanwhile", send(http.MethodPost, handlers.RepricePath, answer, shop), http.StatusUnprocessableEntity, "since you opened this page")
	unchanged("an old list")
	if _, err := pool.Exec(ctx, `UPDATE products SET price = 30 WHERE id = $1`, ring); err != nil {
		t.Fatal(err)
	}
	must("a US business's prices from another account", send(http.MethodGet, handlers.RepricePath+"?country=NP", nil, us), http.StatusSeeOther)
	if rec := send(http.MethodPost, handlers.RepricePath, answer, shop); rec.Header().Get("Location") != "/data?saved=currency" {
		t.Fatalf("approve: %d %q", rec.Code, rec.Header().Get("Location"))
	}
	if _, got := workspace("shop-owner@example.test"); got != (saved{"NP", "NPR", "Asia/Kathmandu", "", 0}) {
		t.Fatalf("repriced business: %+v", got)
	}
	var row string
	if err := pool.QueryRow(ctx, `SELECT string_agg(concat_ws(' ', sku, price, COALESCE(online_price::text, '-'), cost, status, online_published, stock_quantity), '; ' ORDER BY sku)
		FROM products WHERE workspace_id = $1`, shopID).Scan(&row); err != nil || row != "R1 0.00 - 0.00 draft f 0; S1 2500.50 2500.50 10.00 active t 7" {
		t.Fatalf("products after the move: %q, %v", row, err)
	}

	// Only the owner, and only their own business.
	if _, err := pool.Exec(ctx, `UPDATE workspace_members SET role = 'admin' WHERE workspace_id = $1`, npID); err != nil {
		t.Fatal(err)
	}
	must("admin", send(http.MethodPost, "/data/country", url.Values{"country": {"US"}, "workspace_id": {itoa(usID)}}, np), http.StatusForbidden)
	if _, got := workspace("np-owner@example.test"); got.currency != "NPR" {
		t.Fatalf("an admin changed the currency: %+v", got)
	}
}
