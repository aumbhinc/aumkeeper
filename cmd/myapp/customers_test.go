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
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

func TestCustomersWithoutDB(t *testing.T) {
	h := handlers.NewCustomersHandler(render.NewRenderer(loadTemplates(t), false), nil)

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/customers", nil))
	body := rec.Body.String()
	if !strings.Contains(body, "Customer list is unavailable") {
		t.Error("customers page should explain the list is unavailable without a DB")
	}
	for _, sample := range []string{"John Doe", "coke 12 oz"} {
		if strings.Contains(body, sample) {
			t.Errorf("customers page still contains sample data %q", sample)
		}
	}

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/addcustomer", nil))
	if body := rec.Body.String(); !strings.Contains(body, `action="/addcustomer"`) || strings.Contains(body, `name="ssn"`) {
		t.Error("add customer page should be the customer form, not the staff form")
	}

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/addcustomer", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Errorf("POST without DB: want 503, got %d", rec.Code)
	}
}

// The staff form must still be the staff form now that a customer form
// (built from a copy of it) exists alongside it.
func TestAddStaffTemplateIsStaffForm(t *testing.T) {
	rec := httptest.NewRecorder()
	render.NewRenderer(loadTemplates(t), false).OK(rec, "addstaff", &render.RenderData{})
	if body := rec.Body.String(); !strings.Contains(body, `action="/addstaff"`) || !strings.Contains(body, `name="ssn"`) {
		t.Error("addstaff template is not the staff form")
	}
}

// End-to-end: real templates, handler, service and database.
// Runs only against a disposable database (TEST_DATABASE_URL).
func TestCustomersFlow(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_customers")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}

	svc := services.NewCustomerService(repository.NewCustomerRepository(repository.New(pool)))
	h := handlers.NewCustomersHandler(render.NewRenderer(loadTemplates(t), false), svc)
	owner := asAccount(newAccount(t, ctx, pool, "owner@example.com"), h)
	other := asAccount(newAccount(t, ctx, pool, "other@example.com"), h)

	post := func(h http.Handler, form url.Values) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/addcustomer", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	get := func(h http.Handler, target string) string {
		t.Helper()
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, target, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s: %d", target, rec.Code)
		}
		return rec.Body.String()
	}

	rec := post(owner, url.Values{
		"firstName": {"Ann"}, "lastName": {"Lee"}, "company": {"Acme <b>Corp</b>"},
		"email": {"Ann@Acme.com"}, "phoneNumber": {"555-0100"},
		"street": {"1 Main St"}, "city": {"Austin"}, "state": {"Texas"}, "zipCode": {"78701"},
		"notes": {"Net 30"},
	})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("add: want 303, got %d: %s", rec.Code, rec.Body.String())
	}
	loc := rec.Header().Get("Location")
	if !strings.HasPrefix(loc, "/customers?added=") {
		t.Fatalf("redirect to %q", loc)
	}

	body := get(owner, loc)
	for _, want := range []string{"Ann Lee was added.", "ann@acme.com", "555-0100", "Austin, Texas 78701", "Net 30", "Acme &lt;b&gt;Corp&lt;/b&gt;"} {
		if !strings.Contains(body, want) {
			t.Errorf("customers page missing %q", want)
		}
	}

	// Same email in the same workspace: form shown again with the values.
	rec = post(owner, url.Values{"company": {"Copycat"}, "email": {"ann@acme.com"}})
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("duplicate: want 422, got %d", rec.Code)
	}
	if b := rec.Body.String(); !strings.Contains(b, "already exists") || !strings.Contains(b, `value="Copycat"`) {
		t.Error("duplicate email should re-show the form with an error and the typed values")
	}

	// Missing name: rejected.
	if rec := post(owner, url.Values{"email": {"x@y.co"}}); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("no name: want 422, got %d", rec.Code)
	}

	// Another workspace sees none of it, and may use the same email.
	if body := get(other, "/customers"); strings.Contains(body, "Ann Lee") || !strings.Contains(body, "No customers yet") {
		t.Error("other workspace must not see owner's customers")
	}
	if rec := post(other, url.Values{"company": {"Other Co"}, "email": {"ann@acme.com"}}); rec.Code != http.StatusSeeOther {
		t.Fatalf("other workspace, same email: want 303, got %d", rec.Code)
	}
}

// The list and form render their data (no database needed).
func TestCustomerTemplatesRenderData(t *testing.T) {
	r := render.NewRenderer(loadTemplates(t), false)

	rec := httptest.NewRecorder()
	r.OK(rec, "customers", &render.RenderData{Customers: render.CustomersView{
		SelectedID: 2,
		Notice:     "Acme was added.",
		Rows: []render.CustomerRow{
			{ID: 1, Name: "Ann Lee", Company: "Acme", Email: "ann@acme.com", Status: "active", Since: "Dec 6, 2026"},
			{ID: 2, Name: "Beta LLC", Company: "Beta LLC", Phone: "555", Address: "1 Main St\nAustin, Texas", Notes: "Net 30", Status: "active", Since: "Dec 6, 2026"},
		},
	}})
	body := rec.Body.String()
	for _, want := range []string{"2 customers", "Acme was added.", `staff-row active"`, "mailto:ann@acme.com", "Austin, Texas", "Net 30", "No address"} {
		if !strings.Contains(body, want) {
			t.Errorf("customers page missing %q", want)
		}
	}
	if strings.Count(body, `customer-detail active"`) != 1 {
		t.Error("exactly one customer's details should be shown")
	}

	rec = httptest.NewRecorder()
	r.RenderStatus(rec, http.StatusUnprocessableEntity, "addcustomer", &render.RenderData{
		Errors:    map[string]string{"email": "Enter a valid email address."},
		Customers: render.CustomersView{Form: render.CustomerForm{Company: "Acme", Email: "nope", State: "Texas"}},
	})
	body = rec.Body.String()
	for _, want := range []string{"Enter a valid email address.", `value="Acme"`, `value="nope"`, `value="Texas" selected`} {
		if !strings.Contains(body, want) {
			t.Errorf("add customer form missing %q", want)
		}
	}
}
