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

// Publishing a Studio draft (#932), version history (#933), rollback (#934)
// and that none of it touches products, stock or orders (#935).
func TestStorefrontPublishAndRollback(t *testing.T) {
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
		email := "publish-" + name + "-" + suffix + "@example.test"
		ws := newWorkspace(t, ctx, pool, email)
		var owner domain.User
		if err := pool.QueryRow(ctx, `SELECT id, email FROM users WHERE email = $1`, email).Scan(&owner.ID, &owner.Email); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `UPDATE workspaces SET sales_tax_rate = 0 WHERE id = $1`, ws.ID); err != nil {
			t.Fatal(err)
		}
		slug := "publish-" + name + "-" + suffix
		if err := SaveStorefront(ctx, pool, ws.ID, Storefront{WorkspaceID: ws.ID, Slug: slug, DisplayName: "Publish " + name, PickupAddress: "1 Main St", Enabled: true}); err != nil {
			t.Fatal(err)
		}
		return ws.ID, owner, slug
	}
	a, owner, slugA := shop("a")
	b, ownerB, _ := shop("b")

	// Business data that publishing must never touch: a product with
	// stock and an open pickup order holding some of it.
	var tea int
	if err := pool.QueryRow(ctx, `INSERT INTO products (workspace_id, sku, name, price, stock_quantity, status, online_published, online_pickup, online_price)
		VALUES ($1, 'TEA', 'Tea', 4, 50, 'active', true, true, 4) RETURNING id`, a).Scan(&tea); err != nil {
		t.Fatal(err)
	}
	if _, err := CreateGuestPickup(ctx, pool, GuestPickup{
		WorkspaceID: a, Slug: slugA, Name: "Ana Lee", Email: "ana-" + suffix + "@example.test", Phone: "555-0100",
		Token: "publish-and-rollback-order-token-" + suffix, ExpectedCents: 800, UnitPrices: []int64{400},
		Items: []domain.OrderItem{{ProductID: tea, Quantity: 2}}, Now: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}
	snapshot := func() string {
		t.Helper()
		var s string
		if err := pool.QueryRow(ctx, `SELECT
			(SELECT COALESCE(string_agg(p::text, '|' ORDER BY p.id), '') FROM products p WHERE p.workspace_id = $1) || '#' ||
			(SELECT COALESCE(string_agg(o::text, '|' ORDER BY o.id), '') FROM orders o WHERE o.workspace_id = $1) || '#' ||
			(SELECT COALESCE(string_agg(i::text, '|' ORDER BY i.id), '') FROM order_items i JOIN orders o ON o.id = i.order_id WHERE o.workspace_id = $1)`, a).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	before := snapshot()
	live := func(ws int) domain.StoreTheme {
		t.Helper()
		s, err := OwnerStorefront(ctx, pool, ws)
		if err != nil {
			t.Fatal(err)
		}
		return s.Theme
	}
	audits := func() int {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM audit_events WHERE workspace_id = $1 AND subject = 'online store design'`, a).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	// Nothing to publish yet; bad requests are refused.
	if _, err := PublishStudioDraft(ctx, pool, a, owner, 1); !errors.Is(err, ErrNoStudioDraft) {
		t.Fatalf("publish without draft: %v", err)
	}
	if _, err := PublishStudioDraft(ctx, pool, a, domain.User{}, 1); err == nil {
		t.Fatal("publish without an actor was accepted")
	}

	// The owner reviewed revision 1, then the draft changed: refused.
	first := domain.StoreTheme{Accent: "forest", Hero: domain.StoreHero{Headline: "Fresh tea"}}
	if _, err := SaveStudioDraft(ctx, pool, a, owner, first, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := SaveStudioDraft(ctx, pool, a, owner, first, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := PublishStudioDraft(ctx, pool, a, owner, 1); !errors.Is(err, ErrStudioDraftConflict) {
		t.Fatalf("stale publish: %v", err)
	}
	if !live(a).Equal(domain.StoreTheme{}) || audits() != 0 {
		t.Fatal("a refused publish changed the live store or wrote an audit entry")
	}

	// Publishing the reviewed revision makes it live, records version 1,
	// clears the draft and audits it.
	v1, err := PublishStudioDraft(ctx, pool, a, owner, 2)
	if err != nil {
		t.Fatal(err)
	}
	if v1.Version != 1 || v1.Source != "draft" || v1.Theme != first || live(a) != first {
		t.Fatalf("publish: %+v live %+v", v1, live(a))
	}
	if d, err := LoadStudioDraft(ctx, pool, a); err != nil || d.Revision != 0 || d.Changed {
		t.Fatalf("draft after publish: %+v %v", d, err)
	}
	if audits() != 1 {
		t.Fatal("publish was not audited")
	}
	if _, err := PublishStudioDraft(ctx, pool, a, owner, 2); !errors.Is(err, ErrNoStudioDraft) {
		t.Fatalf("publishing twice: %v", err)
	}

	// A second version, then a draft in progress.
	second := domain.StoreTheme{Accent: "plum", Sections: domain.SectionOrder("products", "pickup")}
	if _, err := SaveStudioDraft(ctx, pool, a, owner, second, 0); err != nil {
		t.Fatal(err)
	}
	next, err := LoadStudioDraft(ctx, pool, a)
	if err != nil {
		t.Fatal(err)
	}
	if v, err := PublishStudioDraft(ctx, pool, a, owner, next.Revision); err != nil || v.Version != 2 {
		t.Fatalf("second publish: %+v %v", v, err)
	}
	wip := domain.StoreTheme{Accent: "teal"}
	if _, err := SaveStudioDraft(ctx, pool, a, owner, wip, 0); err != nil {
		t.Fatal(err)
	}

	// Rollback restores version 1 exactly, as version 3, keeps the draft.
	v3, err := RollbackStorefront(ctx, pool, a, owner, 1)
	if err != nil {
		t.Fatal(err)
	}
	if v3.Version != 3 || v3.Source != "rollback" || v3.RestoredFrom != 1 || live(a) != first {
		t.Fatalf("rollback: %+v live %+v", v3, live(a))
	}
	if d, _ := LoadStudioDraft(ctx, pool, a); d.Revision != next.Revision+1 || d.Theme != wip {
		t.Fatalf("rollback lost the draft in progress: %+v", d)
	}
	if audits() != 3 {
		t.Fatalf("audit entries = %d, want 3", audits())
	}
	if _, err := RollbackStorefront(ctx, pool, a, owner, 99); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("rollback to a missing version: %v", err)
	}

	// History, newest first, for this workspace only.
	vs, err := StoreVersions(ctx, pool, a)
	if err != nil {
		t.Fatal(err)
	}
	if len(vs) != 3 || vs[0].Version != 3 || vs[1].Theme != second || vs[2].Theme != first || vs[0].PublishedBy != owner.ID {
		t.Fatalf("versions: %+v", vs)
	}
	if vs, err := StoreVersions(ctx, pool, b); err != nil || len(vs) != 0 {
		t.Fatalf("workspace B sees versions: %+v %v", vs, err)
	}
	if _, err := RollbackStorefront(ctx, pool, b, ownerB, 1); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("workspace B restored A's version: %v", err)
	}
	if !live(b).Equal(domain.StoreTheme{}) {
		t.Fatal("workspace B's store changed")
	}

	// Presentation only: products, stock, prices and orders are as they were.
	if after := snapshot(); after != before {
		t.Fatalf("publishing changed business data:\nbefore %s\nafter  %s", before, after)
	}
}
