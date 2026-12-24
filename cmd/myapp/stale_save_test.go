package main

import (
	"context"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"aumkeeper/api/handlers"
	"aumkeeper/db"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
)

// #1545: two people open the same customer (or staff member). The first
// save stands; the second is refused, says why and shows the latest version,
// and then saves. It used to put the first person's change back silently.
func TestStaleSaveIsRefused(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_stale_save")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	owner := newAccount(t, ctx, pool, "stale-owner@example.test")
	ws := owner.Workspace.ID
	token := strings.Repeat("v", 43)
	if err := repository.NewAccountRepository(repository.New(pool)).CreateSession(ctx, owner.User.ID, scheduleTokenHash(token), time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	app := secureHandler(buildRoutes(render.NewRenderer(loadTemplates(t), false), pool), false)
	b := &browser{t: t, app: app, cookies: map[string]string{handlers.SessionCookie: token}}
	versionField := regexp.MustCompile(`name="version" value="([^"]+)"`)
	version := func(name, body string) string {
		t.Helper()
		m := versionField.FindStringSubmatch(body)
		if m == nil {
			t.Fatalf("%s: the edit form has no version", name)
		}
		return strings.ReplaceAll(m[1], "&#43;", "+")
	}

	for _, tc := range []struct {
		name, add, table, first, second string
		create, edit                    url.Values
	}{
		{"customer", "/addcustomer", "customers", "price_level", "phone_number",
			url.Values{"company": {"Corner Cafe"}, "status": {"active"}, "priceLevel": {"retail"}},
			url.Values{"company": {"Corner Cafe"}, "status": {"active"}, "priceLevel": {"retail"}, "phoneNumber": {""}}},
		{"staff", "/addstaff", "staff", "wage::text", "job_role",
			url.Values{
				"firstName": {"Jane"}, "lastName": {"Doe"}, "role": {"Cashier"},
				"email": {"Jane@Example.com"}, "phoneNumber": {"(555) 123-4567"},
				"street": {"1 Main St"}, "city": {"Austin"}, "state": {"Texas"}, "zipCode": {"78701"},
				"dependentClaims": {"2"}, "wage": {"18.50"},
				"paymentFrequency": {"weekly"},
			},
			nil},
	} {
		if tc.edit == nil {
			tc.edit = tc.create
		}
		form := func(set map[string]string) url.Values {
			out := url.Values{}
			for k, v := range tc.edit {
				out[k] = v
			}
			for k, v := range set {
				out.Set(k, v)
			}
			return out
		}
		if rec := b.do(http.MethodPost, tc.add, tc.create); rec.Code != http.StatusSeeOther {
			t.Fatalf("%s: add: %d %s", tc.name, rec.Code, rec.Body)
		}
		var id int
		if err := pool.QueryRow(ctx, `SELECT max(id) FROM `+tc.table+` WHERE workspace_id = $1`, ws).Scan(&id); err != nil {
			t.Fatal(err)
		}
		path := "/customers/" + itoa(id) + "/edit"
		firstEdit, secondEdit := map[string]string{"priceLevel": "wholesale"}, map[string]string{"phoneNumber": "(601) 555-0100"}
		firstWant := "wholesale"
		if tc.name == "staff" {
			path = "/staffs/" + itoa(id) + "/edit"
			firstEdit, secondEdit, firstWant = map[string]string{"wage": "21.00"}, map[string]string{"role": "Manager"}, "21.00"
		}
		saved := func(col string) (v string) {
			t.Helper()
			if err := pool.QueryRow(ctx, `SELECT COALESCE(`+col+`, '') FROM `+tc.table+` WHERE id = $1`, id).Scan(&v); err != nil {
				t.Fatal(err)
			}
			return v
		}

		opened := version(tc.name, b.page(path)) // both people open it now
		firstEdit["version"], secondEdit["version"] = opened, opened
		if rec := b.do(http.MethodPost, path, form(firstEdit)); rec.Code != http.StatusSeeOther {
			t.Fatalf("%s: first save: %d %s", tc.name, rec.Code, rec.Body)
		}
		rec := b.do(http.MethodPost, path, form(secondEdit))
		if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "Someone else saved this") {
			t.Errorf("%s: stale save: %d, want 409 with the reason", tc.name, rec.Code)
		}
		if got := saved(tc.first); got != firstWant {
			t.Errorf("%s: the stale save undid the first: %s = %q, want %q", tc.name, tc.first, got, firstWant)
		}
		if rec.Code != http.StatusConflict {
			continue
		}

		// The page now holds the latest version, so saving again works and
		// keeps the first person's change.
		again := map[string]string{"version": version(tc.name+" after refusal", rec.Body.String())}
		for _, m := range []map[string]string{firstEdit, secondEdit} {
			for k, v := range m {
				if k != "version" {
					again[k] = v
				}
			}
		}
		if rec := b.do(http.MethodPost, path, form(again)); rec.Code != http.StatusSeeOther {
			t.Errorf("%s: saving the latest version: %d", tc.name, rec.Code)
		}
		if saved(tc.first) != firstWant || saved(tc.second) == "" {
			t.Errorf("%s: both changes should be saved: %q %q", tc.name, saved(tc.first), saved(tc.second))
		}

		// A page opened before this change sends no version and still saves.
		if rec := b.do(http.MethodPost, path, form(map[string]string{})); rec.Code != http.StatusSeeOther {
			t.Errorf("%s: a form with no version: %d", tc.name, rec.Code)
		}
		// A mistake keeps the version, so the check still holds after it.
		bad := form(map[string]string{"email": "not an email", "version": opened})
		if rec := b.do(http.MethodPost, path, bad); rec.Code != http.StatusUnprocessableEntity || version(tc.name, rec.Body.String()) != opened {
			t.Errorf("%s: a mistake: %d, or it lost the version", tc.name, rec.Code)
		}
	}
}
