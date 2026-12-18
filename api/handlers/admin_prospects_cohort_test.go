package handlers

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"aumkeeper/internal/prospectimport"
	"aumkeeper/internal/repository"
)

func TestRestrictedCategory(t *testing.T) {
	for cat, want := range map[string]bool{
		"Smoke shop": true, "Market: groceries, provisions, wine and beer": true,
		"Pizza restaurant and beer garden": true, "Ethiopian grocery": false,
		"Grocery and taqueria": false, "Barber": false, "": false,
	} {
		if got := restrictedCategory(cat); got != want {
			t.Errorf("%q: got %v want %v", cat, got, want)
		}
		pkg := buildProspectPackage(repository.ProspectPreview{Name: "x", Address: "y", Category: cat}, false, nil, "")
		if pkg.Restricted != want {
			t.Errorf("%q: package restricted %v", cat, pkg.Restricted)
		}
	}
}

// Cohort 001: each business is prepared privately once, from its reviewed
// draft, with nothing priced, published or sent.
func TestAdminProspectsPrepareFromDraft(t *testing.T) {
	pool, ctx := prospectPool(t)
	mux := prospectMux(pool)
	all, err := prospectimport.Drafts()
	if err != nil {
		t.Fatal(err)
	}
	names := []string{}
	for _, n := range all {
		names = append(names, n.Draft.Name)
	}
	clean := func() {
		_, _ = pool.Exec(ctx, `DELETE FROM workspaces WHERE unclaimed AND name = ANY($1)`, names)
	}
	clean()
	t.Cleanup(clean)

	list := prospectDo(mux, prospectAdmin, "GET", "/admin/prospects", nil)
	if list.Code != http.StatusOK || !strings.Contains(list.Body.String(), "Prepare a reviewed business") {
		t.Fatalf("list: %d", list.Code)
	}
	for _, n := range all {
		if !strings.Contains(list.Body.String(), strings.ReplaceAll(n.Draft.Name, "&", "&amp;")) {
			t.Errorf("list misses %s", n.Draft.Name)
		}
	}

	// Anyone but an admin, an unknown draft, a GET: nothing.
	if w := prospectDo(mux, "owner@example.test", "POST", "/admin/prospects/from-draft", url.Values{"draft": {"dash-in"}}); w.Code != http.StatusNotFound {
		t.Fatalf("non-admin: %d", w.Code)
	}
	if w := prospectDo(mux, prospectAdmin, "POST", "/admin/prospects/from-draft", url.Values{"draft": {"no-such"}}); w.Code != http.StatusNotFound {
		t.Fatalf("unknown draft: %d", w.Code)
	}

	prepare := func(slug string) string {
		t.Helper()
		w := prospectDo(mux, prospectAdmin, "POST", "/admin/prospects/from-draft", url.Values{"draft": {slug}})
		if w.Code != http.StatusSeeOther {
			t.Fatalf("prepare %s: %d %s", slug, w.Code, w.Body.String())
		}
		return w.Header().Get("Location")
	}
	d, _, _ := prospectimport.DraftBySlug("dash-in")
	loc := prepare("dash-in")
	var ws int
	if err := pool.QueryRow(ctx, `SELECT id FROM workspaces WHERE unclaimed AND name=$1`, d.Name).Scan(&ws); err != nil {
		t.Fatal(err)
	}
	if want := fmt.Sprintf("msg=prepared-%d-with-%d-items", ws, len(d.Menu)); !strings.Contains(loc, want) {
		t.Fatalf("redirect %q, want %q", loc, want)
	}
	one := func(q string, args ...any) int {
		var n int
		if err := pool.QueryRow(ctx, q, args...).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if n := one(`SELECT count(*) FROM products WHERE workspace_id=$1`, ws); n != len(d.Menu) {
		t.Fatalf("products %d, want %d", n, len(d.Menu))
	}
	if n := one(`SELECT count(*) FROM products WHERE workspace_id=$1 AND (price<>0 OR online_price IS NOT NULL OR online_published)`, ws); n != 0 {
		t.Fatalf("%d products priced or published", n)
	}
	if n := one(`SELECT count(*) FROM storefronts WHERE workspace_id=$1 AND enabled`, ws); n != 0 {
		t.Fatal("storefront enabled")
	}
	if n := one(`SELECT count(*) FROM ownership_claims WHERE workspace_id=$1`, ws); n != 0 {
		t.Fatal("an owner claim was made")
	}
	if n := one(`SELECT count(*) FROM prospect_audit WHERE workspace_id=$1 AND admin_email=$2 AND action IN ('create','import_draft')`, ws, prospectAdmin); n != 2 {
		t.Fatalf("audit rows %d, want 2", n)
	}
	if n := one(`SELECT count(*) FROM workspaces WHERE id=$1 AND time_zone='America/Chicago' AND industry=$2`, ws, d.Category); n != 1 {
		t.Fatal("profile not set from the draft")
	}

	// Preparing it again opens the same workspace, and adds nothing.
	if loc := prepare("dash-in"); !strings.Contains(loc, fmt.Sprintf("already-prepared-%d", ws)) {
		t.Fatalf("second prepare: %q", loc)
	}
	if n := one(`SELECT count(*) FROM workspaces WHERE unclaimed AND name=$1`, d.Name); n != 1 {
		t.Fatalf("%d workspaces for one business", n)
	}

	// The smoke shop gets a profile and no products at all.
	h, _, _ := prospectimport.DraftBySlug("heaven-n-sky")
	prepare("heaven-n-sky")
	var hs int
	if err := pool.QueryRow(ctx, `SELECT id FROM workspaces WHERE unclaimed AND name=$1`, h.Name).Scan(&hs); err != nil {
		t.Fatal(err)
	}
	if n := one(`SELECT count(*) FROM products WHERE workspace_id=$1`, hs); n != 0 {
		t.Fatalf("smoke shop has %d products", n)
	}

	// Loading a draft into an existing prospect: same rules, re-import adds nothing.
	imp := fmt.Sprintf("/admin/prospects/%d/import/dash-in", ws)
	if w := prospectDo(mux, prospectAdmin, "POST", imp, nil); w.Code != http.StatusSeeOther || !strings.Contains(w.Header().Get("Location"), fmt.Sprintf("imported-0-new-%d-existing", len(d.Menu))) {
		t.Fatalf("re-import: %d %q", w.Code, w.Header().Get("Location"))
	}
	if w := prospectDo(mux, prospectAdmin, "POST", fmt.Sprintf("/admin/prospects/%d/import/no-such", ws), nil); w.Code != http.StatusNotFound {
		t.Fatalf("unknown draft import: %d", w.Code)
	}
	var owned int
	if err := pool.QueryRow(ctx, `INSERT INTO workspaces (name, industry, time_zone, unclaimed) VALUES ('Owned cohort test','Retail','',false) RETURNING id`).Scan(&owned); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = pool.Exec(ctx, `DELETE FROM workspaces WHERE id=$1`, owned) })
	if w := prospectDo(mux, prospectAdmin, "POST", fmt.Sprintf("/admin/prospects/%d/import/dash-in", owned), nil); w.Code != http.StatusNotFound {
		t.Fatalf("import into an owned business: %d", w.Code)
	}
	if n := one(`SELECT count(*) FROM products WHERE workspace_id=$1`, owned); n != 0 {
		t.Fatal("import reached an owned business")
	}
}
