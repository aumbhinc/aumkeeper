package aum

// A specialist works only with their own drafts (#643, #890): a grant for
// sale_draft_status reads the drafts the specialist made, never the team's
// drafts with their customers and totals. Skipped without
// TEST_DATABASE_URL; CI sets it.

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
)

func TestSpecialistReadsOnlyOwnDrafts(t *testing.T) {
	f := newFixture(t, "aum_specialist_drafts")
	ctx := context.Background()
	spec, err := repository.NewAccountRepository(repository.New(f.pool)).UpsertUser(ctx, "specialist@drafts.example")
	if err != nil {
		t.Fatal(err)
	}
	ex := f.executor(t)
	status := func(a Actor, key string, id int) Result {
		t.Helper()
		r, err := ex.Execute(ctx, a, ToolSaleDraftStatus, key, json.RawMessage(fmt.Sprintf(`{"draft_id":%d}`, id)))
		if err != nil {
			t.Fatalf("%s: %v", key, err)
		}
		return r
	}

	// A member's draft for a named customer.
	res, err := ex.Execute(ctx, f.a.asMember(), ToolRecordSale, "team-draft-01",
		json.RawMessage(fmt.Sprintf(`{"lines":[{"product_id":%d,"quantity":2}],"payment":"cash","customer":"Ana Ruiz"}`, f.a.tea.ID)))
	if err != nil || res.Status != StatusSucceeded {
		t.Fatalf("member draft: %+v, %v", res, err)
	}
	team := draftOf(t, res)

	if _, err := ex.GrantAccess(ctx, f.a.asOwner(), Grant{SpecialistID: spec.ID, Tools: []string{ToolRecordSale, ToolSaleDraftStatus},
		Consent: "Take phone orders this week.", ExpiresAt: time.Now().Add(24 * time.Hour)}); err != nil {
		t.Fatal(err)
	}
	asSpec := Actor{WorkspaceID: f.a.ws, UserID: spec.ID, Role: domain.RoleOwner} // the session's claim is ignored

	// The team's draft reads as one that does not exist: no customer, no
	// total, no lines.
	r := status(asSpec, "spec-peek-0001", team.ID)
	if r.Status != StatusFailed || len(r.Output) != 0 {
		t.Fatalf("specialist read the team's draft: %+v (%s)", r, r.Output)
	}
	missing := status(asSpec, "spec-peek-0002", team.ID+1000)
	if r.Error != missing.Error {
		t.Errorf("someone else's draft answers %q, a missing one %q", r.Error, missing.Error)
	}

	// Their own draft reads as usual.
	res, err = ex.Execute(ctx, asSpec, ToolRecordSale, "spec-draft-001", saleInput(f.a.tea.ID, 1))
	if err != nil || res.Status != StatusSucceeded {
		t.Fatalf("specialist draft: %+v, %v", res, err)
	}
	own := draftOf(t, res)
	if r := status(asSpec, "spec-own-00001", own.ID); r.Status != StatusSucceeded || draftOf(t, r).ID != own.ID {
		t.Fatalf("specialist's own draft: %+v", r)
	}

	// Members and the owner still see the team's drafts.
	for _, a := range []Actor{f.a.asOwner(), f.a.asMember()} {
		if r := status(a, fmt.Sprintf("team-read-%05d", a.UserID), own.ID); r.Status != StatusSucceeded || draftOf(t, r).ID != own.ID {
			t.Errorf("user %d: %+v", a.UserID, r)
		}
	}
}
