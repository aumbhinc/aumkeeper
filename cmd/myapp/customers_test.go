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
	ownerAcct := newAccount(t, ctx, pool, "owner@example.com")
	ownerAcct.Role = "owner"
	owner := asAccount(ownerAcct, h)
	memberAcct := ownerAcct
	memberAcct.Role = "member"
	member := asAccount(memberAcct, h)
	other := asAccount(newAccount(t, ctx, pool, "other@example.com"), h)

	postTo := func(h http.Handler, target string, form url.Values) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, target, strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	post := func(h http.Handler, form url.Values) *httptest.ResponseRecorder {
		t.Helper()
		return postTo(h, "/addcustomer", form)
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
		"email": {"Ann@Acme.com"}, "phoneNumber": {"(555) 123-4567"},
		"street": {"1 Main St"}, "city": {"Austin"}, "state": {"Texas"}, "zipCode": {"78701"},
		"notes": {"Net 30"},
	})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("add: want 303, got %d: %s", rec.Code, rec.Body.String())
	}
	loc := rec.Header().Get("Location")
	if !strings.HasPrefix(loc, "/customers?customer=") || !strings.HasSuffix(loc, "&msg=added") {
		t.Fatalf("redirect to %q", loc)
	}

	body := get(owner, loc)
	for _, want := range []string{"Ann Lee was added.", "ann@acme.com", "555-123-4567", "Austin, Texas 78701", "Net 30", "Acme &lt;b&gt;Corp&lt;/b&gt;"} {
		if !strings.Contains(body, want) {
			t.Errorf("customers page missing %q", want)
		}
	}

	id := strings.TrimSuffix(strings.TrimPrefix(loc, "/customers?customer="), "&msg=added")
	editURL := "/customers/" + id + "/edit"

	// Every problem is shown at once, with the typed values kept.
	rec = post(owner, url.Values{"firstName": {"Bo"}, "email": {"bad"}, "phoneNumber": {"12"}, "zipCode": {"x"}, "state": {"Atlantis"}})
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("invalid: want 422, got %d", rec.Code)
	}
	b := rec.Body.String()
	for _, want := range []string{"Enter a last name too", "name@example.com", "10-digit", "ZIP code", "Choose a state", `aria-invalid="true"`, `value="Bo"`} {
		if !strings.Contains(b, want) {
			t.Errorf("invalid form missing %q", want)
		}
	}

	// Edit: the form is filled in, and saving changes the record.
	if b := get(owner, editURL); !strings.Contains(b, `value="Ann"`) || !strings.Contains(b, "Save Changes") || !strings.Contains(b, `action="/customers/`+id+`/delete"`) {
		t.Error("edit form should be filled in and offer delete to the owner")
	}
	if b := get(member, editURL); strings.Contains(b, `/delete"`) {
		t.Error("members must not be offered delete")
	}
	rec = postTo(owner, editURL, url.Values{
		"firstName": {"Ann"}, "lastName": {"Lee-Park"}, "company": {"Acme"}, "email": {"ann@acme.com"},
		"phoneNumber": {"5551234567"}, "state": {"Texas"}, "zipCode": {"78701-1234"}, "status": {"inactive"},
	})
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/customers?customer="+id+"&msg=updated" {
		t.Fatalf("edit: want 303 to the customer, got %d %q: %s", rec.Code, rec.Header().Get("Location"), rec.Body.String())
	}
	if b := get(owner, rec.Header().Get("Location")); !strings.Contains(b, "Ann Lee-Park was updated.") || !strings.Contains(b, "78701-1234") || !strings.Contains(b, "1 inactive") {
		t.Error("list should show the updated customer")
	}
	if rec := postTo(owner, editURL, url.Values{"company": {"Acme"}, "status": {"deleted"}}); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("bad status: want 422, got %d", rec.Code)
	}
	if rec := postTo(other, editURL, url.Values{"company": {"Stolen"}}); rec.Code != http.StatusNotFound {
		t.Errorf("other workspace edit: want 404, got %d", rec.Code)
	}

	// Delete: members are refused; a customer with orders is kept.
	if rec := postTo(member, "/customers/"+id+"/delete", nil); !strings.HasSuffix(rec.Header().Get("Location"), "?err=forbidden") {
		t.Errorf("member delete: got %d %q", rec.Code, rec.Header().Get("Location"))
	}
	if _, err := pool.Exec(ctx, `INSERT INTO orders (workspace_id, number, customer_id, order_date, total) VALUES ($1, 1, $2, CURRENT_DATE, 12.50)`, ownerAcct.Workspace.ID, id); err != nil {
		t.Fatal(err)
	}
	if rec := postTo(owner, "/customers/"+id+"/delete", nil); !strings.HasSuffix(rec.Header().Get("Location"), "?err=orders") {
		t.Errorf("delete with orders: got %d %q", rec.Code, rec.Header().Get("Location"))
	}
	if b := get(owner, "/customers?customer="+id); !strings.Contains(b, "ORD-0001") || !strings.Contains(b, "$12.50") {
		t.Error("profile should list the customer's orders and sales")
	}
	if _, err := pool.Exec(ctx, `DELETE FROM orders WHERE customer_id = $1`, id); err != nil {
		t.Fatal(err)
	}
	if rec := postTo(owner, "/customers/"+id+"/delete", nil); rec.Header().Get("Location") != "/customers?msg=deleted" {
		t.Fatalf("delete: got %d %q", rec.Code, rec.Header().Get("Location"))
	}
	if b := get(owner, "/customers"); strings.Contains(b, "Ann Lee-Park") {
		t.Error("deleted customer still listed")
	}
	rec = httptest.NewRecorder()
	owner.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, editURL, nil))
	if rec.Code != http.StatusNotFound {
		t.Errorf("edit deleted customer: want 404, got %d", rec.Code)
	}

	// Same email in the same workspace: form shown again with the values.
	if rec := post(owner, url.Values{"company": {"Original"}, "email": {"ann@acme.com"}}); rec.Code != http.StatusSeeOther {
		t.Fatalf("re-add: %d", rec.Code)
	}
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
			{ID: 1, Name: "Ann Lee", Company: "Acme", Email: "ann@acme.com", Status: "active", Since: "Dec 6, 2026", Unpaid: 40, UnpaidCount: 1,
				Phone: "(555) 123-4567", PhoneURI: "tel:+15551234567", SMSURI: "sms:+15551234567"},
			{ID: 2, Name: "Beta LLC", Company: "Beta LLC", Phone: "555", Address: "1 Main St\nAustin, Texas", Notes: "Net 30", Status: "active", Since: "Dec 6, 2026", Selected: true},
		},
	}})
	body := rec.Body.String()
	for _, want := range []string{"2 customers", "Acme was added.", `name="viewport"`, "mailto:ann@acme.com", `href="tel:&#43;15551234567"`, `href="sms:&#43;15551234567"`, `data-owing="1"`, "$40.00", "Austin, Texas", "Net 30", "No address"} {
		if !strings.Contains(body, want) {
			t.Errorf("customers page missing %q", want)
		}
	}
	if strings.Count(body, `data-selected="1" hidden`) != 1 || !strings.Contains(body, `data-id="2" data-selected="1" hidden`) {
		t.Error("exactly one customer, Beta LLC, should be opened")
	}

	rec = httptest.NewRecorder()
	r.RenderStatus(rec, http.StatusUnprocessableEntity, "addcustomer", &render.RenderData{
		Errors:    map[string]string{"email": "Enter a valid email address."},
		Customers: render.CustomersView{Form: render.CustomerForm{Company: "Acme", Email: "nope", State: "Texas"}, States: services.USStates, Action: "/addcustomer"},
	})
	body = rec.Body.String()
	for _, want := range []string{"Enter a valid email address.", `value="Acme"`, `value="nope"`, `value="Texas" selected`} {
		if !strings.Contains(body, want) {
			t.Errorf("add customer form missing %q", want)
		}
	}
}
