package services

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	migrations "aumkeeper/db"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"

	"github.com/jackc/pgx/v5/pgxpool"
)

func TestDelegationServiceOwnerOnly(t *testing.T) {
	ctx := context.Background()
	s := &Delegation{} // Store is never reached for these.
	ws := &domain.Workspace{ID: 1}
	form := PolicyForm{Kind: "reorder", PerAction: "25", Budget: "100", Period: "day", Days: 7}
	for name, acct := range map[string]domain.Account{
		"admin":       {User: domain.User{ID: 1}, Workspace: ws, Role: domain.RoleAdmin},
		"member":      {User: domain.User{ID: 1}, Workspace: ws, Role: domain.RoleMember},
		"store pin":   {Workspace: ws, Role: domain.RoleOwner, StoreStaffID: 3},
		"no business": {User: domain.User{ID: 1}, Role: domain.RoleOwner},
	} {
		if _, err := s.SetPolicy(ctx, acct, form); !errors.Is(err, repository.ErrNotOwner) {
			t.Errorf("%s set a policy: %v", name, err)
		}
		if err := s.Resume(ctx, acct); !errors.Is(err, repository.ErrNotOwner) {
			t.Errorf("%s resumed: %v", name, err)
		}
	}
	owner := domain.Account{User: domain.User{ID: 1}, Workspace: ws, Role: domain.RoleOwner}
	if _, err := s.SetPolicy(ctx, owner, PolicyForm{Kind: " Payroll_Release ", PerAction: "1", Budget: "1", Period: "day", Days: 1}); !errors.Is(err, repository.ErrHighAuthority) {
		t.Fatalf("high authority: %v", err)
	}
	for _, f := range []PolicyForm{
		{Kind: "reorder", PerAction: "25.001", Budget: "100", Period: "day", Days: 1},
		{Kind: "reorder", PerAction: "25", Budget: "-1", Period: "day", Days: 1},
		{Kind: "reorder", PerAction: "25", Budget: "100", Period: "day", Days: 0},
		{Kind: "reorder", PerAction: "25", Budget: "100", Period: "day", Days: 367},
	} {
		if _, err := s.SetPolicy(ctx, owner, f); !errors.Is(err, ErrInvalidInput) {
			t.Errorf("%+v: %v", f, err)
		}
	}
}

func TestDelegationServiceRoundTrip(t *testing.T) {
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
	if err := migrations.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "TRUNCATE users, workspaces RESTART IDENTITY CASCADE"); err != nil {
		t.Fatal(err)
	}
	repos := repository.New(pool)
	accounts := repository.NewAccountRepository(repos)
	u, err := accounts.UpsertUser(ctx, "delegation-svc@example.test")
	if err != nil {
		t.Fatal(err)
	}
	ws, err := accounts.CreateWorkspace(ctx, u.ID, "Owner", domain.Workspace{Name: "Delegation"})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 14, 18, 0, 0, 0, time.UTC)
	store := repository.NewDelegations(repos)
	s := &Delegation{Store: store, Now: func() time.Time { return now }}
	owner := domain.Account{User: u, Workspace: &ws, Role: domain.RoleOwner}
	p, err := s.SetPolicy(ctx, owner, PolicyForm{Kind: "reorder", Scope: "supplier:3", PerAction: "$25.00", Budget: "100", Period: "week", Days: 30})
	if err != nil {
		t.Fatal(err)
	}
	if p.PerActionLimit != 2500 || p.Budget != 10000 || !p.ExpiresAt.Equal(now.Add(30*24*time.Hour)) {
		t.Fatalf("stored %+v", p)
	}
	req := repository.DelegationRequest{Kind: "reorder", Scope: "supplier:3", Amount: 2500, RequestKey: "svc-1"}
	if d, err := store.Decide(ctx, ws.ID, u.ID, req, now); err != nil || !d.Allowed() {
		t.Fatalf("decide: %+v %v", d, err)
	}
	if err := s.Pause(ctx, owner); err != nil {
		t.Fatal(err)
	}
	req.RequestKey = "svc-2"
	if d, err := store.Decide(ctx, ws.ID, u.ID, req, now); err != nil || d.Reason != repository.DelegationReasonPaused {
		t.Fatalf("paused decide: %+v %v", d, err)
	}
	if err := s.Resume(ctx, owner); err != nil {
		t.Fatal(err)
	}
	if err := s.Revoke(ctx, owner, p.ID); err != nil {
		t.Fatal(err)
	}
	ps, err := s.Policies(ctx, owner)
	if err != nil || len(ps) != 1 || ps[0].RevokedAt == nil || ps[0].RevokedBy != u.ID {
		t.Fatalf("policies %+v %v", ps, err)
	}
	ds, err := s.Decisions(ctx, owner, 10)
	if err != nil || len(ds) != 2 || ds[0].Reason != repository.DelegationReasonPaused || ds[1].Outcome != domain.DelegationAllowed {
		t.Fatalf("decisions %+v %v", ds, err)
	}
}
