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
	"time"

	"aumkeeper/api/handlers"
	"aumkeeper/db"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
)

// An owner changes many existing records at once, after checking them, and
// can undo it (#1708).
func TestBulkEdit(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_bulk_edit")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	repo := repository.NewBulkEditRepository(repository.New(pool))
	mux := http.NewServeMux()
	handlers.NewBulkEditHandler(render.NewRenderer(loadTemplates(t), false), repo, time.UTC).
		Register(mux, func(h http.Handler) http.Handler { return h })
	account := func(email string) domain.Account {
		a := newAccount(t, ctx, pool, email)
		a.Role = domain.RoleOwner
		return a
	}
	owner, other := account("owner@bulk.test"), account("other@bulk.test")
	ws := owner.Workspace.ID

	add := func(sql string, args ...any) (id int64) {
		t.Helper()
		if err := pool.QueryRow(ctx, sql+" RETURNING id", args...).Scan(&id); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
		return id
	}
	addStaff := func(ws int, first, role string) int64 {
		return add(`INSERT INTO staff (workspace_id, first_name, last_name, job_role, email, status) VALUES ($1, $2, 'Bulk', $3, $4, 'active')`,
			ws, first, role, fmt.Sprintf("%s%d@staff.test", strings.ToLower(first), ws))
	}
	value := func(table, column string, id int64) (v string) {
		t.Helper()
		if err := pool.QueryRow(ctx, "SELECT "+column+"::text FROM "+table+" WHERE id = $1", id).Scan(&v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	call := func(acct domain.Account, method, target string, form url.Values) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, target, strings.NewReader(form.Encode()))
		if method == http.MethodPost {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		rec := httptest.NewRecorder()
		asAccount(acct, mux).ServeHTTP(rec, req)
		return rec
	}
	// check prepares a change and returns its address.
	check := func(kind string, form url.Values) string {
		t.Helper()
		rec := call(owner, http.MethodPost, "/bulk-edit/"+kind+"/check", form)
		if rec.Code != http.StatusSeeOther {
			t.Fatalf("check %s %v: %d %s", kind, form, rec.Code, rec.Body)
		}
		return rec.Header().Get("Location")
	}
	do := func(at, what string) {
		t.Helper()
		if rec := call(owner, http.MethodPost, at+"/"+what, nil); rec.Code != http.StatusSeeOther {
			t.Fatalf("%s: %d %s", what, rec.Code, rec.Body)
		}
	}
	has := func(at string, wants ...string) {
		t.Helper()
		page := call(owner, http.MethodGet, at, nil).Body.String()
		for _, w := range wants {
			if !strings.Contains(page, w) {
				t.Errorf("%s is missing %q", at, w)
			}
		}
	}
	ids := func(ids ...int64) (out []string) {
		for _, id := range ids {
			out = append(out, fmt.Sprint(id))
		}
		return out
	}

	ana, ben, cat := addStaff(ws, "Ana", "Cook"), addStaff(ws, "Ben", "Clerk"), addStaff(ws, "Cat", "Shift lead")
	theirs := addStaff(other.Workspace.ID, "Zed", "Cook")

	has("/bulk-edit/staff", "Change several people", "Ana Bulk", "Clerk", "All 3 people")
	if page := call(owner, http.MethodGet, "/bulk-edit/staff", nil).Body.String(); strings.Contains(page, "Zed") {
		t.Error("another business's staff are listed")
	}

	// Checking changes nothing. Another business's id is not even counted.
	at := check("staff", url.Values{"field": {"role"}, "action": {"set"}, "value": {" Shift  lead "}, "scope": {"ticked"}, "id": ids(ana, ben, cat, theirs)})
	has(at, "2 people will change", "1 person already like this", "Cook → Shift lead", "Change 2 people")
	if got := value("staff", "job_role", ana); got != "Cook" {
		t.Fatalf("checking changed a record to %q", got)
	}

	// Ben is edited by someone else in between, so his edit is kept.
	if _, err := pool.Exec(ctx, `UPDATE staff SET job_role = 'Manager' WHERE id = $1`, ben); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for range 4 { // an impatient owner
		wg.Go(func() { call(owner, http.MethodPost, at+"/apply", nil) })
	}
	wg.Wait()
	has(at, "Done", "1 person changed", "1 person left alone", "Undo this change")
	if a, b, z := value("staff", "job_role", ana), value("staff", "job_role", ben), value("staff", "job_role", theirs); a != "Shift lead" || b != "Manager" || z != "Cook" {
		t.Errorf("after applying: %q, %q, %q", a, b, z)
	}

	// Undo gives back only what the change did.
	do(at, "undo")
	do(at, "undo")
	has(at, "Undone", "1 person back to the old value")
	do(at, "apply") // too late: it must stay undone
	if a, b := value("staff", "job_role", ana), value("staff", "job_role", ben); a != "Cook" || b != "Manager" {
		t.Errorf("after undo: %q, %q", a, b)
	}
	has("/bulk-edit/staff", "Changes made", "Job role set to “Shift lead”: 1 person, undone", "owner@bulk.test")

	// A record changed after the change was made keeps its newer value.
	at = check("staff", url.Values{"field": {"role"}, "action": {"replace"}, "find": {"Cook"}, "with": {"Line cook"}, "scope": {"all"}})
	do(at, "apply")
	if _, err := pool.Exec(ctx, `UPDATE staff SET job_role = 'Baker' WHERE id = $1`, ana); err != nil {
		t.Fatal(err)
	}
	do(at, "undo")
	has(at, "1 person left alone")
	if got := value("staff", "job_role", ana); got != "Baker" {
		t.Errorf("undo overwrote a newer value: %q", got)
	}

	// Everything in a search, and a deleted record.
	at = check("staff", url.Values{"field": {"status"}, "value": {"inactive"}, "scope": {"all"}, "q": {"cat"}})
	has(at, "1 person will change", "Active → Inactive")
	if _, err := pool.Exec(ctx, `DELETE FROM staff WHERE id = $1`, cat); err != nil {
		t.Fatal(err)
	}
	do(at, "apply")
	has(at, "1 person left alone", "Deleted record")
	if got := value("staff", "status", ben); got != "active" {
		t.Errorf("a record outside the search is %q", got)
	}

	// Customers: the walk-in customer is never offered or changed.
	kim := add(`INSERT INTO customers (workspace_id, first_name, last_name, email) VALUES ($1, 'Kim', 'Shop', 'kim@c.test')`, ws)
	walkIn := add(`INSERT INTO customers (workspace_id, first_name, last_name, email, is_walk_in) VALUES ($1, 'Walk-in', 'customer', '', TRUE)`, ws)
	at = check("customers", url.Values{"field": {"price-level"}, "value": {"wholesale"}, "scope": {"ticked"}, "id": ids(kim, walkIn)})
	do(at, "apply")
	if k, w := value("customers", "price_level", kim), value("customers", "price_level", walkIn); k != "wholesale" || w != "retail" {
		t.Errorf("customers: %q, walk-in %q", k, w)
	}

	// Suppliers: a number, and an archived one is out of reach.
	acme := add(`INSERT INTO suppliers (workspace_id, name, terms) VALUES ($1, 'Acme', 'Net 30')`, ws)
	gone := add(`INSERT INTO suppliers (workspace_id, name, archived_at) VALUES ($1, 'Gone', NOW())`, ws)
	at = check("suppliers", url.Values{"field": {"lead-time"}, "value": {"7"}, "scope": {"ticked"}, "id": ids(acme, gone)})
	do(at, "apply")
	if a, g := value("suppliers", "lead_time_days", acme), value("suppliers", "lead_time_days", gone); a != "7" || g != "0" {
		t.Errorf("suppliers: %q, archived %q", a, g)
	}
	do(check("suppliers", url.Values{"field": {"terms"}, "action": {"clear"}, "scope": {"all"}}), "apply")
	if got := value("suppliers", "terms", acme); got != "" {
		t.Errorf("terms not cleared: %q", got)
	}
	// The profile's fields (#1731).
	for field, want := range map[string][2]string{"kind": {"kind", "non_inventory"}, "address": {"address", "12 Market St"},
		"website": {"website", "www.acme.test"}, "account-number": {"account_number", "A-1001"}} {
		do(check("suppliers", url.Values{"field": {field}, "action": {"set"}, "value": {want[1]}, "scope": {"ticked"}, "id": ids(acme)}), "apply")
		if got := value("suppliers", want[0], acme); got != want[1] {
			t.Errorf("suppliers %s = %q, want %q", field, got, want[1])
		}
	}

	// Refusals. What was typed and ticked comes back.
	for name, c := range map[string]struct {
		form url.Values
		want string
	}{
		"nobody ticked": {url.Values{"field": {"role"}, "action": {"set"}, "value": {"Cook"}}, "Choose at least one person."},
		"only theirs":   {url.Values{"field": {"role"}, "action": {"set"}, "value": {"Cook"}, "id": ids(theirs)}, "Choose at least one person."},
		"no value":      {url.Values{"field": {"role"}, "action": {"set"}, "id": ids(ana)}, "To empty the field, choose Clear."},
		"not a status":  {url.Values{"field": {"status"}, "value": {"owner"}, "id": ids(ana)}, "Choose one of the listed values."},
	} {
		rec := call(owner, http.MethodPost, "/bulk-edit/staff/check", c.form)
		if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), c.want) {
			t.Errorf("%s: %d, no %q", name, rec.Code, c.want)
		}
	}
	if page := call(owner, http.MethodPost, "/bulk-edit/staff/check", url.Values{"field": {"role"}, "action": {"set"}, "id": ids(ana)}).Body.String(); !strings.Contains(page, fmt.Sprintf(`value="%d" checked`, ana)) {
		t.Error("the tick was lost")
	}
	if rec := call(owner, http.MethodPost, "/bulk-edit/staff/check", url.Values{"field": {"wage"}, "value": {"1"}, "id": ids(ana)}); rec.Code != http.StatusBadRequest {
		t.Errorf("a field that isn't offered: %d", rec.Code)
	}

	// Another business can't open, apply or undo it; a member can't use the
	// page, even one whose session still says owner.
	at = check("staff", url.Values{"field": {"role"}, "action": {"set"}, "value": {"Taken over"}, "scope": {"all"}})
	member := owner
	member.Role = domain.RoleMember
	stale := other
	stale.Workspace = owner.Workspace
	for _, c := range []struct {
		acct         domain.Account
		method, path string
		want         int
	}{
		{other, http.MethodGet, at, http.StatusNotFound},
		{other, http.MethodPost, at + "/apply", http.StatusNotFound},
		{other, http.MethodPost, at + "/undo", http.StatusNotFound},
		{member, http.MethodGet, "/bulk-edit/staff", http.StatusForbidden},
		{member, http.MethodPost, at + "/apply", http.StatusForbidden},
		{stale, http.MethodPost, at + "/apply", http.StatusForbidden},
		{owner, http.MethodPost, at + "/undo", http.StatusConflict}, // not applied yet
		{owner, http.MethodGet, strings.Replace(at, "staff", "customers", 1), http.StatusNotFound},
		{owner, http.MethodGet, "/bulk-edit/invoices", http.StatusNotFound},
	} {
		if rec := call(c.acct, c.method, c.path, nil); rec.Code != c.want {
			t.Errorf("%s %s: %d, want %d", c.method, c.path, rec.Code, c.want)
		}
	}

	// A change prepared yesterday is not applied today.
	if _, err := pool.Exec(ctx, `UPDATE bulk_edits SET created_at = NOW() - INTERVAL '25 hours' WHERE status = 'prepared'`); err != nil {
		t.Fatal(err)
	}
	if rec := call(owner, http.MethodPost, at+"/apply", nil); rec.Code != http.StatusConflict {
		t.Errorf("an old change: %d", rec.Code)
	}
	if got := value("staff", "job_role", ben); got != "Manager" {
		t.Errorf("a refused change was made: %q", got)
	}
}

