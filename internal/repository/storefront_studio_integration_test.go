package repository

import (
	"context"
	"errors"
	"os"
	"strconv"
	"testing"
	"time"

	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Store Studio drafts (#921, #922): a draft is validated, kept per
// workspace, and never seen by customers or by another workspace until it
// is published.
func TestStudioDraftIsPrivateAndValidated(t *testing.T) {
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	suffix := strconv.FormatInt(time.Now().UnixNano(), 36)

	shop := func(name string) (int, domain.User, string) {
		t.Helper()
		email := "studio-" + name + "-" + suffix + "@example.test"
		ws := newWorkspace(t, ctx, pool, email)
		var owner domain.User
		if err := pool.QueryRow(ctx, `SELECT id, email FROM users WHERE email = $1`, email).Scan(&owner.ID, &owner.Email); err != nil {
			t.Fatal(err)
		}
		slug := "studio-" + name + "-" + suffix
		if err := SaveStorefront(ctx, pool, ws.ID, Storefront{WorkspaceID: ws.ID, Slug: slug, DisplayName: "Studio " + name, PickupAddress: "1 Main St", Enabled: true}); err != nil {
			t.Fatal(err)
		}
		return ws.ID, owner, slug
	}
	a, ownerA, slugA := shop("a")
	b, _, slugB := shop("b")

	// A new store has the default look and an unchanged, unsaved draft.
	d, err := LoadStudioDraft(ctx, pool, a)
	if err != nil {
		t.Fatal(err)
	}
	if d.Revision != 0 || d.Changed || !d.Theme.Equal(domain.StoreTheme{}) {
		t.Fatalf("fresh draft: %+v", d)
	}

	// Save a draft.
	theme := domain.StoreTheme{Accent: "forest", Type: "large",
		Hero: domain.StoreHero{Headline: "Tamales every morning", HideBanner: true}, Sections: domain.SectionOrder("hero", "products", "pickup")}
	d, err = SaveStudioDraft(ctx, pool, a, ownerA, theme, 0)
	if err != nil {
		t.Fatal(err)
	}
	if d.Revision != 1 || !d.Changed || !d.Theme.Equal(theme) || d.UpdatedBy != ownerA.ID {
		t.Fatalf("saved draft: %+v", d)
	}

	// Customers still see the published (default) look, through every
	// projection the storefront uses.
	live, err := PublicStorefront(ctx, pool, slugA)
	if err != nil {
		t.Fatal(err)
	}
	if !live.Theme.Equal(domain.StoreTheme{}) {
		t.Fatalf("live store shows the draft: %+v", live.Theme)
	}
	if own, err := OwnerStorefront(ctx, pool, a); err != nil || !own.Theme.Equal(domain.StoreTheme{}) {
		t.Fatalf("owner projection shows the draft: %+v %v", own.Theme, err)
	}
	var liveRaw string
	if err := pool.QueryRow(ctx, `SELECT theme::text FROM storefronts WHERE workspace_id = $1`, a).Scan(&liveRaw); err != nil || liveRaw != "{}" {
		t.Fatalf("storefronts.theme changed: %q %v", liveRaw, err)
	}

	// Another workspace sees neither A's draft nor a changed store.
	other, err := LoadStudioDraft(ctx, pool, b)
	if err != nil {
		t.Fatal(err)
	}
	if other.Revision != 0 || other.Changed {
		t.Fatalf("workspace B sees A's draft: %+v", other)
	}
	if liveB, err := PublicStorefront(ctx, pool, slugB); err != nil || !liveB.Theme.Equal(domain.StoreTheme{}) {
		t.Fatalf("workspace B's store changed: %+v %v", liveB.Theme, err)
	}

	// A stale editor cannot overwrite a newer draft; a current one can.
	if _, err := SaveStudioDraft(ctx, pool, a, ownerA, domain.StoreTheme{Accent: "plum"}, 0); !errors.Is(err, ErrStudioDraftConflict) {
		t.Fatalf("second first-save: %v", err)
	}
	if _, err := SaveStudioDraft(ctx, pool, a, ownerA, domain.StoreTheme{Accent: "plum"}, 7); !errors.Is(err, ErrStudioDraftConflict) {
		t.Fatalf("stale revision: %v", err)
	}
	d, err = SaveStudioDraft(ctx, pool, a, ownerA, domain.StoreTheme{Accent: "plum"}, 1)
	if err != nil || d.Revision != 2 || d.Theme.Accent != "plum" {
		t.Fatalf("current revision: %+v %v", d, err)
	}

	// Invalid themes never reach the table.
	for _, bad := range []domain.StoreTheme{
		{Accent: "#ff0000"},
		{Hero: domain.StoreHero{Headline: "<b>hi</b>"}},
		{Sections: domain.SectionOrder("hero")},
	} {
		if _, err := SaveStudioDraft(ctx, pool, a, ownerA, bad, 2); !errors.Is(err, domain.ErrInvalidStoreTheme) {
			t.Fatalf("%+v: %v", bad, err)
		}
	}
	if d, _ := LoadStudioDraft(ctx, pool, a); d.Revision != 2 || d.Theme.Accent != "plum" {
		t.Fatalf("a refused save changed the draft: %+v", d)
	}

	// A workspace without a storefront has no draft and cannot make one.
	bare := newWorkspace(t, ctx, pool, "studio-bare-"+suffix+"@example.test")
	if _, err := LoadStudioDraft(ctx, pool, bare.ID); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("load without storefront: %v", err)
	}
	if _, err := SaveStudioDraft(ctx, pool, bare.ID, ownerA, theme, 0); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("save without storefront: %v", err)
	}

	// The database refuses a non-object theme even if code tried one.
	if _, err := pool.Exec(ctx, `UPDATE storefronts SET theme = '[]' WHERE workspace_id = $1`, a); err == nil {
		t.Fatal("storefronts.theme accepted a non-object")
	}

	// Discarding the draft leaves the live store as it was.
	if err := DiscardStudioDraft(ctx, pool, a); err != nil {
		t.Fatal(err)
	}
	if d, err := LoadStudioDraft(ctx, pool, a); err != nil || d.Revision != 0 || d.Changed {
		t.Fatalf("after discard: %+v %v", d, err)
	}
	if err := DiscardStudioDraft(ctx, pool, a); err != nil {
		t.Fatalf("discard twice: %v", err)
	}
}
