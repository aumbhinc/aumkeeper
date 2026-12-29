package handlers

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
)

type delegEnv struct {
	*claimEnv
	owner  domain.Account
	handle http.Handler
	item   int
}

func newDelegEnv(t *testing.T) *delegEnv {
	t.Helper()
	e := newClaimEnv(t)
	email := uniqueEmail("deleg-owner")
	token, _ := e.invite(t, email)
	if w := e.claim("POST", token); w.Code != http.StatusSeeOther {
		t.Fatalf("claim: %d", w.Code)
	}
	d := &delegEnv{claimEnv: e, handle: NewSupportAccessHandler(e.pool)}
	var uid int
	e.pool.QueryRow(e.ctx, `SELECT id FROM users WHERE email=$1`, email).Scan(&uid)
	d.owner = domain.Account{User: domain.User{ID: uid, Email: email}, Workspace: &domain.Workspace{ID: e.ws, Name: "Biz"}, Role: domain.RoleOwner}
	e.pool.QueryRow(e.ctx, `SELECT product_id FROM prospect_menu_items WHERE workspace_id=$1 ORDER BY product_id LIMIT 1`, e.ws).Scan(&d.item)
	return d
}

func (d *delegEnv) support(acct domain.Account, method, path string, form url.Values) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, nil)
	req.Body = http.NoBody
	if form != nil {
		req = httptest.NewRequest(method, path, strings.NewReader(form.Encode()))
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	req = req.WithContext(WithAccount(req.Context(), acct))
	w := httptest.NewRecorder()
	d.handle.ServeHTTP(w, req)
	return w
}

func (d *delegEnv) admin(method, path string) int {
	return prospectDo(d.mux, prospectAdmin, method, fmt.Sprintf("/admin/prospects/%d%s", d.ws, path), url.Values{
		"name": {"Delegated Name"}, "address": {"9 Help St"}, "timezone": {"America/Denver"}, "category": {"Cafe"}, "price": {"3.50"},
		"email": {uniqueEmail("x")}, "confirm": {"yes"}}).Code
}

func (d *delegEnv) grant(t *testing.T, scopes ...string) {
	t.Helper()
	if w := d.support(d.owner, "POST", "/support-access/grant", url.Values{"scope": scopes, "days": {"7"}, "confirm": {"yes"}}); w.Code != http.StatusSeeOther {
		t.Fatalf("grant: %d %s", w.Code, w.Body.String())
	} else if location := w.Header().Get("Location"); location != "/support-access" {
		t.Fatalf("grant redirect = %q, want /support-access", location)
	}
}

