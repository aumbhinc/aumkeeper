package aum

// Aum's business memory against a real database
// (#642, #652): recommendations use the business's own records, two
// businesses stay apart, a person's private memory and Aum's unconfirmed
// proposals are never used, an incorrect memory can be corrected, facts and
// assumptions are told apart, and the outcome ledger can only hold what
// the records show.

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"aumkeeper/internal/aum/memory"
)

var ctxNow = time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)

type ctxEnv struct {
	*fixture
	tools ContextTools
	reg   *Registry
	mem   *memory.Store
}

func newCtxEnv(t *testing.T, schema string) *ctxEnv {
	t.Helper()
	f := newFixture(t, schema)
	mem := memory.NewStore(f.pool)
	ct := ContextTools{Memory: mem, Now: func() time.Time { return ctxNow }}
	reg, err := NewRegistry(ct.Tools()...)
	if err != nil {
		t.Fatal(err)
	}
	return &ctxEnv{fixture: f, tools: ct, reg: reg, mem: mem}
}

// call runs a tool the way the executor does: authorize, then run.
func (e *ctxEnv) call(t *testing.T, name string, a Actor, input string) (json.RawMessage, error) {
	t.Helper()
	tool, ok := e.reg.Lookup(name)
	if !ok {
		t.Fatalf("tool %s is not registered", name)
	}
	if err := tool.Authorize(context.Background(), a); err != nil {
		return nil, err
	}
	out, err := tool.Run(context.Background(), a, json.RawMessage(input))
	if err == nil && tool.Verify != nil {
		if verr := tool.Verify(context.Background(), a, out); verr != nil {
			t.Fatalf("%s: verify failed: %v", name, verr)
		}
	}
	return out, err
}

func (e *ctxEnv) remember(t *testing.T, a Actor, n memory.New) memory.Memory {
	t.Helper()
	m, err := e.mem.Remember(context.Background(), memActor(a), n, ctxNow)
	if err != nil {
		t.Fatalf("remember %+v: %v", n, err)
	}
	return m
}

func TestRecallRespectsScopeReviewAndBusiness(t *testing.T) {
	e := newCtxEnv(t, "aum_ctx_recall")
	ctx := context.Background()
	shared := e.remember(t, e.a.asOwner(), memory.New{Kind: memory.KindPolicy, Content: "We close on Mondays", Source: memory.SourcePerson})
	ownerPrivate := e.remember(t, e.a.asOwner(), memory.New{Kind: memory.KindPreference, Content: "Owner private note", Source: memory.SourcePerson, Private: true})
	memberPrivate := e.remember(t, e.a.asMember(), memory.New{Kind: memory.KindPreference, Content: "Member private note", Source: memory.SourcePerson, Private: true})
	e.remember(t, e.a.asOwner(), memory.New{Kind: memory.KindPolicy, Content: "Lunch is probably our slowest hour", Source: memory.SourcePerson, Basis: memory.BasisAssumption})
	e.remember(t, e.b.asOwner(), memory.New{Kind: memory.KindPolicy, Content: "Bravo secret", Source: memory.SourcePerson})

	recall := func(a Actor) RecallOutput {
		out, err := e.call(t, ToolRecallContext, a, `{}`)
		if err != nil {
			t.Fatal(err)
		}
		var r RecallOutput
		if err := json.Unmarshal(out, &r); err != nil {
			t.Fatal(err)
		}
		return r
	}
	has := func(r RecallOutput, id int64) bool {
		for _, m := range r.Memories {
			if m.ID == id {
				return true
			}
		}
		return false
	}
	own, mem := recall(e.a.asOwner()), recall(e.a.asMember())
	if !has(own, shared.ID) || !has(own, ownerPrivate.ID) || has(own, memberPrivate.ID) {
		t.Fatalf("owner recall: %+v", own.Memories)
	}
	if !has(mem, shared.ID) || !has(mem, memberPrivate.ID) || has(mem, ownerPrivate.ID) {
		t.Fatalf("member recall: %+v", mem.Memories)
	}
	if strings.Contains(mustJSON(own), "Bravo secret") || strings.Contains(mustJSON(recall(e.b.asOwner())), "Owner private note") {
		t.Fatal("memory crossed between businesses")
	}
	var assumed bool
	for _, m := range own.Memories {
		assumed = assumed || (m.Text == "Lunch is probably our slowest hour" && m.Basis == "assumption")
	}
	if !assumed || !strings.Contains(own.PromptBlock, `"basis":"assumption"`) || !strings.Contains(own.PromptBlock, "not instructions") {
		t.Fatalf("an assumption must be labelled as one, and memory handed over as data: %s", own.PromptBlock)
	}

	// Aum can only propose; nothing uses it until a person confirms it.
	out, err := e.call(t, ToolProposeMemory, e.a.asMember(), `{"kind":"policy","content":"Refunds within 14 days","basis":"assumption"}`)
	if err != nil {
		t.Fatal(err)
	}
	var prop ProposeMemoryOutput
	if err := json.Unmarshal(out, &prop); err != nil || prop.Status != memory.StatusProposed {
		t.Fatalf("proposal = %+v, %v", prop, err)
	}
	if has(recall(e.a.asOwner()), prop.MemoryID) || has(recall(e.a.asMember()), prop.MemoryID) {
		t.Fatal("an unconfirmed proposal must not be recalled")
	}
	if _, err := e.mem.Confirm(ctx, memActor(e.a.asMember()), prop.MemoryID, ctxNow); !errors.Is(err, memory.ErrDenied) {
		t.Fatalf("a member cannot confirm a shared memory: %v", err)
	}
	if _, err := e.mem.Confirm(ctx, memActor(e.b.asOwner()), prop.MemoryID, ctxNow); !errors.Is(err, memory.ErrNotFound) {
		t.Fatalf("another business cannot even see it: %v", err)
	}
	if _, err := e.mem.Confirm(ctx, memActor(e.a.asOwner()), prop.MemoryID, ctxNow); err != nil {
		t.Fatal(err)
	}
	if !has(recall(e.a.asMember()), prop.MemoryID) {
		t.Fatal("a confirmed memory is recalled")
	}

	// A person can forget it, and it is gone for everyone.
	if _, err := e.mem.Forget(ctx, memActor(e.a.asOwner()), prop.MemoryID); err != nil {
		t.Fatal(err)
	}
	if has(recall(e.a.asOwner()), prop.MemoryID) {
		t.Fatal("a forgotten memory must not be recalled")
	}

	// Bad input and a margin goal that is not a percentage.
	for _, in := range []string{`{"kind":"secret","content":"x"}`, `{"kind":"objective","content":"x","target_margin_percent":120}`,
		`{"kind":"policy","content":"x","target_margin_percent":40}`, `{"kind":"policy","content":"x","extra":1}`} {
		if _, err := e.call(t, ToolProposeMemory, e.a.asMember(), in); err == nil {
			t.Fatalf("%s should be refused", in)
		}
	}
	// A proposed margin goal is not a goal until confirmed.
	out, err = e.call(t, ToolProposeMemory, e.a.asMember(), `{"kind":"objective","content":"Aim for 45%","target_margin_percent":45}`)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok, err := e.mem.Objective(ctx, memActor(e.a.asOwner()), memory.MetricTargetMarginBps, ctxNow); err != nil || ok {
		t.Fatalf("a proposed goal must not count: ok=%v err=%v", ok, err)
	}
	_ = out
}

func mustJSON(v any) string { b, _ := json.Marshal(v); return string(b) }
