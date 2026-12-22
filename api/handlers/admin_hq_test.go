package handlers

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/hq"
	"aumkeeper/internal/services"
)

// The Headquarters page (#1144) states a status on every row, says
// "Unknown" in words where nothing is evidenced, shows what blocks a
// blocked row, escapes everything it is given and has nothing to submit.
func TestHeadquartersPage(t *testing.T) {
	reg, err := hq.Parse([]byte(`{"asOf":"2026-12-18T22:30:00Z","source":"a <test> source","root":
	{"level":"portfolio","title":"All <b>programs</b>","status":"in_progress","children":[
	  {"level":"program","key":"P1","title":"First","status":"blocked","blocker":"Waits on <i>the founder</i>","owner":"Unit <1>","issue":1144,"pull":7,"budget":"Not recorded","note":"A & B",
	   "children":[
	    {"level":"milestone","key":"M1","title":"Deep","status":"unknown","dependsOn":["P2"],"children":[
	      {"level":"issue","title":"Leaf","status":"not_started","issue":9}]}]},
	  {"level":"program","key":"P2","title":"Second","status":"deployed","evidence":[{"label":"Deploy <run>","url":"` + hq.Repo + `issues/776#issuecomment-1"}]}]}}`))
	if err != nil {
		t.Fatal(err)
	}
	staff := domain.Account{User: domain.User{ID: 1, Email: "staff+<x>@platform.test"}, PlatformAdmin: true}
	page := headquartersPage(reg, staff)
	for _, want := range []string{
		"<h1>Headquarters</h1>",
		"<strong>Platform administration.</strong> No business is open.",
		"Signed in as staff+&lt;x&gt;@platform.test. Two-factor sign-in on this account: <strong>off</strong>.",
		"This account belongs to no business, so it can open no business's records.",
		"As of 18 December 2026, 22:30 UTC. Written from a &lt;test&gt; source.",
		"<strong>Unknown</strong> means nobody has recorded evidence. It never means done.",
		`<details open><summary><span class="lvl">Portfolio</span> All &lt;b&gt;programs&lt;/b&gt; <strong class="st">In progress</strong></summary>`,
		`<details open><summary><span class="lvl">Program</span> <strong>P1</strong> First <strong class="st">Blocked</strong></summary>`,
		"<dt>Blocked by</dt><dd>Waits on &lt;i&gt;the founder&lt;/i&gt;</dd>",
		"<dt>Held by</dt><dd>Unit &lt;1&gt;</dd>",
		`<dt>Issue</dt><dd><a href="` + hq.Repo + `issues/1144" rel="noopener">#1144</a></dd>`,
		`<dt>Pull request</dt><dd><a href="` + hq.Repo + `pull/7" rel="noopener">#7</a></dd>`,
		"<dt>Budget</dt><dd>Not recorded</dd>",
		"<dt>Note</dt><dd>A &amp; B</dd>",
		// The third level starts closed, and says what it waits for.
		`<details><summary><span class="lvl">Milestone</span> <strong>M1</strong> Deep <strong class="st">Unknown</strong></summary>`,
		"<dt>Waits for</dt><dd>P2</dd>",
		`<div class="row"><p class="head"><span class="lvl">Issue</span> Leaf <strong class="st">Not started</strong></p>`,
		`<div class="row"><p class="head"><span class="lvl">Program</span> <strong>P2</strong> Second <strong class="st">Deployed</strong></p>`,
		`<dt>Evidence</dt><dd><a href="` + hq.Repo + `issues/776#issuecomment-1" rel="noopener">Deploy &lt;run&gt;</a></dd>`,
		`<p class="tally">Directly below: 1 blocked, 1 deployed.</p>`,
		`<p class="tally">Directly below: 1 unknown.</p>`,
		`<a href="/admin">Back to administration</a>`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	for _, never := range []string{"<b>programs</b>", "<i>the founder</i>", "<form", "<script", "<input", "<button", `href="/dashboard"`} {
		if strings.Contains(page, never) {
			t.Errorf("page contains %q", never)
		}
	}

	// Staff who also belong to a business: the page names that one
	// business, as the only one this account can open, and says that
	// opening it leaves platform administration.
	owner := staff
	owner.TwoFactorOn = true
	owner.Role = domain.RoleOwner
	owner.Workspace = &domain.Workspace{ID: 7, Name: "<b>Hot</b> Deli"}
	page = headquartersPage(reg, owner)
	for _, want := range []string{
		"Two-factor sign-in on this account: <strong>on</strong>.",
		"This account also belongs to one business, as its owner. Opening it leaves platform administration.",
		`<a href="/dashboard">Open &lt;b&gt;Hot&lt;/b&gt; Deli</a>`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("owner's page lacks %q", want)
		}
	}
	if strings.Contains(page, "belongs to no business") || strings.Contains(page, "<b>Hot</b>") {
		t.Error("owner's page says the account has no business, or did not escape its name")
	}
}

