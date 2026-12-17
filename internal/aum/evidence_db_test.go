package aum

// Step evidence on Postgres (#918): what each step checked is stored with
// its run, on the step and on its line of the audit trail; it is shown
// only to those who may see the objective; a step that checked nothing is
// never shown as verified; a run that failed keeps none.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

func TestStepEvidenceIsStoredAndShown(t *testing.T) {
	f := newFixture(t, "aum_step_evidence")
	ctx := context.Background()
	products := services.NewProductService(repository.NewProductRepository(repository.New(f.pool)))
	low, err := products.CreateProductAs(ctx, domain.Product{WorkspaceID: f.a.ws, SKU: "LOW", Name: "Honey jar", Unit: "each",
		Price: 5, Cost: 2, StockQuantity: 1, ReorderLevel: 4, Status: domain.ProductStatusActive}, f.a.owner)
	if err != nil {
		t.Fatal(err)
	}
	// blind is a read tool that reports nothing it checked.
	blind := (&sideEffect{}).tool("blind_read", TierRead, true)
	eng := f.engine(t, nil, append(StockTools(products), blind)...)
	owner := f.a.asOwner()
	plan := Plan{Title: "Check stock and prepare a sale", Steps: []Step{
		{Ref: "sale", Tool: ToolRecordSale, Input: saleInput(f.a.tea.ID, 2)},
		{Ref: "check", Tool: ToolSaleDraftStatus, After: []string{"sale"},
			Input: json.RawMessage(`{"draft_id":{"from":"sale","path":"draft.id"}}`)},
		{Ref: "stock", Tool: ToolReorderList},
		{Ref: "blind", Tool: "blind_read"},
		{Ref: "approve", Approval: true, After: []string{"check", "stock", "blind"}},
	}}
	obj, _, _, err := eng.Submit(ctx, owner, "evidence-objective-1", plan)
	if err != nil {
		t.Fatal(err)
	}
	eng.Wait()
	if _, err := eng.Decide(ctx, owner, obj.ID, "approve", true); err != nil {
		t.Fatal(err)
	}
	eng.Wait()
	o, tasks := f.status(t, eng, owner, obj.ID)
	if o.Status != ObjectiveSucceeded {
		t.Fatalf("objective = %+v, tasks %+v", o, tasks)
	}
	var sale SaleDraftOutput
	if err := json.Unmarshal(taskByRef(tasks, "sale").Output, &sale); err != nil || sale.Draft.ID == 0 {
		t.Fatalf("sale output: %v", err)
	}
	draft := Source("sale_draft", int64(sale.Draft.ID))

	// Each step's evidence is what its tool read.
	for ref, want := range map[string]struct{ check, observed, source string }{
		"sale":    {"Saved sale draft read back", "is pending with 1 line", draft},
		"check":   {"Sale draft status read", fmt.Sprintf("draft %d is pending", sale.Draft.ID), draft},
		"stock":   {"Stock of 2 active products compared with their reorder levels", "1 out of stock", Source("product", int64(low.ID))},
		"approve": {"A person approved this step", "approved", Source("user", int64(f.a.owner.ID))},
	} {
		tk := taskByRef(tasks, ref)
		if tk.Verification() != VerificationChecked || len(tk.Evidence) == 0 {
			t.Errorf("%s: verification %s, evidence %+v", ref, tk.Verification(), tk.Evidence)
			continue
		}
		e := tk.Evidence[0]
		if e.Check != want.check || !strings.Contains(e.Observed, want.observed) || len(e.Sources) == 0 || e.Sources[0] != want.source {
			t.Errorf("%s: evidence %+v, want %+v", ref, e, want)
		}
	}
	// The stock check also says what it could not judge: tea has no level.
	if ev := taskByRef(tasks, "stock").Evidence; len(ev) != 2 || !strings.HasPrefix(ev[1].Observed, "1,") {
		t.Errorf("stock evidence = %+v", ev)
	}
	// A step that reported nothing ran, but is not shown as verified.
	b := taskByRef(tasks, "blind")
	if b.Status != TaskSucceeded || len(b.Evidence) != 0 || b.Verification() != VerificationNone {
		t.Errorf("blind = %s, %s, %+v", b.Status, b.Verification(), b.Evidence)
	}
	if js, _ := json.Marshal(b); !strings.Contains(string(js), `"verified":false`) || !strings.Contains(string(js), `"nothing_verified"`) {
		t.Errorf("blind as JSON = %s", js)
	}

	// The audit trail carries the same evidence, and says when a step
	// verified nothing.
	trail, err := eng.Trail(ctx, owner, obj.ID)
	if err != nil {
		t.Fatal(err)
	}
	lines := map[string]Event{}
	for _, e := range trail {
		if e.Event == "succeeded" || e.Event == "approved" {
			lines[e.TaskRef] = e
		}
	}
	for _, ref := range []string{"sale", "check", "stock", "approve"} {
		if e := lines[ref]; len(e.Evidence) == 0 || e.Evidence[0].Check != taskByRef(tasks, ref).Evidence[0].Check {
			t.Errorf("trail line for %s = %+v", ref, e)
		}
	}
	if e := lines["blind"]; len(e.Evidence) != 0 || e.Detail != msgNothingVerified {
		t.Errorf("trail line for blind = %+v", e)
	}

	// The executor keeps the evidence with the run, so a replay answers
	// with the same facts without running the tool again.
	res, err := eng.Runner.Execute(ctx, owner, ToolSaleDraftStatus, ExecKey(obj.ID, "check"),
		json.RawMessage(fmt.Sprintf(`{"draft_id":%d}`, sale.Draft.ID)))
	if err != nil {
		t.Fatal(err)
	}
	if !res.Replayed || len(res.Evidence) != 1 || res.Evidence[0].Sources[0] != draft {
		t.Errorf("replay = %+v", res)
	}
	if n := f.count(t, `SELECT COUNT(*) FROM aum_executions WHERE workspace_id = $1 AND evidence IS NOT NULL`, f.a.ws); n != 3 {
		t.Errorf("%d executions with evidence, want 3 (sale, check, stock)", n)
	}

	// Only those who may see the objective see its evidence: not another
	// business, and not a member who did not ask for it.
	for name, a := range map[string]Actor{"another business": f.b.asOwner(), "a member who did not ask": f.a.asMember()} {
		if _, _, err := eng.Status(ctx, a, obj.ID); !errors.Is(err, ErrNotFound) {
			t.Errorf("%s: Status err = %v", name, err)
		}
		if _, err := eng.Trail(ctx, a, obj.ID); !errors.Is(err, ErrNotFound) {
			t.Errorf("%s: Trail err = %v", name, err)
		}
	}
	// Every stored row stays in its own business.
	if n := f.count(t, `SELECT COUNT(*) FROM aum_objective_tasks WHERE workspace_id = $1 AND evidence IS NOT NULL`, f.b.ws); n != 0 {
		t.Errorf("%d tasks with evidence in the other business", n)
	}
}

