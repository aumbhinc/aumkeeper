package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"strings"
	"testing"

	"aumkeeper/api/handlers"
	"aumkeeper/db"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

// Staff forms ignore obsolete SSN inputs and support workspaces with
// legacy rows, including after the old columns are removed.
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

	staffSvc := services.NewStaffService(repository.NewStaffRepository(repository.New(pool)))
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
			"ssn": {"000-00-0000"}, "dependentClaims": {"2"}, "wage": {"18.50"},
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
	for _, want := range []string{"name@example.com", "5-digit ZIP", "18.50", `value="Austin"`, `value="weekly" selected`} {
		if !strings.Contains(body, want) {
			t.Errorf("bad add page missing %q", want)
		}
	}
	if strings.Contains(body, "000-00-0000") || strings.Contains(body, `name="ssn"`) {
		t.Fatal("typed SSN was sent back to the browser")
	}

	// A previously cached form still saves supported fields and ignores the obsolete input.
	if loc := do(owner, http.MethodPost, "/addstaff", good()).Header().Get("Location"); !strings.HasPrefix(loc, "/staffs?msg=added&staff=") {
		t.Fatalf("add: %q", loc)
	}
	var id int
	var email, phone string
	var storedIdentifier bool
	if err := pool.QueryRow(ctx, "SELECT id, ssn IS NOT NULL OR ssn_last4 IS NOT NULL, email, phone_number FROM staff").Scan(&id, &storedIdentifier, &email, &phone); err != nil {
		t.Fatal(err)
	}
	if storedIdentifier {
		t.Fatal("an obsolete SSN field was stored")
	}
	// The generated employee code can contain the same four digits as the
	// legacy fixture. Keep the displayed code deterministic for this check.
	if _, err := pool.Exec(ctx, `UPDATE staff
		SET employee_code = 'EMP-PRIVACY-TEST', ssn = 'v1:legacy-test-marker', ssn_last4 = '9876'
		WHERE id = $1`, id); err != nil {
		t.Fatal(err)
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

	// The edit page contains supported fields and no legacy identifier.
	page := do(owner, http.MethodGet, editURL, nil).Body.String()
	for _, want := range []string{"Edit staff", "EMP-PRIVACY-TEST", `value="Jane"`, `value="18.50"`, `action="` + editURL + `"`, `action="` + deleteURL + `"`} {
		if !strings.Contains(page, want) {
			t.Errorf("edit page missing %q", want)
		}
	}
	if strings.Contains(page, `name="ssn"`) || ssnLast4Shown.MatchString(page) || strings.Contains(page, "legacy-test-marker") {
		t.Fatal("edit page leaks the SSN")
	}
	if strings.Contains(do(member, http.MethodGet, editURL, nil).Body.String(), deleteURL) {
		t.Error("members should not see Delete")
	}

	// A legacy form submission cannot change saved identifiers.
	changes := good()
	changes.Set("role", "Manager")
	changes.Set("status", "inactive")
	if loc := do(owner, http.MethodPost, editURL, changes).Header().Get("Location"); loc != "/staffs?msg=updated" {
		t.Fatalf("edit: %q", loc)
	}
	var role, status string
	var legacyIntact bool
	if err := pool.QueryRow(ctx, `
		SELECT job_role, status, ssn = 'v1:legacy-test-marker' AND ssn_last4 = '9876'
		FROM staff WHERE id = $1`, id).Scan(&role, &status, &legacyIntact); err != nil {
		t.Fatal(err)
	}
	if role != "Manager" || status != "inactive" || !legacyIntact {
		t.Fatalf("after edit: role %q, status %q, legacy data preserved %v", role, status, legacyIntact)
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

	// Simulate the future purge in this disposable schema. Staff workflows
	// must already work on a database with neither legacy column.
	if _, err := pool.Exec(ctx, "ALTER TABLE staff DROP COLUMN ssn, DROP COLUMN ssn_last4"); err != nil {
		t.Fatal(err)
	}
	if rec := do(owner, http.MethodPost, "/addstaff", good()); !strings.HasPrefix(rec.Header().Get("Location"), "/staffs?msg=added&staff=") {
		t.Fatalf("add after removing columns: %d", rec.Code)
	}
	if err := pool.QueryRow(ctx, "SELECT id FROM staff").Scan(&id); err != nil {
		t.Fatal(err)
	}
	newEdit := "/staffs/" + itoa(id) + "/edit"
	if rec := do(owner, http.MethodGet, newEdit, nil); rec.Code != http.StatusOK {
		t.Fatalf("view after removing columns: %d", rec.Code)
	}
	if rec := do(owner, http.MethodPost, newEdit, good()); rec.Header().Get("Location") != "/staffs?msg=updated" {
		t.Fatalf("edit after removing columns: %d", rec.Code)
	}

}

// ssnLast4Shown finds the legacy fixture's last four shown as a number of
// their own, as a masked SSN would be (***-**-9876, •••• 9876). It ignores
// the same digits inside a longer number or token, such as the photo link's
// millisecond cache buster (photo?v=1797987692183), which made the old
// substring check fail about once in every few thousand runs (#1364).
var ssnLast4Shown = regexp.MustCompile(`(^|[^0-9A-Za-z_])9876([^0-9A-Za-z_]|$)`)

func TestSSNLast4ShownPattern(t *testing.T) {
	for _, shown := range []string{"***-**-9876", "•••• 9876", `value="9876"`, "<td>9876</td>", "9876"} {
		if !ssnLast4Shown.MatchString(shown) {
			t.Errorf("%q shows the last four but was not caught", shown)
		}
	}
	for _, noise := range []string{`/performance/staff/7/photo?v=1797987692183`, "EMP-1797987692183647713", "csrf_a9876b", "198765"} {
		if ssnLast4Shown.MatchString(noise) {
			t.Errorf("%q does not show the last four but was caught", noise)
		}
	}
}