func TestSupportAccessScopesRevokeExpiry(t *testing.T) {
	d := newDelegEnv(t)
	item := fmt.Sprintf("/items/%d", d.item)

	// No grant: everything on a claimed business is 404 for staff.
	for _, c := range [][2]string{{"GET", "/edit"}, {"GET", "/preview"}, {"POST", "/info"}, {"POST", item + "/edit"}, {"POST", item + "/remove"}} {
		if code := d.admin(c[0], c[1]); code != http.StatusNotFound {
			t.Errorf("no delegation %s %s: %d, want 404", c[0], c[1], code)
		}
	}

	// Info only.
	d.grant(t, "info")
	if code := d.admin("POST", "/info"); code != http.StatusSeeOther {
		t.Fatalf("info in scope: %d", code)
	}
	if code := d.admin("POST", item+"/edit"); code != http.StatusNotFound {
		t.Errorf("item edit out of scope: %d, want 404", code)
	}
	if code := d.admin("POST", item+"/remove"); code != http.StatusNotFound {
		t.Errorf("item remove out of scope: %d, want 404", code)
	}
	if code := d.admin("GET", "/edit"); code != http.StatusOK {
		t.Errorf("edit page in scope: %d", code)
	}
	// Import and owner claims stay unclaimed-only.
	for _, c := range [][2]string{{"POST", "/import-delfina"}, {"POST", "/claim"}, {"POST", "/claim/revoke"}} {
		if code := d.admin(c[0], c[1]); code != http.StatusNotFound {
			t.Errorf("%s %s on claimed workspace: %d, want 404", c[0], c[1], code)
		}
	}

	// Catalog only (a new grant replaces the old one).
	d.grant(t, "catalog")
	if code := d.admin("POST", "/info"); code != http.StatusNotFound {
		t.Errorf("info after scope change: %d, want 404", code)
	}
	if code := d.admin("POST", item+"/edit"); code != http.StatusSeeOther {
		t.Fatalf("item edit in scope: %d", code)
	}
	var n int
	d.pool.QueryRow(d.ctx, `SELECT count(*) FROM support_delegations WHERE workspace_id=$1 AND revoked_at IS NULL`, d.ws).Scan(&n)
	if n != 1 {
		t.Fatalf("active delegations = %d", n)
	}

	// Staff never publish, price or enable, and nothing was ordered.
	var price float64
	var online *float64
	var published, enabled int
	d.pool.QueryRow(d.ctx, `SELECT price::float8, online_price::float8 FROM products WHERE id=$1`, d.item).Scan(&price, &online)
	d.pool.QueryRow(d.ctx, `SELECT count(*) FROM products WHERE workspace_id=$1 AND online_published`, d.ws).Scan(&published)
	d.pool.QueryRow(d.ctx, `SELECT count(*) FROM storefronts WHERE workspace_id=$1 AND enabled`, d.ws).Scan(&enabled)
	if price != 0 || online != nil || published != 0 || enabled != 0 {
		t.Fatalf("staff changed price/publish/enable: %v %v %d %d", price, online, published, enabled)
	}

	// Audit carries the admin and the delegated flag.
	d.pool.QueryRow(d.ctx, `SELECT count(*) FROM prospect_audit WHERE id > $3 AND workspace_id=$1 AND admin_email=$2 AND action IN ('edit_info','edit_item') AND detail->>'delegated'='true'`, d.ws, prospectAdmin, d.auditStart).Scan(&n)
	if n != 2 {
		t.Fatalf("delegated audit rows = %d, want 2", n)
	}
	// A bookmarked or shared URL must not override the current access state.
	page := d.support(d.owner, "GET", "/support-access?msg=untrusted-revocation", nil)
	if strings.Contains(page.Body.String(), "untrusted-revocation") || !strings.Contains(page.Body.String(), "Access is on") {
		t.Fatal("owner page must show the active grant and ignore the message in the URL")
	}
	if page.Code != http.StatusOK || !strings.Contains(page.Body.String(), prospectAdmin) || !strings.Contains(page.Body.String(), "edit_item") {
		t.Fatalf("owner page: %d", page.Code)
	}

	// Expiry applies at once.
	d.pool.Exec(d.ctx, `UPDATE support_delegations SET granted_at=now()-interval '1 hour', expires_at=now()-interval '1 second' WHERE workspace_id=$1`, d.ws)
	if code := d.admin("POST", item+"/edit"); code != http.StatusNotFound {
		t.Errorf("after expiry: %d, want 404", code)
	}
	if code := d.admin("GET", "/edit"); code != http.StatusNotFound {
		t.Errorf("edit page after expiry: %d, want 404", code)
	}

	// Revocation applies at once.
	d.grant(t, "info", "catalog")
	if code := d.admin("POST", item+"/edit"); code != http.StatusSeeOther {
		t.Fatalf("regrant: %d", code)
	}
	if w := d.support(d.owner, "POST", "/support-access/revoke", url.Values{}); w.Code != http.StatusSeeOther {
		t.Fatalf("revoke: %d", w.Code)
	} else if location := w.Header().Get("Location"); location != "/support-access" {
		t.Fatalf("revoke redirect = %q, want /support-access", location)
	}
	page = d.support(d.owner, "GET", "/support-access?msg=untrusted-grant", nil)
	body := page.Body.String()
	if page.Code != http.StatusOK || !strings.Contains(body, "Access is off") || strings.Contains(body, "untrusted-grant") || strings.Contains(body, "/support-access/revoke") {
		t.Fatalf("owner page after revoke: expected access off and no revoke control or URL message, got HTTP %d", page.Code)
	}
	for _, c := range [][2]string{{"GET", "/edit"}, {"POST", "/info"}, {"POST", item + "/edit"}, {"POST", item + "/remove"}} {
		if code := d.admin(c[0], c[1]); code != http.StatusNotFound {
			t.Errorf("after revoke %s %s: %d, want 404", c[0], c[1], code)
		}
	}
}