// A run that fails keeps none of what it noted: evidence never stands
// behind a result that was not accepted.
func TestFailedStepKeepsNoEvidence(t *testing.T) {
	f := newFixture(t, "aum_step_evidence_fail")
	ctx := context.Background()
	member := func(_ context.Context, a Actor) error {
		if a.Role == domain.RoleOwner || a.Role == domain.RoleAdmin || a.Role == domain.RoleMember {
			return nil
		}
		return ErrDenied
	}
	noted := Evidence{Check: "Something checked", Observed: "fine"}
	failing := Tool{Name: "notes_then_fails", Tier: TierRead, Authorize: member,
		Run: func(ctx context.Context, _ Actor, _ json.RawMessage) (json.RawMessage, error) {
			NoteEvidence(ctx, noted)
			return nil, &Failure{Message: "No."}
		}}
	unverifiable := Tool{Name: "draft_unverified", Tier: TierDraft, Authorize: member,
		Run: func(ctx context.Context, _ Actor, _ json.RawMessage) (json.RawMessage, error) {
			NoteEvidence(ctx, noted)
			return json.RawMessage(`{}`), nil
		},
		Verify: func(ctx context.Context, _ Actor, _ json.RawMessage) error {
			NoteEvidence(ctx, noted)
			return errors.New("not there")
		}}
	eng := f.engine(t, nil, failing, unverifiable)
	owner := f.a.asOwner()
	obj, _, _, err := eng.Submit(ctx, owner, "evidence-objective-2", Plan{Title: "Fails", Steps: []Step{
		{Ref: "a", Tool: "notes_then_fails", MaxAttempts: 1},
		{Ref: "b", Tool: "draft_unverified", MaxAttempts: 1},
	}})
	if err != nil {
		t.Fatal(err)
	}
	eng.Wait()
	o, tasks := f.status(t, eng, owner, obj.ID)
	if o.Status != ObjectiveFailed {
		t.Fatalf("objective = %s", o.Status)
	}
	for _, tk := range tasks {
		if tk.Status != TaskFailed || len(tk.Evidence) != 0 || tk.Verification() != VerificationNotDone {
			t.Errorf("%s = %s, %s, %+v", tk.Ref, tk.Status, tk.Verification(), tk.Evidence)
		}
	}
	if n := f.count(t, `SELECT COUNT(*) FROM aum_executions WHERE workspace_id = $1 AND evidence IS NOT NULL`, f.a.ws); n != 0 {
		t.Errorf("%d failed executions kept evidence", n)
	}
	if n := f.count(t, `SELECT COUNT(*) FROM aum_objective_events WHERE workspace_id = $1 AND evidence IS NOT NULL`, f.a.ws); n != 0 {
		t.Errorf("%d trail lines with evidence for failed steps", n)
	}
}
