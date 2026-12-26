package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"

	"aumkeeper/api/handlers"
	"aumkeeper/db"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
)

// Starting looks (#1102): one tap fills the draft, keeps the owner's words,
// and changes neither the live store nor another business.
func TestStoreStudioTemplates(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_store_studio_templates")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	shop := func(email, slug string) domain.Account {
		t.Helper()
		a := newAccount(t, ctx, pool, email)
		a.Role = domain.RoleOwner
		if err := repository.SaveStorefront(ctx, pool, a.Workspace.ID, repository.Storefront{WorkspaceID: a.Workspace.ID, Slug: slug,
			DisplayName: slug, PickupAddress: "1 Main St", Enabled: true}); err != nil {
			t.Fatal(err)
		}
		return a
	}
	owner, other := shop("looks-owner@example.test", "looks-one"), shop("looks-other@example.test", "looks-two")
	member := owner
	member.Role = domain.RoleMember

	studio := handlers.NewStoreStudioHandler(pool)
	post := func(acct domain.Account, site string, kv ...string) (int, string) {
		t.Helper()
		form := url.Values{}
		for i := 0; i < len(kv); i += 2 {
			form.Set(kv[i], kv[i+1])
		}
		req := httptest.NewRequest(http.MethodPost, "/online-store/design", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Sec-Fetch-Site", site)
		rec := httptest.NewRecorder()
		asAccount(acct, studio).ServeHTTP(rec, req)
		return rec.Code, rec.Header().Get("Location")
	}
	draft := func(acct domain.Account) repository.StudioDraft {
		t.Helper()
		d, err := repository.LoadStudioDraft(ctx, pool, acct.Workspace.ID)
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	const same = "same-origin"

	// Every look is offered on the page.
	rec := httptest.NewRecorder()
	asAccount(owner, studio).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/online-store/design", nil))
	for _, tpl := range domain.StoreTemplates {
		if !strings.Contains(rec.Body.String(), `name="template" value="`+tpl.Name+`"`) {
			t.Fatalf("the page does not offer %q", tpl.Name)
		}
	}

	// Staff and other sites are refused, and so is a name that isn't a look.
	if code, _ := post(member, same, "action", "template", "template", "grocery", "revision", "0"); code != http.StatusForbidden {
		t.Fatalf("member: %d", code)
	}
	if code, _ := post(owner, "cross-site", "action", "template", "template", "grocery", "revision", "0"); code != http.StatusForbidden {
		t.Fatalf("cross-site: %d", code)
	}
	if _, loc := post(owner, same, "action", "template", "template", "casino", "revision", "0"); loc != "/online-store/design?error=invalid" {
		t.Fatalf("unknown look: %s", loc)
	}
	if d := draft(owner); d.Revision != 0 {
		t.Fatalf("a refused request saved a draft: %+v", d)
	}

	// The owner's headline survives a look; the live store doesn't change.
	if _, loc := post(owner, same, "action", "save", "revision", "0", "headline", "Family recipes", "section-products", "1"); loc != "/online-store/design?done=saved" {
		t.Fatalf("save: %s", loc)
	}
	if _, loc := post(owner, same, "action", "template", "template", "restaurant", "revision", "1"); loc != "/online-store/design?done=template" {
		t.Fatalf("look: %s", loc)
	}
	d := draft(owner)
	if d.Revision != 2 || !d.Changed || d.Theme.Accent != "pomegranate" || d.Theme.Hero.Headline != "Family recipes" || d.Theme.Hero.ButtonLabel != "See the menu" {
		t.Fatalf("draft after the look: %+v", d)
	}
	live, err := repository.OwnerStorefront(ctx, pool, owner.Workspace.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !live.Theme.Equal(domain.StoreTheme{}) {
		t.Fatalf("a look changed the live store: %+v", live.Theme)
	}
	if o := draft(other); o.Revision != 0 || o.Changed {
		t.Fatalf("another business's draft changed: %+v", o)
	}

	// A page opened before that change can't overwrite it.
	if _, loc := post(owner, same, "action", "template", "template", "retail", "revision", "1"); loc != "/online-store/design?error=conflict" {
		t.Fatalf("stale page: %s", loc)
	}
	if d := draft(owner); d.Revision != 2 || d.Theme.Accent != "pomegranate" {
		t.Fatalf("a stale page changed the draft: %+v", d)
	}
}
