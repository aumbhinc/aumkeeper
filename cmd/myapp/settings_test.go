package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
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
)

func TestSettingsWithoutDB(t *testing.T) {
	h := handlers.NewSettingsHandler(render.NewRenderer(loadTemplates(t), false), nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/settings", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Settings are unavailable") {
		t.Errorf("GET without DB: %d", rec.Code)
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/settings", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Errorf("POST without DB: %d", rec.Code)
	}
}

func TestSettingsTemplateRendersData(t *testing.T) {
	r := render.NewRenderer(loadTemplates(t), false)
	view := render.SettingsView{
		Industries: services.Industries, TeamSizes: services.TeamSizes, States: services.USStates,
		Form: render.SettingsForm{Name: "Bakery", Industry: "Retail", State: "Texas", InvoiceTermsDays: "14"},
	}

	// Members see the values in a disabled form with no save button.
	rec := httptest.NewRecorder()
	r.OK(rec, "settings", &render.RenderData{Settings: view})
	body := rec.Body.String()
	for _, want := range []string{`value="Bakery"`, "<option selected>Retail</option>", "<option selected>Texas</option>", `value="14"`, "<fieldset disabled>", "Only owners and admins"} {
		if !strings.Contains(body, want) {
			t.Errorf("read-only settings missing %q", want)
		}
	}
	if strings.Contains(body, "Save settings") {
		t.Error("read-only settings should not offer Save")
	}

	view.CanEdit = true
	rec = httptest.NewRecorder()
	r.OK(rec, "settings", &render.RenderData{Settings: view, Errors: map[string]string{"email": "Enter a valid email address, or leave it blank."}})
	body = rec.Body.String()
	for _, want := range []string{"Save settings", "Please fix the highlighted fields.", "Enter a valid email address"} {
		if !strings.Contains(body, want) {
			t.Errorf("editable settings missing %q", want)
		}
	}
	if strings.Contains(body, "<fieldset disabled>") {
		t.Error("editable settings should not be disabled")
	}
}

// End-to-end against Postgres: an owner saves settings, members can only
// look, and new invoices use the saved terms and business details.
func TestSettingsFlow(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_settings")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	repos := repository.New(pool)
	r := render.NewRenderer(loadTemplates(t), false)
	settings := services.NewSettingsService(repository.NewSettingsRepository(repos))
	owner := newAccount(t, ctx, pool, "owner@example.com")
	owner.Role = domain.RoleOwner
	member := owner
	member.Role = domain.RoleMember
	ws := owner.Workspace.ID

	sh := handlers.NewSettingsHandler(r, settings)
	post := func(acct domain.Account, form url.Values) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/settings", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		asAccount(acct, sh).ServeHTTP(rec, req)
		return rec
	}
	get := func(acct domain.Account, h http.Handler, target string) string {
		t.Helper()
		rec := httptest.NewRecorder()
		asAccount(acct, h).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, target, nil))
		return rec.Body.String()
	}

	form := url.Values{
		"name": {"Lone Star Bakery"}, "industry": {"Retail"}, "teamSize": {"2–10"},
		"street": {"1 Main St"}, "city": {"Austin"}, "state": {"Texas"}, "zipCode": {"78701"},
		"phoneNumber": {"555-0100"}, "email": {"hi@bakery.co"}, "invoiceTermsDays": {"7"},
	}
	bad := url.Values{}
	for k, v := range form {
		bad[k] = v
	}
	bad.Set("invoiceTermsDays", "999")
	if rec := post(owner, bad); rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "from 0 to 365") {
		t.Fatalf("invalid terms: %d", rec.Code)
	}
	if rec := post(member, form); rec.Code != http.StatusForbidden {
		t.Fatalf("member save: %d", rec.Code)
	}
	rec := post(owner, form)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/settings?saved=1" {
		t.Fatalf("owner save: %d %s", rec.Code, rec.Header().Get("Location"))
	}
	body := get(owner, sh, "/settings?saved=1")
	for _, want := range []string{"Settings saved.", `value="Lone Star Bakery"`, `value="7"`, "Save settings"} {
		if !strings.Contains(body, want) {
			t.Errorf("settings page missing %q", want)
		}
	}
	if body := get(member, sh, "/settings"); !strings.Contains(body, "<fieldset disabled>") || strings.Contains(body, "Save settings") {
		t.Error("member should see settings read-only")
	}

	// A new invoice is due 7 days after issue and prints the business details.
	customers := services.NewCustomerService(repository.NewCustomerRepository(repos))
	products := services.NewProductService(repository.NewProductRepository(repos))
	orders := services.NewOrderService(repository.NewOrderRepository(repos), nil)
	invoices := services.NewInvoiceService(repository.NewInvoiceRepository(repos), nil)
	invoices.UseTerms(settings.InvoiceTermsDays)
	cust, _ := customers.CreateCustomer(ctx, domain.Customer{WorkspaceID: ws, Company: "Acme"})
	rice, _ := products.CreateProduct(ctx, domain.Product{WorkspaceID: ws, SKU: "RICE", Name: "Rice", Price: 10, StockQuantity: 5})
	order, err := orders.CreateOrder(ctx, domain.Order{WorkspaceID: ws, CustomerID: cust.ID, Items: []domain.OrderItem{{ProductID: rice.ID, Quantity: 1}}})
	if err != nil {
		t.Fatal(err)
	}
	inv, err := invoices.CreateInvoice(ctx, ws, order.ID)
	if err != nil {
		t.Fatal(err)
	}
	if days := inv.DueDate.Sub(inv.IssueDate) / (24 * time.Hour); days != 7 {
		t.Errorf("invoice due %d days after issue, want 7", days)
	}
	ih := handlers.NewInvoicesHandler(r, invoices)
	ih.Settings = settings
	body = get(owner, ih, "/invoices")
	for _, want := range []string{"Lone Star Bakery", "1 Main St", "Austin, Texas 78701", "hi@bakery.co"} {
		if !strings.Contains(body, want) {
			t.Errorf("invoice missing business detail %q", want)
		}
	}
}
