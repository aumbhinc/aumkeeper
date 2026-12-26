package handlers

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
)

// Staff can prepare a design draft only while the owner's grant includes
// it; the live store never changes until the owner publishes (#1403).
func TestSupportDesignDraftNeedsGrantAndOwnerPublishes(t *testing.T) {
	d := newDelegEnv(t)
	h := NewAdminProspectsHandler(d.pool, func(e string) bool { return e == prospectAdmin })
	mux := http.NewServeMux()
	mux.Handle("GET /admin/prospects/{id}/edit", h)
	mux.Handle("GET /admin/prospects/{id}/design", h)
	mux.Handle("POST /admin/prospects/{id}/design", h)
	path := fmt.Sprintf("/admin/prospects/%d/design", d.ws)
	form := func(rev, headline string) url.Values {
		return url.Values{"revision": {rev}, "headline": {headline}, "subline": {"Order ahead."}, "accent": {"pomegranate"}, "type": {"standard"},
			"button_label": {"Order now"}, "button_target": {"products"}, "seo_title": {"Test Store"}, "seo_description": {"A test store."}}
	}
	do := func(email, method string, f url.Values) int { return prospectDo(mux, email, method, path, f).Code }
	live := func() string {
		var s string
		if err := d.pool.QueryRow(d.ctx, `SELECT theme::text FROM storefronts WHERE workspace_id=$1`, d.ws).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	before := live()

	refused := func(when string) {
		t.Helper()
		for _, m := range []string{"GET", "POST"} {
			if code := do(prospectAdmin, m, form("0", "No")); code != http.StatusNotFound {
				t.Errorf("%s: %s = %d, want 404", when, m, code)
			}
		}
	}
	refused("no grant")
	d.grant(t, "info", "catalog")
	refused("grant without design")

	d.grant(t, "design")
	if code := d.admin("POST", "/info"); code != http.StatusNotFound {
		t.Errorf("design grant allowed an info edit: %d", code)
	}
	if code := do("someone@example.test", "GET", nil); code != http.StatusNotFound {
		t.Errorf("not staff: %d, want 404", code)
	}

	// The owner's own draft choices outside the staff form are kept.
	if _, err := repository.SaveStudioDraft(d.ctx, d.pool, d.ws, d.owner.User, domain.StoreTheme{Hero: domain.StoreHero{Headline: "Mine", HideBanner: true}}, 0); err != nil {
		t.Fatal(err)
	}
	if code := do(prospectAdmin, "POST", form("0", "Overwrites the owner")); code != http.StatusConflict {
		t.Errorf("stale revision: %d, want 409", code)
	}
	if code := do(prospectAdmin, "POST", form("1", "<b>no</b>")); code != http.StatusBadRequest {
		t.Errorf("markup: %d, want 400", code)
	}
	if code := do(prospectAdmin, "POST", form("1", "Hot chicken, ready when you are")); code != http.StatusSeeOther {
		t.Fatalf("save draft: %d", code)
	}
	if live() != before {
		t.Fatal("a staff draft changed the live store")
	}
	draft, err := repository.LoadStudioDraft(d.ctx, d.pool, d.ws)
	if err != nil || draft.Theme.Hero.Headline != "Hot chicken, ready when you are" || !draft.Theme.Hero.HideBanner || draft.Revision != 2 || draft.UpdatedBy != 0 {
		t.Fatalf("draft = %+v, %v", draft, err)
	}
	if page := prospectDo(mux, prospectAdmin, "GET", path, nil).Body.String(); !strings.Contains(page, "Hot chicken, ready when you are") || strings.Contains(strings.ToLower(page), "publish now") {
		t.Error("staff page must show the draft and offer no publishing")
	}
	owner := d.support(d.owner, "GET", "/support-access", nil).Body.String()
	if !strings.Contains(owner, prospectAdmin) || !strings.Contains(owner, "edit_design_draft") || !strings.Contains(owner, `href="/online-store/design"`) {
		t.Error("owner page must show who prepared the draft and link to its review")
	}

	// Only now, by the owner, does it go live.
	if _, err := repository.PublishStudioDraft(d.ctx, d.pool, d.ws, d.owner.User, 2); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(live(), "Hot chicken") {
		t.Fatal("the owner's publish did not go live")
	}

	// A page left open on a finished draft can't publish or replace the next
	// one, whether the first was published or discarded.
	last := 2
	for _, end := range []string{"published", "discarded"} {
		if code := do(prospectAdmin, "POST", form("0", "Unseen "+end)); code != http.StatusSeeOther {
			t.Fatalf("staff draft after one was %s: %d", end, code)
		}
		if _, err := repository.PublishStudioDraft(d.ctx, d.pool, d.ws, d.owner.User, last); !errors.Is(err, repository.ErrStudioDraftConflict) {
			t.Errorf("%s: an old page published text the owner never saw: %v", end, err)
		}
		if code := do(prospectAdmin, "POST", form(fmt.Sprint(last), "Old staff page")); code != http.StatusConflict {
			t.Errorf("%s: an old staff page replaced a newer draft: %d", end, code)
		}
		now, err := repository.LoadStudioDraft(d.ctx, d.pool, d.ws)
		if err != nil || now.Revision <= last {
			t.Fatalf("%s: draft number %d after %d, %v", end, now.Revision, last, err)
		}
		last = now.Revision
		if err := repository.DiscardStudioDraft(d.ctx, d.pool, d.ws); err != nil {
			t.Fatal(err)
		}
	}

	d.support(d.owner, "POST", "/support-access/revoke", url.Values{})
	refused("after revoke")
	d.grant(t, "design")
	if _, err := d.pool.Exec(d.ctx, `UPDATE support_delegations SET granted_at=now()-interval '1 hour', expires_at=now()-interval '1 second' WHERE workspace_id=$1 AND revoked_at IS NULL`, d.ws); err != nil {
		t.Fatal(err)
	}
	refused("after expiry")
}
