package main

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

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

	store := repository.NewCleanSlateStore(repos)
	approved := map[int]string{}
	for _, a := range []domain.Account{dev, picayune, paid} {
		approved[a.Workspace.ID] = reviewCode(t, ctx, store, a.Workspace.ID)
	}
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
	lastRefusal := func(a domain.Account) string {
		t.Helper()
		var reasons string
		if err := pool.QueryRow(ctx, `SELECT array_to_string(reasons, ' ') FROM admin_removal_audit WHERE workspace_id = $1 AND action = 'refused' ORDER BY id DESC LIMIT 1`,
			a.Workspace.ID).Scan(&reasons); err != nil {
			t.Fatal(err)
		}
		return reasons
	}
	if got := lastRefusal(dev); !strings.Contains(got, "Removal is off") {
		t.Errorf("a refusal while removal is off is recorded as %q", got)
	}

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
	if got := lastRefusal(dev); !strings.Contains(got, "REMOVE was not typed") || audits(dev, "refused") != 3 {
		t.Errorf("wrong confirmation: last reasons %q, %d refusals recorded, want 3", got, audits(dev, "refused"))
	}
	if !exists(dev) {
		t.Fatal("removed without the right name and REMOVE")
	}

	// The real removal.
	rec := do(on, staff, http.MethodPost, "/admin/clean-slate/remove", removeForm(dev, "Dev Test Store", "REMOVE"))
	if want := "/admin/clean-slate?removed=" + id(dev); rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != want {
		t.Fatalf("removal: %d to %q, want %q (no business name in the address)", rec.Code, rec.Header().Get("Location"), want)
	}
	if page := do(on, staff, http.MethodGet, "/admin/clean-slate?removed="+id(dev), nil); !strings.Contains(page.Body.String(), "Removed Dev Test Store.") {
		t.Error("the page does not confirm a removal that is on the record")
	}
	// The address alone proves nothing.
	for _, forged := range []string{id(other), "999999", "Other+Shop"} {
		if page := do(on, staff, http.MethodGet, "/admin/clean-slate?removed="+forged, nil); strings.Contains(page.Body.String(), "Removed ") {
			t.Errorf("removed=%s shows a removal that never happened", forged)
		}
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

func reviewCode(t *testing.T, ctx context.Context, store *repository.CleanSlateStore, id int) string {
	t.Helper()
	b, err := store.Business(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if len(b.ReviewCode) != repository.ReviewCodeLength {
		t.Fatalf("review code %q", b.ReviewCode)
	}
	return b.ReviewCode
}

// An approval covers what the founder saw (#1116). A customer's quote
// request, any other new or changed record, or an accepted owner claim ends
// it, also when it arrives while the removal is already waiting.
func TestCleanSlateApprovalGoesStale(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_clean_slate_stale")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	store := repository.NewCleanSlateStore(repository.New(pool))
	const admin = "staff@aumkeeper.test"

	prospect := func(name string) int {
		t.Helper()
		var id int
		if err := pool.QueryRow(ctx, `INSERT INTO workspaces (name, unclaimed) VALUES ($1, true) RETURNING id`, name).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	approve := func(id int) repository.RemovalPolicy {
		t.Helper()
		p := repository.RemovalPolicy{Approved: map[int]string{id: reviewCode(t, ctx, store, id)}}
		b, err := store.Business(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if got := p.Blockers(b); len(got) != 0 {
			t.Fatalf("just approved, but blocked: %v", got)
		}
		return p
	}
	stale := func(what string, p repository.RemovalPolicy, id int) {
		t.Helper()
		b, err := store.Business(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Join(p.Blockers(b), " "); !strings.Contains(got, "Changed since the founder reviewed it") {
			t.Errorf("%s: blockers %q, want the approval to be stale", what, got)
		}
		var blocked *repository.RemovalBlockedError
		if _, err := store.Remove(ctx, id, p, b.Name, "REMOVE", 0, admin); !errors.As(err, &blocked) {
			t.Fatalf("%s: removal returned %v, want a refusal", what, err)
		}
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	const inquiry = `INSERT INTO service_inquiries (workspace_id, name, email, message, token)
		VALUES ($1, 'Pat Example', 'pat@example.com', 'How much for a repair?', $2)`

	// A quote request.
	shop := prospect("Invented Repair Co")
	p := approve(shop)
	exec(inquiry, shop, "token-000000000001")
	stale("new quote request", p, shop)
	var audited string
	if err := pool.QueryRow(ctx, `SELECT counts->>'service_inquiries' || '/' || (counts->'rows'->>'service_inquiries')
		FROM admin_removal_audit WHERE workspace_id = $1 ORDER BY id DESC LIMIT 1`, shop).Scan(&audited); err != nil || audited != "1/1" {
		t.Errorf("audited quote requests %q, %v", audited, err)
	}
	// Seen and approved again, then changed in place, then added to elsewhere.
	p = approve(shop)
	exec(`UPDATE service_inquiries SET status = 'answered' WHERE workspace_id = $1`, shop)
	stale("answered quote request", p, shop)
	p = approve(shop)
	exec(`INSERT INTO customers (workspace_id, first_name, last_name) VALUES ($1, 'Sam', 'Example')`, shop)
	stale("new customer", p, shop)

	// A claim keeps the id and the name, and ends the approval.
	claimed := prospect("Invented Noodle Bar")
	now := time.Now()
	hash := sha256.Sum256([]byte("clean slate claim"))
	if _, err := repository.CreateOwnerClaim(ctx, pool, admin, claimed, "claimant@example.com", hash[:], now, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	p = approve(claimed)
	if _, err := repository.AcceptOwnerClaim(ctx, pool, hash[:], now); err != nil {
		t.Fatal(err)
	}
	b, err := store.Business(ctx, claimed)
	if err != nil || b.Name != "Invented Noodle Bar" || b.Unclaimed {
		t.Fatalf("after the claim: %+v, %v", b, err)
	}
	stale("accepted claim", p, claimed)

	// A request that is still being saved when the removal starts: the
	// removal waits for the row lock, then sees it.
	late := prospect("Invented Key Cutting")
	p = approve(late)
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, inquiry, late, "token-000000000002"); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := store.Remove(ctx, late, p, "Invented Key Cutting", "REMOVE", 0, admin)
		done <- err
	}()
	select {
	case err := <-done:
		t.Fatalf("the removal did not wait for the quote request: %v", err)
	case <-time.After(500 * time.Millisecond):
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	var blocked *repository.RemovalBlockedError
	if err := <-done; !errors.As(err, &blocked) {
		t.Fatalf("removal returned %v, want a refusal", err)
	}

	var left int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM service_inquiries WHERE workspace_id IN ($1, $2)`, shop, late).Scan(&left); err != nil || left != 2 {
		t.Fatalf("quote requests left: %d, %v", left, err)
	}
}

// The real router: an administrator with no business of their own reaches
// the page and removes an approved business (#889, #1116).
func TestCleanSlateRouteForAdminWithoutBusiness(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_clean_slate_route")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	var shop int
	if err := pool.QueryRow(ctx, `INSERT INTO workspaces (name, unclaimed) VALUES ('Invented Florist', true) RETURNING id`).Scan(&shop); err != nil {
		t.Fatal(err)
	}
	code := reviewCode(t, ctx, repository.NewCleanSlateStore(repository.New(pool)), shop)
	t.Setenv("ADMIN_EMAILS", "staff@platform.test")
	t.Setenv("BASE_URL", "https://app.test")
	t.Setenv("CLEAN_SLATE_APPROVED_IDS", strconv.Itoa(shop)+":"+code)
	t.Setenv("CLEAN_SLATE_PROTECTED_IDS", "")
	app := secureHandler(buildRoutesWithMailer(render.NewRenderer(loadTemplates(t), false), pool, &captureMailer{}), false)

	accounts := repository.NewAccountRepository(repository.New(pool))
	staff, err := accounts.UpsertUser(ctx, "staff@platform.test")
	if err != nil {
		t.Fatal(err)
	}
	raw := sha256.Sum256([]byte("clean slate staff session"))
	token := base64.RawURLEncoding.EncodeToString(raw[:])
	hash := sha256.Sum256([]byte(token))
	if err := accounts.CreateSession(ctx, staff.ID, hash[:], time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	b := &browser{t: t, app: app, cookies: map[string]string{handlers.SessionCookie: token}}

	for _, path := range []string{"/admin/clean-slate", "/admin/clean-slate/preview?ws=" + strconv.Itoa(shop)} {
		rec := b.do(http.MethodGet, path, nil)
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Invented Florist") {
			t.Fatalf("%s: %d to %q", path, rec.Code, rec.Header().Get("Location"))
		}
	}
	rec := staffPost(b, "/admin/clean-slate/remove", url.Values{"ws": {strconv.Itoa(shop)}, "name": {"Invented Florist"}, "confirm": {"REMOVE"}})
	if want := "/admin/clean-slate?removed=" + strconv.Itoa(shop); rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != want {
		t.Fatalf("remove: %d to %q, want %q", rec.Code, rec.Header().Get("Location"), want)
	}
}

// ParseApprovals wants an id and the review code the dry run showed.
func TestParseApprovals(t *testing.T) {
	approved, bad := handlers.ParseApprovals(" 3:0123456789abcdef, 7:ABCDEF0123456789,,9,10:abc,11:zzzzzzzzzzzzzzzz,3:0123456789abcdef")
	if len(approved) != 2 || approved[3] != "0123456789abcdef" || approved[7] != "abcdef0123456789" {
		t.Errorf("approved %v", approved)
	}
	if strings.Join(bad, ",") != "9,10:abc,11:zzzzzzzzzzzzzzzz,3:0123456789abcdef" {
		t.Errorf("bad %v", bad)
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
