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
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/secure"
	"aumkeeper/internal/services"
)

// Add, edit and delete staff through the real handlers and database: the
// SSN is stored encrypted and never sent back to the browser, every field
// is checked, and other workspaces cannot reach the record.
func TestStaffAddEditDelete(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_staff_edit")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}

	cipher, err := secure.NewCipher("MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=")
	if err != nil {
		t.Fatal(err)
	}
	staffSvc := services.NewStaffService(repository.NewStaffRepository(repository.New(pool))).WithSSNCipher(cipher)
	r := render.NewRenderer(loadTemplates(t), false)

	owner := newAccount(t, ctx, pool, "owner@example.com")
	owner.Role = domain.RoleOwner
	member := owner
	member.Role = domain.RoleMember
	stranger := newAccount(t, ctx, pool, "other@example.com")
	stranger.Role = domain.RoleOwner

	mux := http.NewServeMux()
	mux.Handle("/addstaff", handlers.NewAddStaffHandler(r, staffSvc))
	edit := handlers.NewEditStaffHandler(r, staffSvc)
	mux.Handle("/staffs/{id}/edit", edit)
	mux.Handle("POST /staffs/{id}/delete", edit)
	mux.Handle("/staffs", handlers.NewStaffsHandler(r, staffSvc))

	do := func(acct domain.Account, method, target string, form url.Values) *httptest.ResponseRecorder {
		t.Helper()
		var body *strings.Reader
		if form != nil {
			body = strings.NewReader(form.Encode())
		} else {
			body = strings.NewReader("")
		}
		req := httptest.NewRequest(method, target, body)
		if form != nil {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		rec := httptest.NewRecorder()
		asAccount(acct, mux).ServeHTTP(rec, req)
		return rec
	}
	good := func() url.Values {
		return url.Values{
			"firstName": {"Jane"}, "lastName": {"Doe"}, "role": {"Cashier"},
			"email": {"Jane@Example.com"}, "phoneNumber": {"(555) 123-4567"},
			"street": {"1 Main St"}, "city": {"Austin"}, "state": {"Texas"}, "zipCode": {"78701"},
			"ssn": {"123-45-6789"}, "dependentClaims": {"2"}, "wage": {"18.50"},
			"paymentFrequency": {"weekly"},
		}
	}

	// Bad input: every problem is shown, the typed SSN is not sent back.
	bad := good()
	bad.Set("email", "jane@")
	bad.Set("zipCode", "787")
	bad.Set("wage", "lots")
	rec := do(owner, http.MethodPost, "/addstaff", bad)
	body := rec.Body.String()
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("bad add: %d", rec.Code)
	}
	for _, want := range []string{"name@example.com", "5-digit ZIP", "18.50", "not kept", `value="Austin"`, `value="weekly" selected`} {
		if !strings.Contains(body, want) {
			t.Errorf("bad add page missing %q", want)
		}
	}
	if strings.Contains(body, "6789") {
		t.Fatal("typed SSN was sent back to the browser")
	}

	// Good input is saved, normalized, with the SSN encrypted.
	if loc := do(owner, http.MethodPost, "/addstaff", good()).Header().Get("Location"); loc != "/staffs?msg=added" {
		t.Fatalf("add: %q", loc)
	}
	var id int
	var ssn, last4, email, phone string
	if err := pool.QueryRow(ctx, "SELECT id, ssn, ssn_last4, email, phone_number FROM staff").Scan(&id, &ssn, &last4, &email, &phone); err != nil {
		t.Fatal(err)
	}
	if !secure.IsSealed(ssn) || strings.Contains(ssn, "6789") || last4 != "6789" {
		t.Fatalf("SSN not encrypted: %q / %q", ssn, last4)
	}
	if plain, _ := cipher.Open(ssn); plain != "123-45-6789" {
		t.Fatalf("SSN decrypts to %q", plain)
	}
	if email != "jane@example.com" || phone != "555-123-4567" {
		t.Fatalf("not normalized: %q %q", email, phone)
	}
	editURL := "/staffs/" + itoa(id) + "/edit"
	deleteURL := "/staffs/" + itoa(id) + "/delete"

	list := do(owner, http.MethodGet, "/staffs?msg=added", nil).Body.String()
	if !strings.Contains(list, "Staff member added.") || !strings.Contains(list, `href="`+editURL+`"`) {
		t.Error("staff list missing notice or edit link")
	}

	// The edit page shows saved values and only the SSN's last 4 digits.
	page := do(owner, http.MethodGet, editURL, nil).Body.String()
	for _, want := range []string{"Edit Staff", `value="Jane"`, `value="18.50"`, "ends in 6789", `action="` + editURL + `"`, `action="` + deleteURL + `"`} {
		if !strings.Contains(page, want) {
			t.Errorf("edit page missing %q", want)
		}
	}
	if strings.Contains(page, "45-6789") || strings.Contains(page, "v1:") {
		t.Fatal("edit page leaks the SSN")
	}
	if strings.Contains(do(member, http.MethodGet, editURL, nil).Body.String(), deleteURL) {
		t.Error("members should not see Delete")
	}

	// Editing without an SSN keeps the saved one.
	changes := good()
	changes.Del("ssn")
	changes.Set("role", "Manager")
	changes.Set("status", "inactive")
	if loc := do(owner, http.MethodPost, editURL, changes).Header().Get("Location"); loc != "/staffs?msg=updated" {
		t.Fatalf("edit: %q", loc)
	}
	var role, status, ssnAfter string
	pool.QueryRow(ctx, "SELECT job_role, status, ssn FROM staff WHERE id = $1", id).Scan(&role, &status, &ssnAfter)
	if role != "Manager" || status != "inactive" || ssnAfter != ssn {
		t.Fatalf("after edit: %q %q, SSN changed=%v", role, status, ssnAfter != ssn)
	}
	changes.Set("phoneNumber", "12")
	if rec := do(owner, http.MethodPost, editURL, changes); rec.Code != http.StatusUnprocessableEntity ||
		!strings.Contains(rec.Body.String(), "10-digit") {
		t.Fatalf("bad edit: %d", rec.Code)
	}

	// Another workspace cannot see, change or delete it.
	if rec := do(stranger, http.MethodGet, editURL, nil); rec.Code != http.StatusNotFound {
		t.Errorf("stranger GET edit: %d", rec.Code)
	}
	if rec := do(stranger, http.MethodPost, editURL, good()); rec.Code != http.StatusNotFound {
		t.Errorf("stranger POST edit: %d", rec.Code)
	}
	if rec := do(stranger, http.MethodPost, deleteURL, url.Values{}); rec.Code != http.StatusNotFound {
		t.Errorf("stranger delete: %d", rec.Code)
	}

	// Members cannot delete; staff with time clock history cannot be deleted.
	if loc := do(member, http.MethodPost, deleteURL, url.Values{}).Header().Get("Location"); loc != editURL+"?err=forbidden" {
		t.Errorf("member delete: %q", loc)
	}
	pool.Exec(ctx, "INSERT INTO time_entries (staff_id, clock_in, clock_out) VALUES ($1, NOW() - interval '1 hour', NOW())", id)
	if loc := do(owner, http.MethodPost, deleteURL, url.Values{}).Header().Get("Location"); loc != editURL+"?err=history" {
		t.Errorf("delete with history: %q", loc)
	}
	if !strings.Contains(do(owner, http.MethodGet, editURL+"?err=history", nil).Body.String(), "Set their status to Inactive") {
		t.Error("history message not shown")
	}
	pool.Exec(ctx, "DELETE FROM time_entries")
	if loc := do(owner, http.MethodPost, deleteURL, url.Values{}).Header().Get("Location"); loc != "/staffs?msg=deleted" {
		t.Fatalf("delete: %q", loc)
	}
	if rec := do(owner, http.MethodGet, editURL, nil); rec.Code != http.StatusNotFound {
		t.Errorf("after delete: %d", rec.Code)
	}
}
