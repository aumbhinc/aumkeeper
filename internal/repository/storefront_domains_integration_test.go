package repository

import (
	"context"
	"errors"
	"os"
	"testing"

	"aumkeeper/internal/customdomain"

	"github.com/jackc/pgx/v5/pgxpool"
)

func TestStorefrontDomainsIntegration(t *testing.T) {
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
	if _, err := pool.Exec(ctx, "TRUNCATE users, workspaces RESTART IDENTITY CASCADE"); err != nil {
		t.Fatal(err)
	}
	a := newWorkspace(t, ctx, pool, "domains-a@example.test")
	b := newWorkspace(t, ctx, pool, "domains-b@example.test")
	if err := SaveStorefront(ctx, pool, a.ID, Storefront{WorkspaceID: a.ID, Slug: "shop-a", DisplayName: "Shop A"}); err != nil {
		t.Fatal(err)
	}
	store := NewStorefrontDomains(pool)

	d, err := store.Add(ctx, a.ID, "shop-a.example.com", "token-a")
	if err != nil {
		t.Fatal(err)
	}
	if d.Status != customdomain.StatusPending || d.WorkspaceID != a.ID || d.VerifyToken != "token-a" || d.LastCheckedAt != nil {
		t.Fatalf("added domain = %+v", d)
	}
	// Adding twice returns the existing row with its original token.
	again, err := store.Add(ctx, a.ID, "shop-a.example.com", "token-other")
	if err != nil || again.ID != d.ID || again.VerifyToken != "token-a" {
		t.Fatalf("re-add = %+v, %v", again, err)
	}
	// Apex and www may both belong to one shop.
	www, err := store.Add(ctx, a.ID, "www.shop-a.example.com", "token-www")
	if err != nil {
		t.Fatal(err)
	}
	if n, err := store.CountActiveOrPending(ctx, a.ID); err != nil || n != 2 {
		t.Fatalf("count A = %d, %v", n, err)
	}

	// Cross-tenant: B cannot take, list or remove A's domain.
	if _, err := store.Add(ctx, b.ID, "shop-a.example.com", "token-b"); !errors.Is(err, customdomain.ErrTaken) {
		t.Fatalf("B took A's hostname: %v", err)
	}
	if list, err := store.ListForWorkspace(ctx, b.ID); err != nil || len(list) != 0 {
		t.Fatalf("B lists %+v, %v", list, err)
	}
	if err := store.Remove(ctx, b.ID, d.ID); !errors.Is(err, customdomain.ErrNotFound) {
		t.Fatalf("B removed A's domain: %v", err)
	}
	if n, err := store.CountActiveOrPending(ctx, b.ID); err != nil || n != 0 {
		t.Fatalf("count B = %d, %v", n, err)
	}
	list, err := store.ListForWorkspace(ctx, a.ID)
	if err != nil || len(list) != 2 || list[0].ID != d.ID || list[1].ID != www.ID {
		t.Fatalf("A lists %+v, %v", list, err)
	}

	// Due for check: both new domains have never been checked.
	due, err := store.DueForCheck(ctx, 10)
	if err != nil || len(due) != 2 {
		t.Fatalf("due = %+v, %v", due, err)
	}

	// ActiveSlug only for active domains of enabled storefronts.
	lookup := func(host string, want string, wantOK bool) {
		t.Helper()
		slug, ok, err := store.ActiveSlug(ctx, host)
		if err != nil || ok != wantOK || slug != want {
			t.Fatalf("ActiveSlug(%q) = %q, %v, %v; want %q, %v", host, slug, ok, err, want, wantOK)
		}
	}
	lookup("shop-a.example.com", "", false) // pending
	if err := store.SetStatus(ctx, d.ID, customdomain.StatusVerified, "cert-1", ""); err != nil {
		t.Fatal(err)
	}
	lookup("shop-a.example.com", "", false) // verified
	if err := store.SetStatus(ctx, d.ID, customdomain.StatusActive, "", ""); err != nil {
		t.Fatal(err)
	}
	lookup("shop-a.example.com", "", false) // storefront disabled
	if err := SaveStorefront(ctx, pool, a.ID, Storefront{WorkspaceID: a.ID, Slug: "shop-a", DisplayName: "Shop A", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	lookup("shop-a.example.com", "shop-a", true)
	lookup("SHOP-A.example.com.", "shop-a", true)
	lookup("www.shop-a.example.com", "", false) // still pending
	lookup("unknown.example.com", "", false)
	lookup("", "", false)

	list, _ = store.ListForWorkspace(ctx, a.ID)
	got := list[0]
	if got.FlyCertID != "cert-1" || got.ActivatedAt == nil || got.LastCheckedAt == nil {
		t.Fatalf("active domain = %+v", got)
	}
	// Active and just checked: not due; the www one still is.
	due, err = store.DueForCheck(ctx, 10)
	if err != nil || len(due) != 1 || due[0].ID != www.ID {
		t.Fatalf("due after check = %+v, %v", due, err)
	}
	if err := store.SetStatus(ctx, d.ID, customdomain.Status("bogus"), "", ""); !errors.Is(err, customdomain.ErrInvalid) {
		t.Fatalf("bogus status: %v", err)
	}
	if err := store.SetStatus(ctx, 999999, customdomain.StatusActive, "", ""); !errors.Is(err, customdomain.ErrNotFound) {
		t.Fatalf("missing id: %v", err)
	}

	// A removes; the name is free for B, and the removed row cannot be revived.
	if err := store.Remove(ctx, a.ID, d.ID); err != nil {
		t.Fatal(err)
	}
	if err := store.Remove(ctx, a.ID, d.ID); err != nil {
		t.Fatalf("second remove: %v", err)
	}
	lookup("shop-a.example.com", "", false)
	if err := store.SetStatus(ctx, d.ID, customdomain.StatusActive, "", ""); !errors.Is(err, customdomain.ErrNotFound) {
		t.Fatalf("revived removed domain: %v", err)
	}
	if n, _ := store.CountActiveOrPending(ctx, a.ID); n != 1 {
		t.Fatalf("count A after remove = %d", n)
	}
	bd, err := store.Add(ctx, b.ID, "shop-a.example.com", "token-b")
	if err != nil || bd.WorkspaceID != b.ID || bd.ID == d.ID {
		t.Fatalf("B add after A removed = %+v, %v", bd, err)
	}
	// B's pending domain does not serve, and A cannot remove it.
	lookup("shop-a.example.com", "", false)
	if err := store.Remove(ctx, a.ID, bd.ID); !errors.Is(err, customdomain.ErrNotFound) {
		t.Fatalf("A removed B's domain: %v", err)
	}
	if _, err := store.Add(ctx, a.ID, "shop-a.example.com", "token-a2"); !errors.Is(err, customdomain.ErrTaken) {
		t.Fatalf("A re-took B's hostname: %v", err)
	}
	// B active but B has no storefront: not served.
	if err := store.SetStatus(ctx, bd.ID, customdomain.StatusActive, "cert-b", ""); err != nil {
		t.Fatal(err)
	}
	lookup("shop-a.example.com", "", false)

	// Deleting a workspace deletes its domains.
	if _, err := pool.Exec(ctx, `DELETE FROM workspaces WHERE id = $1`, b.ID); err != nil {
		t.Fatal(err)
	}
	var left int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM storefront_domains WHERE workspace_id = $1`, b.ID).Scan(&left); err != nil || left != 0 {
		t.Fatalf("domains left after workspace delete = %d, %v", left, err)
	}
}
