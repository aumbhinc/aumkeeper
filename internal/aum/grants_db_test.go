package aum

// Specialist access (#643) against a real database: only the owner grants,
// only named tools that accept specialists, for at most 30 days, with the
// owner's words on record; revocation and expiry stop the next request;
// nothing crosses businesses; every grant, revocation, use and refusal is
// audited.

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
)

func TestSpecialistGrants(t *testing.T) {
	f := newFixture(t, "aum_grants")
	ctx := context.Background()
	spec, err := repository.NewAccountRepository(repository.New(f.pool)).UpsertUser(ctx, "specialist@helpers.example")
	if err != nil {
		t.Fatal(err)
	}
	ownerOnly := Tool{
		Name: "owner_report", Tier: TierRead,
		Authorize: func(context.Context, Actor) error { return nil },
		Run: func(context.Context, Actor, json.RawMessage) (json.RawMessage, error) {
			return json.RawMessage(`{}`), nil
		},
	}
	ex := f.executor(t, ownerOnly)
	clock := time.Now().Truncate(time.Second) // the database keeps microseconds
	ex.Now = func() time.Time { return clock }
	asSpec := Actor{WorkspaceID: f.a.ws, UserID: spec.ID, Role: domain.RoleOwner} // the session's claim is ignored

	// Without a grant a specialist is nobody here.
	if _, err := ex.Execute(ctx, asSpec, ToolRecordSale, "no-grant-0001", saleInput(f.a.tea.ID, 1)); !errors.Is(err, ErrDenied) {
		t.Fatalf("no grant: %v", err)
	}

	week := Grant{SpecialistID: spec.ID, Tools: []string{ToolRecordSale}, Consent: "Ring up phone orders for the holiday week.",
		ExpiresAt: clock.Add(7 * 24 * time.Hour)}

	// Only the owner may grant, and only what can be granted.
	if _, err := ex.GrantAccess(ctx, f.a.asMember(), week); !errors.Is(err, ErrDenied) {
		t.Errorf("member granted: %v", err)
	}
	if _, err := ex.GrantAccess(ctx, Actor{WorkspaceID: f.a.ws, UserID: f.b.owner.ID, Role: domain.RoleOwner}, week); !errors.Is(err, ErrDenied) {
		t.Errorf("another business's owner granted: %v", err)
	}
	bad := map[string]func(*Grant){
		"ungrantable tool":   func(g *Grant) { g.Tools = []string{"owner_report"} },
		"unknown tool":       func(g *Grant) { g.Tools = []string{"pay_supplier"} },
		"no tools":           func(g *Grant) { g.Tools = nil },
		"tool twice":         func(g *Grant) { g.Tools = []string{ToolRecordSale, ToolRecordSale} },
		"no consent":         func(g *Grant) { g.Consent = "  ok  " },
		"over 30 days":       func(g *Grant) { g.ExpiresAt = clock.Add(MaxGrant + time.Minute) },
		"already ended":      func(g *Grant) { g.ExpiresAt = clock.Add(-time.Minute) },
		"self":               func(g *Grant) { g.SpecialistID = f.a.owner.ID },
		"a team member":      func(g *Grant) { g.SpecialistID = f.a.member.ID },
		"nobody":             func(g *Grant) { g.SpecialistID = 1 << 30 },
		"no specialist id":   func(g *Grant) { g.SpecialistID = 0 },
		"platform admin ask": func(g *Grant) { g.Tools = []string{"admin_users"} },
	}
	for name, mutate := range bad {
		g := week
		mutate(&g)
		if _, err := ex.GrantAccess(ctx, f.a.asOwner(), g); !errors.Is(err, ErrBadGrant) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// The database refuses an over-long grant even if code were bypassed.
	if _, err := f.pool.Exec(ctx, `INSERT INTO aum_access_grants (workspace_id, specialist_id, granted_by, tools, consent, starts_at, expires_at)
		VALUES ($1, $2, $3, '{record_sale}', 'A very long engagement', NOW(), NOW() + interval '31 days')`, f.a.ws, spec.ID, f.a.owner.ID); err == nil {
		t.Error("database accepted a 31-day grant")
	}
	if n := f.count(t, `SELECT COUNT(*) FROM aum_access_grants`); n != 0 {
		t.Fatalf("%d grants after refusals", n)
	}

	g, err := ex.GrantAccess(ctx, f.a.asOwner(), week)
	if err != nil {
		t.Fatal(err)
	}
	if !g.Live(clock) || g.GrantedBy != f.a.owner.ID || g.WorkspaceID != f.a.ws {
		t.Fatalf("grant = %+v", g)
	}

	// The specialist can now prepare a sale in A, as a specialist.
	r, err := ex.Execute(ctx, asSpec, ToolRecordSale, "spec-sale-001", saleInput(f.a.tea.ID, 2))
	if err != nil || r.Status != StatusSucceeded || !r.Verified {
		t.Fatalf("specialist sale: %+v, %v", r, err)
	}
	if n := f.count(t, `SELECT COUNT(*) FROM assistant_drafts WHERE workspace_id = $1 AND created_by = $2 AND status = 'pending'`, f.a.ws, spec.ID); n != 1 {
		t.Errorf("%d pending drafts by the specialist", n)
	}
	if n := f.count(t, `SELECT COUNT(*) FROM orders WHERE workspace_id = $1`, f.a.ws); n != 0 {
		t.Errorf("%d orders: a specialist's draft was recorded", n)
	}
	// ... but nothing outside the grant.
	if _, err := ex.Execute(ctx, asSpec, ToolSaleDraftStatus, "spec-peek-001", json.RawMessage(`{"draft_id":1}`)); !errors.Is(err, ErrDenied) {
		t.Errorf("tool outside the grant: %v", err)
	}
	if _, err := ex.Execute(ctx, asSpec, "owner_report", "spec-report-1", json.RawMessage(`{}`)); !errors.Is(err, ErrDenied) {
		t.Errorf("ungrantable tool: %v", err)
	}
	inB := Actor{WorkspaceID: f.b.ws, UserID: spec.ID, Role: domain.RoleOwner}
	if _, err := ex.Execute(ctx, inB, ToolRecordSale, "spec-in-b-001", saleInput(f.b.tea.ID, 1)); !errors.Is(err, ErrDenied) {
		t.Errorf("grant in A worked in B: %v", err)
	}
	if _, err := ex.GrantAccess(ctx, asSpec, Grant{SpecialistID: f.b.owner.ID, Tools: []string{ToolRecordSale},
		Consent: "Passing my access on to a friend.", ExpiresAt: clock.Add(time.Hour)}); !errors.Is(err, ErrDenied) {
		t.Errorf("specialist granted access onward: %v", err)
	}

	// A specialist sees and cancels only their own requests.
	own, err := ex.Execute(ctx, f.a.asOwner(), ToolRecordSale, "owner-sale-01", saleInput(f.a.tea.ID, 1))
	if err != nil || own.Status != StatusSucceeded {
		t.Fatal(own, err)
	}
	if _, err := ex.Status(ctx, asSpec, "owner-sale-01"); !errors.Is(err, ErrNotFound) {
		t.Errorf("specialist read the owner's request: %v", err)
	}
	if _, err := ex.Cancel(ctx, asSpec, "owner-sale-01"); !errors.Is(err, ErrNotFound) {
		t.Errorf("specialist cancelled the owner's request: %v", err)
	}
	if st, err := ex.Status(ctx, asSpec, "spec-sale-001"); err != nil || st.ExecutionID != r.ExecutionID {
		t.Errorf("specialist's own request: %+v, %v", st, err)
	}
	if list, err := ex.Grants(ctx, asSpec); !errors.Is(err, ErrDenied) || list != nil {
		t.Errorf("specialist listed grants: %v", err)
	}

	// B's owner can neither see nor revoke A's grant.
	if list, err := ex.Grants(ctx, f.b.asOwner()); err != nil || len(list) != 0 {
		t.Errorf("B sees grants: %v, %v", list, err)
	}
	if _, err := ex.RevokeAccess(ctx, f.b.asOwner(), g.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("B revoking A's grant: %v", err)
	}
	if _, err := ex.RevokeAccess(ctx, f.a.asMember(), g.ID); !errors.Is(err, ErrDenied) {
		t.Errorf("member revoked: %v", err)
	}

	// Expiry stops the next request, at the expiry instant.
	clock = g.ExpiresAt
	if _, err := ex.Execute(ctx, asSpec, ToolRecordSale, "spec-late-001", saleInput(f.a.tea.ID, 1)); !errors.Is(err, ErrDenied) {
		t.Errorf("expired grant: %v", err)
	}
	clock = g.ExpiresAt.Add(-time.Second)
	if r, err := ex.Execute(ctx, asSpec, ToolRecordSale, "spec-ontime-1", saleInput(f.a.tea.ID, 1)); err != nil || r.Status != StatusSucceeded {
		t.Errorf("a second before expiry: %+v, %v", r, err)
	}

	// Revocation stops it at once, and a replay of an earlier request
	// does not reopen the door.
	rev, err := ex.RevokeAccess(ctx, f.a.asOwner(), g.ID)
	if err != nil || rev.RevokedAt == nil || rev.RevokedBy != f.a.owner.ID || rev.Live(clock) {
		t.Fatalf("revoke: %+v, %v", rev, err)
	}
	if _, err := ex.Execute(ctx, asSpec, ToolRecordSale, "spec-after-01", saleInput(f.a.tea.ID, 1)); !errors.Is(err, ErrDenied) {
		t.Errorf("after revocation: %v", err)
	}
	if _, err := ex.Execute(ctx, asSpec, ToolRecordSale, "spec-sale-001", saleInput(f.a.tea.ID, 2)); !errors.Is(err, ErrDenied) {
		t.Errorf("replay after revocation: %v", err)
	}
	again, err := ex.RevokeAccess(ctx, f.a.asOwner(), g.ID)
	if err != nil || !again.RevokedAt.Equal(*rev.RevokedAt) {
		t.Errorf("second revoke: %+v, %v", again, err)
	}

	ev, err := f.store.AccessEvents(ctx, f.a.ws, g.ID)
	if err != nil {
		t.Fatal(err)
	}
	// Each request the expired, then the revoked, grant turned away is on
	// the trail too (#914).
	if got := strings.Join(ev, ","); got != "granted:record_sale,used:record_sale,refused:record_sale,used:record_sale,revoked,"+
		"refused:record_sale,refused:record_sale" {
		t.Errorf("access events = %s", got)
	}
	if ev, _ := f.store.AccessEvents(ctx, f.b.ws, g.ID); len(ev) != 0 {
		t.Errorf("B reads A's access events: %v", ev)
	}
}

// A run that starts under a grant checks the grant again under lock, so
// one revoked between the check and the start does not run.
func TestRevokedGrantCannotStart(t *testing.T) {
	f := newFixture(t, "aum_grant_race")
	ctx := context.Background()
	spec, err := repository.NewAccountRepository(repository.New(f.pool)).UpsertUser(ctx, "late@helpers.example")
	if err != nil {
		t.Fatal(err)
	}
	ex := f.executor(t)
	g, err := ex.GrantAccess(ctx, f.a.asOwner(), Grant{SpecialistID: spec.ID, Tools: []string{ToolRecordSale},
		Consent: "Help with the weekend market.", ExpiresAt: time.Now().Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ex.RevokeAccess(ctx, f.a.asOwner(), g.ID); err != nil {
		t.Fatal(err)
	}
	// The executor's check already passed (simulated by calling Begin
	// with the grant directly); the store must still refuse.
	canon, _ := canonical(saleInput(f.a.tea.ID, 1))
	now := time.Now()
	_, run, err := f.store.Begin(ctx, Start{WorkspaceID: f.a.ws, ActorID: spec.ID, Tool: ToolRecordSale, Key: "raced-key-001",
		InputHash: inputHash(ToolRecordSale, canon), Input: canon, Now: now, LeaseUntil: now.Add(time.Minute), GrantID: g.ID})
	if !errors.Is(err, ErrDenied) || run {
		t.Errorf("begin under a revoked grant: run=%v err=%v", run, err)
	}
	// And a grant for one tool does not start another.
	g2, err := ex.GrantAccess(ctx, f.a.asOwner(), Grant{SpecialistID: spec.ID, Tools: []string{ToolSaleDraftStatus},
		Consent: "Only check drafts, nothing else.", ExpiresAt: time.Now().Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	_, run, err = f.store.Begin(ctx, Start{WorkspaceID: f.a.ws, ActorID: spec.ID, Tool: ToolRecordSale, Key: "wrong-tool-01",
		InputHash: inputHash(ToolRecordSale, canon), Input: canon, Now: now, LeaseUntil: now.Add(time.Minute), GrantID: g2.ID})
	if !errors.Is(err, ErrDenied) || run {
		t.Errorf("begin with another tool's grant: run=%v err=%v", run, err)
	}
	if n := f.count(t, `SELECT COUNT(*) FROM aum_executions`); n != 0 {
		t.Errorf("%d executions", n)
	}
}
