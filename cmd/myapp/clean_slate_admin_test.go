package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"

	"aumkeeper/api/handlers"
	"aumkeeper/db"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
)

// The platform-admin removal path for Operation Clean Slate (#1048, #1116):
// only platform admins reach it; the inventory and dry run change nothing;
// removal is off without the founder's approved list; Picayune G Mart, any
// business with money records and any business not on the list are refused
// even when everything is typed correctly; a correct removal goes through
// the owner's own deletion steps; every look, refusal and removal is audited
// and the audit can't be changed.
func TestCleanSlateAdminRemoval(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_clean_slate_admin")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	repos := repository.New(pool)
	r := render.NewRenderer(loadTemplates(t), false)
	isAdmin := func(email string) bool { return email == "staff@aumkeeper.test" }

	dev := newAccount(t, ctx, pool, "dev@example.com")
	dev.Role = domain.RoleOwner
	picayune := newAccount(t, ctx, pool, "gmart@example.com")
	picayune.Role = domain.RoleOwner
	paid := newAccount(t, ctx, pool, "paid@example.com")
	paid.Role = domain.RoleOwner
	other := newAccount(t, ctx, pool, "other@example.com")
	other.Role = domain.RoleOwner
	staff := newAccount(t, ctx, pool, "staff@aumkeeper.test")
	staff.Role = domain.RoleOwner
	names := map[int]string{
		dev.Workspace.ID: "Dev Test Store", picayune.Workspace.ID: "Picayune G Mart",
		paid.Workspace.ID: "Paying Shop", other.Workspace.ID: "Other Shop",
	}
	for id, name := range names {
		if _, err := pool.Exec(ctx, `UPDATE workspaces SET name = $1 WHERE id = $2`, name, id); err != nil {
			t.Fatal(err)
		}
		// No running plan, so the plan check alone doesn't decide anything.
		if _, err := pool.Exec(ctx, `UPDATE subscriptions SET status = 'canceled' WHERE workspace_id = $1`, id); err != nil {
			t.Fatal(err)
		}
	}
	// A money record: a card subscription.
	if _, err := pool.Exec(ctx, `UPDATE subscriptions SET stripe_subscription_id = 'sub_test' WHERE workspace_id = $1`, paid.Workspace.ID); err != nil {
		t.Fatal(err)
	}

	approved := map[int]bool{dev.Workspace.ID: true, picayune.Workspace.ID: true, paid.Workspace.ID: true}
	store := repository.NewCleanSlateStore(repos)
	h := handlers.NewCleanSlateHandler(r, store, isAdmin, repository.RemovalPolicy{Approved: approved})
	off := handlers.NewCleanSlateHandler(r, store, isAdmin, repository.RemovalPolicy{})
	routes := func(h http.Handler) *http.ServeMux {
		mux := http.NewServeMux()
		mux.Handle("GET /admin/clean-slate", h)
		mux.Handle("GET /admin/clean-slate/preview", h)
		mux.Handle("POST /admin/clean-slate/remove", h)
		return mux
	}
	on, offMux := routes(h), routes(off)

	do := func(mux http.Handler, acct domain.Account, method, target string, form url.Values) *httptest.ResponseRecorder {
		t.Helper()
		var req *http.Request
		if form != nil {
			req = httptest.NewRequest(method, target, strings.NewReader(form.Encode()))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		} else {
			req = httptest.NewRequest(method, target, nil)
		}
		rec := httptest.NewRecorder()
		asAccount(acct, mux).ServeHTTP(rec, req)
		return rec
	}
	exists := func(a domain.Account) bool {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM workspaces WHERE id = $1`, a.Workspace.ID).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n == 1
	}
	audits := func(a domain.Account, action string) int {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM admin_removal_audit WHERE workspace_id = $1 AND action = $2`, a.Workspace.ID, action).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	id := func(a domain.Account) string { return strconv.Itoa(a.Workspace.ID) }
	removeForm := func(a domain.Account, name, confirm string) url.Values {
		return url.Values{"ws": {id(a)}, "name": {name}, "confirm": {confirm}}
	}
	wantErr := func(rec *httptest.ResponseRecorder, code string) {
		t.Helper()
		if rec.Code != http.StatusSeeOther || !strings.Contains(rec.Header().Get("Location"), "err="+code) {
			t.Fatalf("got %d to %q, want a redirect with err=%s", rec.Code, rec.Header().Get("Location"), code)
		}
	}

	// An owner who is not a platform admin gets 404 everywhere.
	for _, c := range []struct{ method, target string }{
		{http.MethodGet, "/admin/clean-slate"},
		{http.MethodGet, "/admin/clean-slate/preview?ws=" + id(dev)},
		{http.MethodPost, "/admin/clean-slate/remove"},
	} {
		var form url.Values
		if c.method == http.MethodPost {
			form = removeForm(dev, "Dev Test Store", "REMOVE")
		}
		if rec := do(on, dev, c.method, c.target, form); rec.Code != http.StatusNotFound {
			t.Errorf("owner %s %s: %d, want 404", c.method, c.target, rec.Code)
		}
	}
	if !exists(dev) {
		t.Fatal("an owner removed a business through the admin page")
	}

	// The inventory: totals, every business, suggested classes.
	page := do(on, staff, http.MethodGet, "/admin/clean-slate", nil)
	if page.Code != http.StatusOK {
		t.Fatalf("inventory: %d", page.Code)
	}
	body := page.Body.String()
	for _, want := range []string{"Users: 5.", "Businesses: 5.", "Dev Test Store", "Picayune G Mart", "Paying Shop", "Other Shop",
		"Protected", "Legitimate (keep", "Development (suggested by name)", "Unverified", "on for 3 founder-approved businesses"} {
		if !strings.Contains(body, want) {
			t.Errorf("inventory is missing %q", want)
		}
	}
	if strings.Contains(body, "gmart@example.com") {
		t.Error("the inventory shows an email address; it is counts only")
	}

	// The dry run changes nothing, lists the blockers, and is recorded.
	pre := do(on, staff, http.MethodGet, "/admin/clean-slate/preview?ws="+id(picayune), nil)
	if pre.Code != http.StatusOK || !strings.Contains(pre.Body.String(), "Protected business") || strings.Contains(pre.Body.String(), "Type REMOVE") {
		t.Fatalf("Picayune preview: %d, protected shown and no removal form expected", pre.Code)
	}
	if !exists(picayune) || audits(picayune, "preview") != 1 {
		t.Fatal("the preview must change nothing and be recorded once")
	}
	if pre := do(on, staff, http.MethodGet, "/admin/clean-slate/preview?ws="+id(dev), nil); !strings.Contains(pre.Body.String(), "Type REMOVE") {
		t.Error("an approved business with no money records should show the removal form")
	}

	// Removal is off without the founder's list.
	wantErr(do(offMux, staff, http.MethodPost, "/admin/clean-slate/remove", removeForm(dev, "Dev Test Store", "REMOVE")), "off")

	// Refused even when typed correctly: protected, money records, not approved.
	for _, c := range []struct {
		acct domain.Account
		why  string
	}{{picayune, "Protected"}, {paid, "card subscription"}, {other, "approved removal list"}} {
		wantErr(do(on, staff, http.MethodPost, "/admin/clean-slate/remove", removeForm(c.acct, names[c.acct.Workspace.ID], "REMOVE")), "blocked")
		if !exists(c.acct) {
			t.Fatalf("%s was removed", names[c.acct.Workspace.ID])
		}
		var reasons string
		if err := pool.QueryRow(ctx, `SELECT array_to_string(reasons, ' ') FROM admin_removal_audit WHERE workspace_id = $1 AND action = 'refused' ORDER BY id DESC LIMIT 1`,
			c.acct.Workspace.ID).Scan(&reasons); err != nil || !strings.Contains(reasons, c.why) {
			t.Errorf("%s refusal reasons %q (err %v), want %q", names[c.acct.Workspace.ID], reasons, err, c.why)
		}
	}

	// Wrong name, or no REMOVE: nothing happens.
	wantErr(do(on, staff, http.MethodPost, "/admin/clean-slate/remove", removeForm(dev, "Dev Store", "REMOVE")), "name")
	wantErr(do(on, staff, http.MethodPost, "/admin/clean-slate/remove", removeForm(dev, "Dev Test Store", "remove it")), "confirm")
	if !exists(dev) {
		t.Fatal("removed without the right name and REMOVE")
	}

	// The real removal.
	rec := do(on, staff, http.MethodPost, "/admin/clean-slate/remove", removeForm(dev, "Dev Test Store", "REMOVE"))
	if rec.Code != http.StatusSeeOther || !strings.Contains(rec.Header().Get("Location"), "removed=") {
		t.Fatalf("removal: %d to %q", rec.Code, rec.Header().Get("Location"))
	}
	if exists(dev) {
		t.Fatal("the approved business is still there")
	}
	var deletedBy string
	if err := pool.QueryRow(ctx, `SELECT deleted_by FROM workspace_deletions WHERE workspace_id = $1`, dev.Workspace.ID).Scan(&deletedBy); err != nil || deletedBy != "platform-admin:staff@aumkeeper.test" {
		t.Fatalf("workspace_deletions: %q, %v", deletedBy, err)
	}
	if audits(dev, "removed") != 1 {
		t.Fatal("the removal is not audited")
	}
	var users int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM users WHERE id = $1`, dev.User.ID).Scan(&users); err != nil || users != 1 {
		t.Fatalf("the owner's sign-in should stay: %d, %v", users, err)
	}
	for _, a := range []domain.Account{picayune, paid, other, staff} {
		if !exists(a) {
			t.Fatalf("business %d was removed along with the approved one", a.Workspace.ID)
		}
	}

	// The audit is append-only.
	if _, err := pool.Exec(ctx, `UPDATE admin_removal_audit SET action = 'preview'`); err == nil {
		t.Error("the audit could be updated")
	}
	if _, err := pool.Exec(ctx, `DELETE FROM admin_removal_audit`); err == nil {
		t.Error("the audit could be deleted")
	}
}

// ParseIDList reads the founder's lists and reports what it can't read.
func TestParseIDList(t *testing.T) {
	ids, bad := handlers.ParseIDList(" 3, 7,,12 ,x,-1,0")
	if len(ids) != 3 || !ids[3] || !ids[7] || !ids[12] {
		t.Errorf("ids %v", ids)
	}
	if strings.Join(bad, ",") != "x,-1,0" {
		t.Errorf("bad %v", bad)
	}
	if ids, bad := handlers.ParseIDList(""); len(ids) != 0 || len(bad) != 0 {
		t.Errorf("empty list: %v %v", ids, bad)
	}
}