func TestSupportAccessOnlyOwnerAndOnlyOwnWorkspace(t *testing.T) {
	d := newDelegEnv(t)
	grant := url.Values{"scope": {"info", "catalog"}, "days": {"7"}, "confirm": {"yes"}}

	// A non-owner member of the business cannot grant or revoke.
	accounts := repository.NewAccountRepository(repository.New(d.pool))
	m, err := accounts.UpsertUser(d.ctx, uniqueEmail("member"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.pool.Exec(d.ctx, `INSERT INTO workspace_members (workspace_id, user_id, role) VALUES ($1,$2,'member')`, d.ws, m.ID); err != nil {
		t.Fatal(err)
	}
	for _, role := range []string{domain.RoleMember, domain.RoleAdmin} {
		acct := domain.Account{User: m, Workspace: &domain.Workspace{ID: d.ws}, Role: role}
		for _, p := range []string{"/support-access/grant", "/support-access/revoke"} {
			if w := d.support(acct, "POST", p, grant); w.Code != http.StatusNotFound {
				t.Errorf("%s POST %s: %d, want 404", role, p, w.Code)
			}
		}
		if w := d.support(acct, "GET", "/support-access", nil); w.Code != http.StatusNotFound {
			t.Errorf("%s GET: %d, want 404", role, w.Code)
		}
	}
	// An owner of another business cannot grant on this one (claims membership falsely).
	other, err := accounts.UpsertUser(d.ctx, uniqueEmail("other-owner"))
	if err != nil {
		t.Fatal(err)
	}
	ow, err := accounts.CreateWorkspace(d.ctx, other.ID, "Other", domain.Workspace{Name: "Other biz"})
	if err != nil {
		t.Fatal(err)
	}
	forged := domain.Account{User: other, Workspace: &domain.Workspace{ID: d.ws}, Role: domain.RoleOwner}
	if w := d.support(forged, "POST", "/support-access/grant", grant); w.Code != http.StatusNotFound {
		t.Errorf("foreign owner grant: %d, want 404", w.Code)
	}
	var n int
	d.pool.QueryRow(d.ctx, `SELECT count(*) FROM support_delegations WHERE workspace_id=$1`, d.ws).Scan(&n)
	if n != 0 {
		t.Fatalf("delegations created by non-owners: %d", n)
	}
	// Missing confirm, bad scope, bad duration are refused.
	for _, bad := range []url.Values{
		{"scope": {"info"}, "days": {"7"}},
		{"scope": {"orders"}, "days": {"7"}, "confirm": {"yes"}},
		{"scope": {"info"}, "days": {"365"}, "confirm": {"yes"}},
		{"days": {"7"}, "confirm": {"yes"}},
	} {
		if w := d.support(d.owner, "POST", "/support-access/grant", bad); w.Code != http.StatusBadRequest {
			t.Errorf("bad grant %v: %d, want 400", bad, w.Code)
		}
	}
	// The other business's own delegation does not open this workspace.
	otherOwner := domain.Account{User: other, Workspace: &ow, Role: domain.RoleOwner}
	if w := d.support(otherOwner, "POST", "/support-access/grant", grant); w.Code != http.StatusSeeOther {
		t.Fatalf("other business grant: %d", w.Code)
	}
	if code := d.admin("POST", "/info"); code != http.StatusNotFound {
		t.Errorf("another workspace's delegation applied: %d", code)
	}
	if code := d.admin("GET", "/edit"); code != http.StatusNotFound {
		t.Errorf("another workspace's delegation opened edit page: %d", code)
	}
}

func TestSupportHistoryUnavailable(t *testing.T) {
	for _, unavailable := range []bool{true, false} {
		w := httptest.NewRecorder()
		prospectPage(w, supportAccessTmpl, map[string]any{"D": &repository.Delegation{}, "HistoryUnavailable": unavailable})
		body := w.Body.String()
		if w.Code != 200 || !strings.Contains(body, "Revoke access now") || strings.Contains(body, "Nothing yet.") == unavailable || strings.Contains(body, "Support history is unavailable") != unavailable {
			t.Errorf("incorrect access controls or history when unavailable=%t", unavailable)
		}
	}
}
