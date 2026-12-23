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

// #1399: an owner adds people with only their names, once, without giving
// anyone access, and finishes the details later.
func TestQuickStaff(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_staff_quick")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	svc := services.NewStaffService(repository.NewStaffRepository(repository.New(pool)))
	r := render.NewRenderer(loadTemplates(t), false)
	owner := newAccount(t, ctx, pool, "owner@example.com")
	owner.Role = domain.RoleOwner
	member := owner
	member.Role = domain.RoleMember
	other := newAccount(t, ctx, pool, "other@example.com")
	other.Role = domain.RoleOwner

	mux := http.NewServeMux()
	mux.Handle("/addstaff", handlers.NewAddStaffHandler(r, svc))
	mux.Handle("POST /staffs/quick", &handlers.QuickStaffHandler{Renderer: r, StaffService: svc})
	mux.Handle("/staffs/{id}/edit", handlers.NewEditStaffHandler(r, svc))
	mux.Handle("/staffs", handlers.NewStaffsHandler(r, svc))
	do := func(acct domain.Account, method, target string, form url.Values) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, target, strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		asAccount(acct, mux).ServeHTTP(rec, req)
		return rec
	}
	count := func(where string) (n int) {
		t.Helper()
		if err := pool.QueryRow(ctx, "SELECT count(*) FROM "+where).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	users, members := count("users"), count("workspace_members")

	// Owners get names only; members keep the full form and can't add a list.
	page := do(owner, http.MethodGet, "/addstaff", nil).Body.String()
	key := regexp.MustCompile(`name="key" value="([0-9a-f]{32})"`).FindStringSubmatch(page)
	if key == nil || strings.Contains(page, `name="wage"`) {
		t.Fatal("owner's add page is not the names-only form")
	}
	if !strings.Contains(do(owner, http.MethodGet, "/addstaff?full=1", nil).Body.String(), `name="wage"`) {
		t.Error("full form is gone")
	}
	if strings.Contains(do(member, http.MethodGet, "/addstaff", nil).Body.String(), "/staffs/quick") {
		t.Error("member sees the list form")
	}
	if rec := do(member, http.MethodPost, "/staffs/quick", url.Values{"name": {"Mal"}}); rec.Code != http.StatusForbidden || count("staff") != 0 {
		t.Fatalf("member added a list: %d", rec.Code)
	}

	// One name, and extra fields a page never sends are ignored.
	one := url.Values{"key": key[1:], "name": {"Ana", "", ""}, "job": {"", "", ""},
		"wage": {"900"}, "email": {"boss@example.com"}, "role": {"owner"}, "status": {"inactive"}}
	loc := do(owner, http.MethodPost, "/staffs/quick", one).Header().Get("Location")
	if !strings.HasPrefix(loc, "/staffs?msg=added&staff=") {
		t.Fatalf("add one: %q", loc)
	}
	if count("staff WHERE first_name = 'Ana' AND last_name = '' AND job_role = 'Team member' AND email = '' AND wage IS NULL AND payment_frequency IS NULL AND status = 'active'") != 1 {
		t.Fatal("Ana's record is not just a name")
	}
	// A double tap adds nobody.
	if loc := do(owner, http.MethodPost, "/staffs/quick", one).Header().Get("Location"); loc != "/staffs?msg=added_before" || count("staff") != 1 {
		t.Fatalf("double tap: %q, %d staff", loc, count("staff"))
	}

	// Ten people at once, all without an email.
	ten := url.Values{"key": {"ten"}}
	for _, n := range strings.Split("Bo Li,Cy,Di Mora Ruiz,Ed,Flo,Gus,Hal,Ivy,Jo,Kim", ",") {
		ten.Add("name", n)
		ten.Add("job", "Cashier")
	}
	if loc := do(owner, http.MethodPost, "/staffs/quick", ten).Header().Get("Location"); loc != "/staffs?msg=added_many&n=10" || count("staff") != 11 {
		t.Fatalf("add ten: %q, %d staff", loc, count("staff"))
	}
	if count("staff WHERE first_name = 'Di' AND last_name = 'Mora Ruiz'") != 1 {
		t.Error("name was not split into first and last")
	}

	// A name already on the list asks first; a bad row keeps what was typed.
	rec := do(owner, http.MethodPost, "/staffs/quick", url.Values{"key": {"b"}, "name": {"bo li", "Lu"}, "job": {"", ""}})
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), `name="same"`) || count("staff") != 11 {
		t.Fatalf("same name: %d", rec.Code)
	}
	rec = do(owner, http.MethodPost, "/staffs/quick", url.Values{"key": {"c"}, "name": {"Lu", ""}, "job": {"", "Cook"}})
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), `value="Lu"`) || !strings.Contains(rec.Body.String(), "Enter a name.") || count("staff") != 11 {
		t.Fatalf("row without a name: %d", rec.Code)
	}

	// The staff page lists what to do later, to managers only.
	list := do(owner, http.MethodGet, loc, nil).Body.String()
	for _, want := range []string{"To do later: 11 people have details to finish", "Pay rate", "Add an email to invite them", "/schedule?staff="} {
		if !strings.Contains(list, want) {
			t.Errorf("staff page missing %q", want)
		}
	}
	if m := do(member, http.MethodGet, "/staffs", nil).Body.String(); strings.Contains(m, "Pay rate") || strings.Contains(m, "/team/invite") {
		t.Error("member sees pay status or invitations")
	}
	if strings.Contains(do(other, http.MethodGet, "/staffs", nil).Body.String(), "Mora") {
		t.Error("another business sees these staff")
	}
	// The same form key in another business is a different form.
	if do(other, http.MethodPost, "/staffs/quick", one); count("staff WHERE first_name = 'Ana'") != 2 {
		t.Error("another business could not use the same key")
	}

	// Finishing the details: a wage needs how it is paid.
	edit := regexp.MustCompile(`staff=(\d+)`).FindStringSubmatch(loc)[1]
	form := url.Values{"firstName": {"Ana"}, "wage": {"18.50"}, "email": {"ana@example.com"}}
	if rec := do(owner, http.MethodPost, "/staffs/"+edit+"/edit", form); rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "Choose how this wage is paid.") {
		t.Fatalf("wage with no frequency: %d", rec.Code)
	}
	form.Set("paymentFrequency", "hourly")
	if rec := do(owner, http.MethodPost, "/staffs/"+edit+"/edit", form); rec.Header().Get("Location") != "/staffs?msg=updated" {
		t.Fatalf("finish details: %d", rec.Code)
	}
	list = do(owner, http.MethodGet, "/staffs", nil).Body.String()
	if !strings.Contains(list, `action="/team/invite"`) || !strings.Contains(list, `name="role" value="member"`) || strings.Contains(list, `value="admin"`) {
		t.Error("invitation from the card must offer Member only")
	}
	// An email that is given stays unique in the business.
	if _, err := pool.Exec(ctx, "UPDATE staff SET email = 'ana@example.com' WHERE first_name = 'Ed'"); err == nil {
		t.Error("two staff in one business share an email")
	}
	// None of this created an account or an invitation.
	if count("users") != users || count("workspace_members") != members || count("invitations") != 0 {
		t.Error("adding staff created access")
	}

	// Down and up again keeps every record as it was.
	for _, dir := range []string{"down", "up"} {
		sql, err := os.ReadFile("../../db/migrations/202612231847_staff_optional_email." + dir + ".sql")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, string(sql)); err != nil {
			t.Fatalf("%s: %v", dir, err)
		}
	}
	if count("staff WHERE email = ''") != 11 || count("staff") != 12 {
		t.Errorf("after down and up: %d blank emails, %d staff", count("staff WHERE email = ''"), count("staff"))
	}
}
