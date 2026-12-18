package main

import (
	"encoding/json"
	"errors"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	aumtools "aumkeeper/internal/aum"
	aummemory "aumkeeper/internal/aum/memory"
)

// Every tool the app registers checks its declared input type (#909): an
// unknown field, a wrong type and a field the caller may not set are
// refused before the tool runs. A new tool is covered as soon as it is
// added to newAumRegistry.
//
// The books pool and the memory store are never used here (no tool runs),
// but they must be given: newAumRegistry leaves expense_review and the
// memory tools out without them, and those are the tools that broke when
// this check first met them.
func TestAppToolsValidateInput(t *testing.T) {
	r, err := newAumRegistry(nil, nil, &pgxpool.Pool{}, &aummemory.Store{}, aumtools.AssistantTools(nil, nil)...)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{aumtools.ToolRecordSale, aumtools.ToolReorderList, aumtools.ToolExpenseReview,
		aumtools.ToolRecallContext, aumtools.ToolProposeMemory,
		aumtools.ToolSupplierInvoice, aumtools.ToolGrossProfit, aumtools.ToolProductPhoto} {
		if !slices.Contains(r.Names(), name) {
			t.Fatalf("%s is not registered: this test would not cover it", name)
		}
	}
	for _, name := range r.Names() {
		for _, in := range []string{`{"unexpected":1}`, `{"workspace_id":2}`, `{"user_id":2}`, `[]`, `null`} {
			if err := r.Validate(name, json.RawMessage(in)); !errors.Is(err, aumtools.ErrBadInput) {
				t.Errorf("%s accepted %s: %v", name, in, err)
			}
		}
	}
	// A tool that forgets to declare its Input refuses every field, which
	// the loop above cannot tell from a correct refusal. So each tool's own
	// fields must also be accepted.
	for name, in := range map[string]string{
		aumtools.ToolExpenseReview:   `{"month":"2026-11","compare_months":3}`,
		aumtools.ToolProposeMemory:   `{"kind":"objective","content":"Aim for 45%","target_margin_percent":45}`,
		aumtools.ToolSupplierInvoice: `{"supplier":"Acme","lines":[{"description":"Beans","quantity":2,"unit_cost_cents":150,"units_per_case":0}]}`,
		aumtools.ToolGrossProfit:     `{"period":"this_month"}`,
		aumtools.ToolProductPhoto:    `{"image_sha256":"ab","image_type":"image/jpeg"}`,
	} {
		if err := r.Validate(name, json.RawMessage(in)); err != nil {
			t.Errorf("%s refused its own fields %s: %v", name, in, err)
		}
	}
	// Tool inputs carry no floats: a fractional percent is refused, and so is
	// an invoice cost in dollars (the executor takes whole cents).
	if err := r.Validate(aumtools.ToolSupplierInvoice, json.RawMessage(`{"lines":[{"description":"Beans","quantity":2,"unit_cost":1.5}]}`)); !errors.Is(err, aumtools.ErrBadInput) {
		t.Errorf("supplier_invoice accepted a cost in dollars: %v", err)
	}
	if err := r.Validate(aumtools.ToolProposeMemory, json.RawMessage(`{"kind":"objective","content":"x","target_margin_percent":37.5}`)); !errors.Is(err, aumtools.ErrBadInput) {
		t.Errorf("propose_memory accepted a fractional percent: %v", err)
	}
}
