package repository

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
	"testing"

	"aumkeeper/internal/customdomain"

	"github.com/jackc/pgx/v5/pgxpool"
)

func domainTestPool(t *testing.T) (context.Context, *pgxpool.Pool) {
	t.Helper()
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if _, err := pool.Exec(ctx, "TRUNCATE users, workspaces RESTART IDENTITY CASCADE"); err != nil {
		t.Fatal(err)
	}
	return ctx, pool
}

func TestStorefrontDomainsIntegration(t *testing.T) {
	ctx, pool := domainTestPool(t)
	a := newWorkspace(t, ctx, pool, "domains-a@example.test")
	b := newWorkspace(t, ctx, pool, "domains-b@example.test")
	c := newWorkspace(t, ctx, pool, "domains-c@example.test")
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
	// One live domain per workspace (#1069), enforced by the database.
	if _, err := store.Add(ctx, a.ID, "www.shop-a.example.com", "token-www"); !errors.Is(err, customdomain.ErrLimit) {
		t.Fatalf("second domain for A: %v, want ErrLimit", err)
	}
	if n, err := store.CountActiveOrPending(ctx, a.ID); err != nil || n != 1 {
		t.Fatalf("count A = %d, %v", n, err)
	}

	// Unproven claims never block (#1069): B may also be pending on A's
	// hostname, but cannot list or remove A's domain.
	squat, err := store.Add(ctx, b.ID, "shop-a.example.com", "token-b")
	if err != nil || squat.WorkspaceID != b.ID || squat.ID == d.ID {
		t.Fatalf("B pending on the same hostname = %+v, %v", squat, err)
	}
	if list, err := store.ListForWorkspace(ctx, b.ID); err != nil || len(list) != 1 || list[0].ID != squat.ID {
		t.Fatalf("B lists %+v, %v", list, err)
	}
	if err := store.Remove(ctx, b.ID, d.ID); !errors.Is(err, customdomain.ErrNotFound) {
		t.Fatalf("B removed A's domain: %v", err)
	}
	list, err := store.ListForWorkspace(ctx, a.ID)
	if err != nil || len(list) != 1 || list[0].ID != d.ID {
		t.Fatalf("A lists %+v, %v", list, err)
	}

	// Due for check: both new claims have never been checked.
	due, err := store.DueForCheck(ctx, 10)
	if err != nil || len(due) != 2 {
		t.Fatalf("due = %+v, %v", due, err)
	}

	lookup := func(host string, want string, wantOK bool) {
		t.Helper()
		slug, ok, err := store.ActiveSlug(ctx, host)
		if err != nil || ok != wantOK || slug != want {
			t.Fatalf("ActiveSlug(%q) = %q, %v, %v; want %q, %v", host, slug, ok, err, want, wantOK)
		}
	}
	lookup("shop-a.example.com", "", false) // pending

	// A proves the hostname first; B's later proof is refused and B's claim
	// fails, which frees B's slot.
	if err := store.SetStatus(ctx, d.ID, customdomain.StatusVerified, "cert-1", ""); err != nil {
		t.Fatal(err)
	}
	if err := store.SetStatus(ctx, squat.ID, customdomain.StatusVerified, "", ""); !errors.Is(err, customdomain.ErrTaken) {
		t.Fatalf("B verified a hostname A proved: %v", err)
	}
	if err := store.SetStatus(ctx, squat.ID, customdomain.StatusFailed, "", "taken"); err != nil {
		t.Fatal(err)
	}
	other, err := store.Add(ctx, b.ID, "other.example.com", "token-b2")
	if err != nil {
		t.Fatalf("B add after its claim failed: %v", err)
	}
	// Once proven, nobody else can even start a claim.
	if _, err := store.Add(ctx, c.ID, "shop-a.example.com", "token-c"); !errors.Is(err, customdomain.ErrTaken) {
		t.Fatalf("C claimed a proven hostname: %v", err)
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
	lookup("other.example.com", "", false) // still pending
	lookup("unknown.example.com", "", false)
	lookup("", "", false)
	if slug, ws, ok, err := store.ActiveHost(ctx, "shop-a.example.com"); err != nil || !ok || slug != "shop-a" || ws != a.ID {
		t.Fatalf("ActiveHost = %q, %d, %v, %v", slug, ws, ok, err)
	}

	list, _ = store.ListForWorkspace(ctx, a.ID)
	got := list[0]
	if got.FlyCertID != "cert-1" || got.ActivatedAt == nil || got.LastCheckedAt == nil {
		t.Fatalf("active domain = %+v", got)
	}
	// Active and just checked: not due; B's new claim is.
	due, err = store.DueForCheck(ctx, 10)
	if err != nil || len(due) != 1 || due[0].ID != other.ID {
		t.Fatalf("due after check = %+v, %v", due, err)
	}
	if err := store.SetStatus(ctx, d.ID, customdomain.Status("bogus"), "", ""); !errors.Is(err, customdomain.ErrInvalid) {
		t.Fatalf("bogus status: %v", err)
	}
	if err := store.SetStatus(ctx, 999999, customdomain.StatusActive, "", ""); !errors.Is(err, customdomain.ErrNotFound) {
		t.Fatalf("missing id: %v", err)
	}

	// A removes; the name is free again, and the removed row cannot be revived.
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
	if n, _ := store.CountActiveOrPending(ctx, a.ID); n != 0 {
		t.Fatalf("count A after remove = %d", n)
	}
	cd, err := store.Add(ctx, c.ID, "shop-a.example.com", "token-c")
	if err != nil || cd.WorkspaceID != c.ID {
		t.Fatalf("C add after A removed = %+v, %v", cd, err)
	}
	if err := store.Remove(ctx, a.ID, cd.ID); !errors.Is(err, customdomain.ErrNotFound) {
		t.Fatalf("A removed C's domain: %v", err)
	}
	// C proves first; A's new claim can't be proven.
	ad, err := store.Add(ctx, a.ID, "shop-a.example.com", "token-a2")
	if err != nil {
		t.Fatalf("A pending again: %v", err)
	}
	if err := store.SetStatus(ctx, cd.ID, customdomain.StatusActive, "cert-c", ""); err != nil {
		t.Fatal(err)
	}
	if err := store.SetStatus(ctx, ad.ID, customdomain.StatusVerified, "", ""); !errors.Is(err, customdomain.ErrTaken) {
		t.Fatalf("A verified C's hostname: %v", err)
	}
	// C is active but has no storefront: not served.
	lookup("shop-a.example.com", "", false)
}

// #1069: concurrent adds by one workspace keep the one-domain limit, and
// concurrent proofs of one hostname let exactly one workspace hold it.
func TestStorefrontDomainsConcurrency(t *testing.T) {
	ctx, pool := domainTestPool(t)
	store := NewStorefrontDomains(pool)
	owner := newWorkspace(t, ctx, pool, "domains-race@example.test")

	const n = 8
	var wg sync.WaitGroup
	errs := make([]error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, errs[i] = store.Add(ctx, owner.ID, fmt.Sprintf("race-%d.example.com", i), fmt.Sprintf("token-%d", i))
		}(i)
	}
	wg.Wait()
	added := 0
	for _, err := range errs {
		switch {
		case err == nil:
			added++
		case !errors.Is(err, customdomain.ErrLimit):
			t.Fatalf("concurrent add: %v", err)
		}
	}
	if count, err := store.CountActiveOrPending(ctx, owner.ID); added != 1 || err != nil || count != 1 {
		t.Fatalf("concurrent adds: %d succeeded, count %d, %v; want exactly 1", added, count, err)
	}

	var claims []customdomain.Domain
	for i := 0; i < n; i++ {
		ws := newWorkspace(t, ctx, pool, fmt.Sprintf("domains-claim-%d@example.test", i))
		d, err := store.Add(ctx, ws.ID, "contested.example.com", fmt.Sprintf("claim-%d", i))
		if err != nil {
			t.Fatalf("pending claim %d: %v", i, err)
		}
		claims = append(claims, d)
	}
	won := make([]error, n)
	for i, d := range claims {
		wg.Add(1)
		go func(i int, d customdomain.Domain) {
			defer wg.Done()
			won[i] = store.SetStatus(ctx, d.ID, customdomain.StatusVerified, "", "")
		}(i, d)
	}
	wg.Wait()
	holders := 0
	for _, err := range won {
		switch {
		case err == nil:
			holders++
		case !errors.Is(err, customdomain.ErrTaken):
			t.Fatalf("concurrent proof: %v", err)
		}
	}
	if holders != 1 {
		t.Fatalf("%d workspaces hold contested.example.com, want 1", holders)
	}
}