// The largest bulk edit fits in one request: the server answers within 10 s.
func TestBulkEditTenThousand(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_bulk_edit_large")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	owner := newAccount(t, ctx, pool, "owner@large.test")
	ws := owner.Workspace.ID
	if _, err := pool.Exec(ctx, `
		INSERT INTO customers (workspace_id, first_name, last_name, email)
		SELECT $1, 'Customer', n::text, 'c' || n || '@large.test' FROM generate_series(1, $2::int) n`, ws, domain.BulkEditMax); err != nil {
		t.Fatal(err)
	}
	repo := repository.NewBulkEditRepository(repository.New(pool))
	k, _ := repository.BulkKindOf("customers")
	f, _ := k.Field("city")
	set := domain.BulkChange{Action: domain.BulkSet, Value: "Garland"}
	timed := func(what string, do func() error) {
		t.Helper()
		start := time.Now()
		if err := do(); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		took := time.Since(start)
		t.Logf("%s: %v", what, took.Round(time.Millisecond))
		if took > 8*time.Second {
			t.Errorf("%s took %v", what, took)
		}
	}
	var id int64
	timed("check", func() (err error) {
		id, err = repo.Prepare(ctx, ws, k, f, set, nil, repository.BulkFilter{}, owner.User)
		return err
	})
	timed("apply", func() error { return repo.Apply(ctx, ws, k, id, owner.User) })
	e, _, err := repo.Get(ctx, ws, k, id, 1)
	if err != nil || e.Applied != domain.BulkEditMax || e.Left != 0 {
		t.Errorf("applied %d, left %d, %v", e.Applied, e.Left, err)
	}
	timed("undo", func() error { return repo.Undo(ctx, ws, k, id, owner.User) })
	var changed int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM customers WHERE workspace_id = $1 AND city <> ''`, ws).Scan(&changed); err != nil || changed != 0 {
		t.Errorf("%d not undone, %v", changed, err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO customers (workspace_id, first_name, last_name, email) VALUES ($1, 'One', 'More', 'more@large.test')`, ws); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.Prepare(ctx, ws, k, f, set, nil, repository.BulkFilter{}, owner.User); err == nil || !strings.Contains(err.Error(), "more than") {
		t.Errorf("over the limit: %v", err)
	}
}