// The register built into the app renders whole: every Headquarters
// milestone is on the page with a status in words.
func TestHeadquartersPageShowsTheRegister(t *testing.T) {
	reg, err := hq.Load()
	if err != nil {
		t.Fatal(err)
	}
	page := headquartersPage(reg, domain.Account{User: domain.User{Email: "staff@platform.test"}, PlatformAdmin: true})
	for _, key := range []string{"HQ-01", "HQ-02", "HQ-03", "HQ-04", "HQ-05", "HQ-06", "HQ-07", "HQ-08", "HQ-09", "HQ-10", "HQ-11", "HQ-12"} {
		if !strings.Contains(page, "<strong>"+key+"</strong>") {
			t.Errorf("milestone %s is not on the page", key)
		}
	}
	if !strings.Contains(page, `<strong class="st">Unknown</strong>`) || !strings.Contains(page, `href="`+hq.Repo+`issues/1144"`) {
		t.Error("the page should say Unknown in words and link the order's issue")
	}
	if strings.Count(page, "<details") != strings.Count(page, "</details>") || strings.Count(page, `<div class="row">`) == 0 {
		t.Error("the drill-down is not well formed")
	}
}

// Only AumKeeper staff get the page. A business's owner, admin or member
// gets the same 404 as for a page that does not exist; staff get it with
// or without a business, and without any database behind the handler.
func TestHeadquartersIsStaffOnly(t *testing.T) {
	billing := services.NewBillingService(nil, nil, services.BillingConfig{
		AdminEmails: []string{"platform@example.test"},
	})
	admin := NewAdminHandler(nil, services.NewAdminService(nil, nil), billing, nil)
	get := func(acct *domain.Account) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/admin/hq", nil)
		if acct != nil {
			req = req.WithContext(WithAccount(req.Context(), *acct))
		}
		w := httptest.NewRecorder()
		admin.ServeHTTP(w, req)
		return w
	}
	for _, role := range []string{domain.RoleOwner, domain.RoleAdmin, domain.RoleMember} {
		tenant := domain.Account{User: domain.User{ID: 1, Email: "tenant@example.test"}, Workspace: &domain.Workspace{ID: 1, Name: "Tenant Shop"}, Role: role}
		if w := get(&tenant); w.Code != http.StatusNotFound || strings.Contains(w.Body.String(), "Headquarters") {
			t.Errorf("%s of a business: status = %d, want 404 and no page", role, w.Code)
		}
	}
	// The flag alone admits nobody: the email is what is checked.
	flagged := domain.Account{User: domain.User{ID: 2, Email: "tenant@example.test"}, PlatformAdmin: true}
	if w := get(&flagged); w.Code != http.StatusNotFound {
		t.Errorf("an account with the staff flag but not the staff email: status = %d, want 404", w.Code)
	}
	if w := get(nil); w.Code != http.StatusNotFound {
		t.Errorf("no account: status = %d, want 404", w.Code)
	}

	staff := domain.Account{User: domain.User{ID: 3, Email: "platform@example.test"}, PlatformAdmin: true}
	w := get(&staff)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "<h1>Headquarters</h1>") {
		t.Fatalf("staff with no business: status = %d, want the page", w.Code)
	}
	if got := w.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", got)
	}
	if !strings.Contains(w.Body.String(), "belongs to no business") {
		t.Error("staff with no business should be told the account opens no business")
	}
	staff.Workspace, staff.Role = &domain.Workspace{ID: 9, Name: "Staff's Own Shop"}, domain.RoleOwner
	if w := get(&staff); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "Open Staff&#39;s Own Shop") {
		t.Errorf("staff who own a business: status = %d, want the page naming that business", w.Code)
	}
}
