package aum

import (
	"context"
	"encoding/json"
	"testing"

	"aumkeeper/internal/money"
)

func routineTool(name string) Tool {
	t := okTool(name, TierRoutine)
	t.Delegation = func(context.Context, Actor, json.RawMessage) (Delegated, error) {
		return Delegated{Kind: "reorder", Amount: money.Cents(100)}, nil
	}
	return t
}

// A routine tool is the only kind that commits on its own, so the registry
// refuses one that cannot be checked against the owner's delegation, cannot
// be verified, or is open to specialists.
func TestRoutineRegistryRules(t *testing.T) {
	noDelegation := routineTool("routine_a")
	noDelegation.Delegation = nil
	noVerify := routineTool("routine_b")
	noVerify.Verify = nil
	specialist := routineTool("routine_c")
	specialist.Specialists = true
	readWithDelegation := okTool("read_d", TierRead)
	readWithDelegation.Delegation = routineTool("x").Delegation
	draftWithDelegation := okTool("draft_e", TierDraft)
	draftWithDelegation.Delegation = routineTool("x").Delegation

	bad := map[string]Tool{
		"routine without delegation": noDelegation,
		"routine without verify":     noVerify,
		"routine for specialists":    specialist,
		"read with delegation":       readWithDelegation,
		"draft with delegation":      draftWithDelegation,
	}
	for name, tool := range bad {
		if _, err := NewRegistry(tool); err == nil {
			t.Errorf("%s: registry accepted it", name)
		}
	}
	r, err := NewRegistry(routineTool("routine_ok"))
	if err != nil {
		t.Fatalf("a well-formed routine tool was refused: %v", err)
	}
	if tool, ok := r.Lookup("routine_ok"); !ok || tool.Tier != TierRoutine {
		t.Errorf("lookup = %+v, %v", tool, ok)
	}
}
