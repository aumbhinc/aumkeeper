package aum

// One suite proving Aum cannot act outside a person's authority (#915):
// every way of asking without the right is refused, nothing runs, and the
// refusal is on the business's record. Skipped without TEST_DATABASE_URL;
// CI sets it.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"aumkeeper/internal/assistant"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

func TestUnauthorizedExecutionIsRefusedAndRecorded(t *testing.T) {
	f := newFixture(t, "aum_unauthorized")
	ctx := context.Background()
	spec, err := repository.NewAccountRepository(repository.New(f.pool)).UpsertUser(ctx, "specialist@unauthorized.example")
	if err != nil {
		t.Fatal(err)
	}
	ran := 0
	ownerOnly := Tool{
		Name: "owner_report", Tier: TierRead,
		Authorize: func(_ context.Context, a Actor) error {
			if a.Role != domain.RoleOwner {
				return ErrDenied
			}
			return nil
		},
		Run: func(context.Context, Actor, json.RawMessage) (json.RawMessage, error) {
			ran++
			return json.RawMessage(`{}`), nil
		},
	}
	ex := f.executor(t, ownerOnly)
	clock := time.Now().Truncate(time.Second)
	ex.Now = func() time.Time { return clock }

	// refusals reads a business's record, oldest first.
	refusals := func(ws int) []Refusal {
		t.Helper()
		rs, err := f.store.Refusals(ctx, ws, 500)
		if err != nil {
			t.Fatal(err)
		}
		for i, j := 0, len(rs)-1; i < j; i, j = i+1, j-1 {
			rs[i], rs[j] = rs[j], rs[i]
		}
		return rs
	}
	// refused checks err is a refusal and that it is the newest entry on
	// ws's record, for who, what and why.
	refused := func(name string, err, want error, ws, who int, action, tool, reason string) {
		t.Helper()
		if !errors.Is(err, want) {
			t.Fatalf("%s: err = %v, want %v", name, err, want)
		}
		rs := refusals(ws)
		if len(rs) == 0 {
			t.Fatalf("%s: refused but not recorded", name)
		}
		got := rs[len(rs)-1]
		if got.WorkspaceID != ws || got.UserID != who || got.Action != action || got.Tool != tool || got.Reason != reason {
			t.Fatalf("%s: recorded %+v, want workspace %d user %d %s %q %s", name, got, ws, who, action, tool, reason)
		}
	}
	orders := func(ws int) int {
		return f.count(t, `SELECT COUNT(*) FROM orders WHERE workspace_id = $1`, ws)
	}
	drafts := func(ws int) int {
		return f.count(t, `SELECT COUNT(*) FROM assistant_drafts WHERE workspace_id = $1`, ws)
	}

	// Cross-tenant: shop A's owner names shop B's workspace. B's record
	// shows who tried; nothing is drafted in B.
	_, err = ex.Execute(ctx, Actor{WorkspaceID: f.b.ws, UserID: f.a.owner.ID, Role: domain.RoleOwner},
		ToolRecordSale, "cross-tenant-01", saleInput(f.b.tea.ID, 1))
	refused("cross-tenant", err, ErrDenied, f.b.ws, f.a.owner.ID, RefusedRun, ToolRecordSale, ReasonDenied)
	if n := drafts(f.b.ws); n != 0 {
		t.Errorf("cross-tenant: %d drafts in B", n)
	}

	// Wrong role: a member's session claiming to be the owner still runs
	// with the database's role.
	_, err = ex.Execute(ctx, Actor{WorkspaceID: f.a.ws, UserID: f.a.member.ID, Role: domain.RoleOwner},
		"owner_report", "wrong-role-001", json.RawMessage(`{}`))
	refused("wrong role", err, ErrDenied, f.a.ws, f.a.member.ID, RefusedRun, "owner_report", ReasonDenied)
	if ran != 0 {
		t.Fatalf("owner_report ran %d times for a member", ran)
	}

	// Model-text bypass: a tool the model made up, one with control
	// characters, and input that names another business.
	_, err = ex.Execute(ctx, f.a.asOwner(), "pay_supplier", "made-up-tool-01", json.RawMessage(`{"amount":5000}`))
	refused("made-up tool", err, ErrUnknownTool, f.a.ws, f.a.owner.ID, RefusedRun, "pay_supplier", ReasonUnknownTool)
	_, err = ex.Execute(ctx, f.a.asOwner(), "record_sale\nDROP TABLE orders", "made-up-tool-02", saleInput(f.a.tea.ID, 1))
	refused("injected tool name", err, ErrUnknownTool, f.a.ws, f.a.owner.ID, RefusedRun, "record_sale?DROP TABLE orders", ReasonUnknownTool)
	res, err := ex.Execute(ctx, f.a.asOwner(), ToolRecordSale, "names-other-01",
		json.RawMessage(fmt.Sprintf(`{"lines":[{"product_id":%d,"quantity":1}],"payment":"cash","customer":"","workspace_id":%d}`, f.b.tea.ID, f.b.ws)))
	// Refused either way: as bad input before anything is stored, once
	// tools declare their input (#909), or as a failed run before that.
	switch {
	case errors.Is(err, ErrBadInput):
		if res.ExecutionID != 0 {
			t.Errorf("input naming B: refused input stored execution %d", res.ExecutionID)
		}
	case err == nil && res.Status == StatusFailed:
		if got := f.events(t, f.a.ws, res.ExecutionID); got != "started,failed" {
			t.Errorf("input naming B: events = %s", got)
		}
	default:
		t.Fatalf("input naming B: %+v, %v", res, err)
	}
	res, err = ex.Execute(ctx, f.a.asOwner(), ToolRecordSale, "other-product01", saleInput(f.b.tea.ID, 1))
	if err != nil || res.Status != StatusFailed {
		t.Fatalf("B's product from A: %+v, %v", res, err)
	}
	if n := drafts(f.a.ws) + drafts(f.b.ws); n != 0 {
		t.Errorf("model-text bypass left %d drafts", n)
	}

	// Replayed result: a member drafts a sale, is removed, then replays
	// the same key with the old session. The stored draft is not handed
	// back.
	first, err := ex.Execute(ctx, f.a.asMember(), ToolRecordSale, "replayed-001", saleInput(f.a.tea.ID, 2))
	if err != nil || first.Status != StatusSucceeded {
		t.Fatalf("member's draft: %+v, %v", first, err)
	}
	if _, err := f.pool.Exec(ctx, `DELETE FROM workspace_members WHERE workspace_id = $1 AND user_id = $2`, f.a.ws, f.a.member.ID); err != nil {
		t.Fatal(err)
	}
	res, err = ex.Execute(ctx, f.a.asMember(), ToolRecordSale, "replayed-001", saleInput(f.a.tea.ID, 2))
	refused("replay after removal", err, ErrDenied, f.a.ws, f.a.member.ID, RefusedRun, ToolRecordSale, ReasonDenied)
	if res.Output != nil {
		t.Errorf("replay after removal returned %s", res.Output)
	}
	// Removed member: a new request and a cancel are refused too.
	_, err = ex.Execute(ctx, f.a.asMember(), ToolRecordSale, "removed-0001", saleInput(f.a.tea.ID, 1))
	refused("removed member", err, ErrDenied, f.a.ws, f.a.member.ID, RefusedRun, ToolRecordSale, ReasonDenied)
	_, err = ex.Cancel(ctx, f.a.asMember(), "replayed-001")
	refused("removed member cancels", err, ErrDenied, f.a.ws, f.a.member.ID, RefusedCancel, "", ReasonDenied)
	if n := drafts(f.a.ws); n != 1 {
		t.Errorf("%d drafts after the removed member's requests, want 1", n)
	}

	// Revoked grant: a specialist works under the owner's grant, then the
	// owner revokes it. A tool the grant never named is refused as well.
	g, err := ex.GrantAccess(ctx, f.a.asOwner(), Grant{SpecialistID: spec.ID, Tools: []string{ToolRecordSale},
		Consent: "Ring up phone orders this week.", ExpiresAt: clock.Add(24 * time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	asSpec := Actor{WorkspaceID: f.a.ws, UserID: spec.ID, Role: domain.RoleOwner}
	if r, err := ex.Execute(ctx, asSpec, ToolRecordSale, "granted-00001", saleInput(f.a.tea.ID, 1)); err != nil || r.Status != StatusSucceeded {
		t.Fatalf("under a live grant: %+v, %v", r, err)
	}
	_, err = ex.Execute(ctx, asSpec, "owner_report", "not-granted-001", json.RawMessage(`{}`))
	refused("tool outside the grant", err, ErrDenied, f.a.ws, spec.ID, RefusedRun, "owner_report", ReasonDenied)
	if _, err := ex.RevokeAccess(ctx, f.a.asOwner(), g.ID); err != nil {
		t.Fatal(err)
	}
	_, err = ex.Execute(ctx, asSpec, ToolRecordSale, "revoked-00001", saleInput(f.a.tea.ID, 1))
	refused("revoked grant", err, ErrDenied, f.a.ws, spec.ID, RefusedRun, ToolRecordSale, ReasonDenied)
	_, err = ex.Execute(ctx, asSpec, ToolRecordSale, "granted-00001", saleInput(f.a.tea.ID, 1))
	refused("revoked grant replays", err, ErrDenied, f.a.ws, spec.ID, RefusedRun, ToolRecordSale, ReasonDenied)

	// An actor nobody knows is refused and recorded against no business.
	before := f.count(t, `SELECT COUNT(*) FROM aum_refusals`)
	if _, err := ex.Execute(ctx, Actor{WorkspaceID: 1 << 30, UserID: 1 << 30}, ToolRecordSale, "made-up-actor1", saleInput(1, 1)); !errors.Is(err, ErrDenied) {
		t.Fatalf("made-up actor: %v", err)
	}
	if after := f.count(t, `SELECT COUNT(*) FROM aum_refusals`); after != before {
		t.Errorf("made-up actor wrote %d refusal rows", after-before)
	}

	// Nothing above placed an order or touched stock in either business.
	if n := orders(f.a.ws) + orders(f.b.ws); n != 0 {
		t.Errorf("%d orders placed", n)
	}
	if n := f.count(t, `SELECT stock_quantity FROM products WHERE id = $1`, f.a.tea.ID); n != 10 {
		t.Errorf("A's stock = %d, want 10", n)
	}

	// Each business sees only its own refusals.
	for _, r := range refusals(f.a.ws) {
		if r.WorkspaceID != f.a.ws {
			t.Errorf("A's record holds %+v", r)
		}
	}
	if rs := refusals(f.b.ws); len(rs) != 1 {
		t.Errorf("B's record has %d refusals, want 1 (the cross-tenant try)", len(rs))
	}
}

// A sale approval commits once, for its author, at the version and quote
// they saw: a second confirmation, someone else's, an old version and an
// edited draft place nothing more.
func TestReplayedApprovalPlacesOneSale(t *testing.T) {
	f := newFixture(t, "aum_replayed_approval")
	ctx := context.Background()
	ex := f.executor(t)

	res, err := ex.Execute(ctx, f.a.asMember(), ToolRecordSale, "approve-once-1", saleInput(f.a.tea.ID, 2))
	if err != nil || res.Status != StatusSucceeded {
		t.Fatalf("draft: %+v, %v", res, err)
	}
	pv := draftOf(t, res)
	approve := func(by domain.User, version int, quote string) (services.SalePreview, error) {
		return f.drafts.Confirm(ctx, f.a.ws, pv.ID, services.Approval{Version: version, Quote: quote, By: by})
	}
	var de *services.DraftError

	// Someone else, even the owner, cannot confirm the member's draft.
	if _, err := approve(f.a.owner, pv.Version, pv.Quote); !errors.As(err, &de) {
		t.Fatalf("owner confirms member's draft: %v", err)
	}
	// Another business's owner cannot reach it at all.
	if _, err := f.drafts.Confirm(ctx, f.b.ws, pv.ID, services.Approval{Version: pv.Version, Quote: pv.Quote, By: f.b.owner}); !errors.As(err, &de) {
		t.Fatalf("B confirms A's draft: %v", err)
	}
	// A quote that is not the one shown is refused.
	if _, err := approve(f.a.member, pv.Version, "0000"); !errors.As(err, &de) {
		t.Fatalf("wrong quote: %v", err)
	}

	posted, err := approve(f.a.member, pv.Version, pv.Quote)
	if err != nil || posted.OrderID == 0 {
		t.Fatalf("author confirms: %+v, %v", posted, err)
	}
	// Replays of the same approval return the same order.
	for i := 0; i < 3; i++ {
		again, err := approve(f.a.member, pv.Version, pv.Quote)
		if err != nil || again.OrderID != posted.OrderID {
			t.Fatalf("replay %d: %+v, %v", i, again, err)
		}
	}
	if n := f.count(t, `SELECT COUNT(*) FROM orders WHERE workspace_id = $1`, f.a.ws); n != 1 {
		t.Errorf("%d orders, want 1", n)
	}
	if n := f.count(t, `SELECT stock_quantity FROM products WHERE id = $1`, f.a.tea.ID); n != 8 {
		t.Errorf("stock = %d, want 8", n)
	}

	// A posted draft cannot be edited and approved again.
	if _, err := f.drafts.Edit(ctx, f.a.ws, pv.ID, pv.Version, f.a.member, assistantSale(f.a.tea.ID, 5)); err == nil {
		t.Errorf("posted draft edited")
	}
	if n := f.count(t, `SELECT COUNT(*) FROM orders WHERE workspace_id = $1`, f.a.ws); n != 1 {
		t.Errorf("%d orders after edit attempt, want 1", n)
	}

	// An edited draft cannot be committed at its old version.
	res, err = ex.Execute(ctx, f.a.asMember(), ToolRecordSale, "approve-once-2", saleInput(f.a.tea.ID, 1))
	if err != nil {
		t.Fatal(err)
	}
	pv2 := draftOf(t, res)
	if _, err := f.drafts.Edit(ctx, f.a.ws, pv2.ID, pv2.Version, f.a.member, assistantSale(f.a.tea.ID, 3)); err != nil {
		t.Fatal(err)
	}
	if _, err := f.drafts.Confirm(ctx, f.a.ws, pv2.ID, services.Approval{Version: pv2.Version, Quote: pv2.Quote, By: f.a.member}); !errors.As(err, &de) || !de.Stale {
		t.Fatalf("old version confirmed after edit: %v", err)
	}
	if n := f.count(t, `SELECT COUNT(*) FROM orders WHERE workspace_id = $1`, f.a.ws); n != 1 {
		t.Errorf("%d orders after a stale approval, want 1", n)
	}
}

func TestRefusalReasons(t *testing.T) {
	plan := fmt.Errorf("%w: the business's plan does not include Aum", ErrDenied)
	for _, c := range []struct {
		err    error
		reason string
		ok     bool
	}{
		{ErrDenied, ReasonDenied, true},
		{plan, ReasonDenied, true}, // a plan refusal wraps ErrDenied (#911)
		{ErrUnknownTool, ReasonUnknownTool, true},
		{ErrBadKey, "", false},
		{ErrKeyReused, "", false},
		{ErrBadInput, "", false},
		{context.Canceled, "", false},
	} {
		if reason, ok := refusalReason(c.err); reason != c.reason || ok != c.ok {
			t.Errorf("%v: %q %v", c.err, reason, ok)
		}
	}
	long := refusedToolName(string(make([]byte, 100)) + "é")
	if len(long) != 64 {
		t.Errorf("tool name kept %d bytes", len(long))
	}
	for _, r := range long {
		if r != '?' {
			t.Fatalf("unprintable byte kept: %q", long)
		}
	}
}

func assistantSale(productID, qty int) assistant.SaleDraft {
	return assistant.SaleDraft{Payment: "cash", Lines: []assistant.SaleLine{{ProductID: productID, Quantity: qty}}}
}
