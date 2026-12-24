package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"

	"aumkeeper/api/handlers"
	"aumkeeper/db"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

// An owner adds staff with only a name and finishes the record later (#1396).
func TestAddStaffWithOnlyAName(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_staff_name_only")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	repos := repository.New(pool)
	staffSvc := services.NewStaffService(repository.NewStaffRepository(repos))
	r := render.NewRenderer(loadTemplates(t), false)

	owner := newAccount(t, ctx, pool, "owner@example.com")
	owner.Role = domain.RoleOwner
	member := owner
	member.Role = domain.RoleMember
	other := newAccount(t, ctx, pool, "other@example.com")
	other.Role = domain.RoleOwner

	mux := http.NewServeMux()
	mux.Handle("/addstaff", handlers.NewAddStaffHandler(r, staffSvc))
	mux.Handle("/staffs/{id}/edit", handlers.NewEditStaffHandler(r, staffSvc))
	mux.Handle("/staffs", handlers.NewStaffsHandler(r, staffSvc))
	do := func(acct domain.Account, method, target string, form url.Values) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, target, strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		asAccount(acct, mux).ServeHTTP(rec, req)
		return rec
	}
	count := func(acct domain.Account) (n int) {
		t.Helper()
		if err := pool.QueryRow(ctx, "SELECT count(*) FROM staff WHERE workspace_id = $1", acct.Workspace.ID).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	added := func(rec *httptest.ResponseRecorder) (id int) {
		t.Helper()
		if _, err := fmt.Sscanf(rec.Header().Get("Location"), "/staffs?msg=added&staff=%d", &id); err != nil {
			t.Fatalf("add: %d %q", rec.Code, rec.Header().Get("Location"))
		}
		return id
	}

	// The form carries a key and asks for nothing but the name.
	page := do(owner, http.MethodGet, "/addstaff", nil).Body.String()
	_, form, _ := strings.Cut(page, `id="newStaffForm"`)
	form, _, _ = strings.Cut(form, "</form>")
	if n := strings.Count(form, " required"); !strings.Contains(form, `name="formKey" value="`) || n != 1 {
		t.Errorf("the add form should have a key and one required field, has %d", n)
	}

	// Several people without an email fit in one business.
	maria := added(do(owner, http.MethodPost, "/addstaff", url.Values{"firstName": {"Maria"}}))
	added(do(owner, http.MethodPost, "/addstaff", url.Values{"firstName": {"Jose"}}))
	if loc := do(owner, http.MethodPost, "/addstaff", url.Values{"firstName": {"Ana"}, "then": {"another"}}).Header().Get("Location"); loc != "/addstaff?msg=added" {
		t.Errorf("save and add another: %q", loc)
	}
	if n := count(owner); n != 3 {
		t.Fatalf("staff = %d, want 3", n)
	}

	// No name is still refused.
	if rec := do(owner, http.MethodPost, "/addstaff", url.Values{"firstName": {" "}}); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("blank name: %d", rec.Code)
	}

	// The Staff page lists what to add later. Pay only for owners and admins.
	// The header actions are hidden on a phone, so the bottom bar carries
	// "Add several", for those who may manage the team.
	phoneBar := func(acct domain.Account) string {
		_, bar, _ := strings.Cut(do(acct, http.MethodGet, "/staffs", nil).Body.String(), `<nav class="toolbar"`)
		bar, _, _ = strings.Cut(bar, "</nav>")
		return bar
	}
	if bar := phoneBar(owner); !strings.Contains(bar, `href="/staffs/import">Add several</a>`) {
		t.Errorf("phone bar lacks Add several: %q", bar)
	}
	if bar := phoneBar(member); !strings.Contains(bar, "Add staff") || strings.Contains(bar, "/staffs/import") {
		t.Errorf("a member's phone bar: %q", bar)
	}
	list := do(owner, http.MethodGet, "/staffs", nil).Body.String()
	for _, want := range []string{"3 people have details to add", "Add a phone number", "Set their wage",
		fmt.Sprintf(`href="/staffs/%d/edit#phoneNumber"`, maria)} {
		if !strings.Contains(list, want) {
			t.Errorf("staff page missing %q", want)
		}
	}
	if body := do(member, http.MethodGet, "/staffs", nil).Body.String(); strings.Contains(body, "Set their wage") || !strings.Contains(body, "Add a phone number") {
		t.Error("a member should see what is missing except pay")
	}

	// A wage needs a pay frequency, so $15 an hour is never saved as $15 a month.
	edit := fmt.Sprintf("/staffs/%d/edit", maria)
	full := url.Values{"firstName": {"Maria"}, "role": {"Cook"}, "phoneNumber": {"555-123-4567"}, "email": {"maria@example.com"}, "wage": {"15"}}
	if rec := do(owner, http.MethodPost, edit, full); rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "Choose how this wage is paid") {
		t.Errorf("wage without a frequency: %d", rec.Code)
	}
	full.Set("paymentFrequency", "hourly")
	if loc := do(owner, http.MethodPost, edit, full).Header().Get("Location"); loc != "/staffs?msg=updated" {
		t.Fatalf("finish later: %q", loc)
	}
	if list := do(owner, http.MethodGet, "/staffs", nil).Body.String(); !strings.Contains(list, "2 people have details to add") || strings.Contains(list, edit+"#") {
		t.Error("a finished record should leave the to do list")
	}

	// Older releases saved "monthly" for people with no wage. The edit page
	// doesn't offer that as chosen, so a wage can't be saved as monthly pay
	// unless someone picks it.
	old := added(do(owner, http.MethodPost, "/addstaff", url.Values{"firstName": {"Old"}}))
	oldEdit := fmt.Sprintf("/staffs/%d/edit", old)
	if _, err := pool.Exec(ctx, "UPDATE staff SET wage = 0, payment_frequency = 'monthly' WHERE id = $1", old); err != nil {
		t.Fatal(err)
	}
	page = do(owner, http.MethodGet, oldEdit, nil).Body.String()
	_, page, _ = strings.Cut(page, `<select id="paymentFrequency"`)
	page, _, _ = strings.Cut(page, "</select>")
	if !strings.Contains(page, `value="monthly"`) || strings.Contains(page, "selected") {
		t.Errorf("no wage: a frequency is already chosen: %s", page)
	}
	pay := func() (wage float64, freq string) {
		t.Helper()
		if err := pool.QueryRow(ctx, "SELECT wage::float8, payment_frequency FROM staff WHERE id = $1", old).Scan(&wage, &freq); err != nil {
			t.Fatal(err)
		}
		return wage, freq
	}
	// What that page sends when only the wage is filled in.
	oldForm := url.Values{"firstName": {"Old"}, "wage": {"18.50"}, "paymentFrequency": {""}}
	if rec := do(owner, http.MethodPost, oldEdit, oldForm); rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "Choose how this wage is paid") {
		t.Errorf("wage on an old record without a frequency: %d", rec.Code)
	}
	if wage, _ := pay(); wage != 0 {
		t.Errorf("a refused wage was saved: %v", wage)
	}
	oldForm.Set("paymentFrequency", "hourly")
	if loc := do(owner, http.MethodPost, oldEdit, oldForm).Header().Get("Location"); loc != "/staffs?msg=updated" {
		t.Errorf("wage with a frequency: %q", loc)
	}
	if wage, freq := pay(); wage != 18.5 || freq != "hourly" {
		t.Errorf("saved %v %q", wage, freq)
	}
	// A frequency saved with a wage is still shown.
	if page := do(owner, http.MethodGet, oldEdit, nil).Body.String(); !strings.Contains(page, `value="hourly" selected`) {
		t.Error("a chosen frequency should show as selected")
	}

	// A name with a hidden character gets a message, not a server error.
	if rec := do(owner, http.MethodPost, "/addstaff", url.Values{"firstName": {"Ma\x00ria"}}); rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "hidden characters") {
		t.Errorf("NUL in a name: %d", rec.Code)
	}

	// Two people still can't share a real email.
	if rec := do(owner, http.MethodPost, "/addstaff", url.Values{"firstName": {"Mia"}, "email": {"maria@example.com"}}); !strings.Contains(rec.Body.String(), "already exists") {
		t.Errorf("duplicate email: %d", rec.Code)
	}

	// A double tap adds one person, with and without an email.
	for i, form := range []url.Values{
		{"firstName": {"Leo"}, "formKey": {"0123456789abcdef0123456789abcdef"}},
		{"firstName": {"Eva"}, "email": {"eva@example.com"}, "formKey": {"abcdef0123456789abcdef0123456789"}},
	} {
		before := count(owner)
		ids := make([]string, 4)
		var wg sync.WaitGroup
		for j := range ids {
			wg.Go(func() { ids[j] = do(owner, http.MethodPost, "/addstaff", form).Header().Get("Location") })
		}
		wg.Wait()
		if n := count(owner); n != before+1 {
			t.Errorf("form %d sent four times added %d people", i, n-before)
		}
		for _, loc := range ids {
			if loc == "" || loc != ids[0] {
				t.Errorf("form %d: every repeat should open the same person, got %q", i, ids)
				break
			}
		}
		// The same key in another business adds that business's own person.
		added(do(other, http.MethodPost, "/addstaff", form))
	}
	if n := count(other); n != 2 {
		t.Errorf("other business staff = %d, want 2", n)
	}

	// A linked login is still that person after their email is cleared, so
	// they can't rate themselves.
	perf := services.NewPerformanceService(repository.NewPerformanceRepository(repos), repository.NewStaffRepository(repos), nil, nil)
	if _, err := pool.Exec(ctx, "UPDATE staff SET user_id = $1, email = '' WHERE id = $2", owner.User.ID, maria); err != nil {
		t.Fatal(err)
	}
	if me, err := perf.IsMe(ctx, owner.Workspace.ID, owner.User, maria); err != nil || !me {
		t.Errorf("linked record with no email: me = %v %v", me, err)
	}
	if team, err := perf.TeamToRate(ctx, owner.Workspace.ID, owner.User); err != nil || len(team.Mine) != 1 || team.Mine[0].ID != maria {
		t.Errorf("own records: %+v %v", team.Mine, err)
	}

	// A login that isn't linked never matches a record with no email.
	if _, _, _, err := repository.NewMyDayRepository(repos).StaffForUser(ctx, owner.Workspace.ID, other.User.ID, ""); err == nil {
		t.Error("a blank email matched a staff record")
	}
}
