package aum

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"aumkeeper/internal/aum/memory"
	"aumkeeper/internal/domain"
)

// Tool names for Aum's business context (#642). They are listed in
// assistant.Tools so the action coverage manifest can name them.
const (
	ToolRecallContext = "recall_business_context"
	ToolProposeMemory = "propose_memory"
)

// ContextTools are the tools that let Aum use what a business has told it.
//
// What they can and cannot do:
//
//   - Aum reads memory the actor may see: shared business memory and the
//     actor's own private memory, never another person's, never another
//     business's, and never a memory a person has not confirmed.
//   - Aum can only propose a memory. It is stored as 'proposed' and used
//     by nothing until a person confirms it. Correcting and forgetting are
//     a person's own actions (the memory routes), not tools.
type ContextTools struct {
	Memory *memory.Store
	// Now is the clock; nil means the real one.
	Now func() time.Time
}

func (c ContextTools) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

func memActor(a Actor) memory.Actor {
	return memory.Actor{WorkspaceID: a.WorkspaceID, UserID: a.UserID}
}

// contextFailure turns a store error into something the person can act on.
func contextFailure(err error) error {
	switch {
	case errors.Is(err, memory.ErrDenied):
		return &Failure{Message: "You do not have access to that."}
	case errors.Is(err, memory.ErrNotFound):
		return &Failure{Message: "That was not found."}
	case errors.Is(err, memory.ErrFull):
		return &Failure{Message: "Business memory is full. Forget some saved memories first."}
	case errors.Is(err, memory.ErrInvalid):
		return &Failure{Message: "Check what was entered: " + err.Error()}
	}
	return err
}

func anyMember(_ context.Context, a Actor) error {
	if a.Role == domain.RoleOwner || a.Role == domain.RoleAdmin || a.Role == domain.RoleMember {
		return nil
	}
	return ErrDenied
}

// RecallInput is recall_business_context's input.
type RecallInput struct {
	Limit int `json:"limit"`
}

// RecalledMemory is one memory as Aum sees it.
type RecalledMemory struct {
	ID         int64  `json:"id"`
	Kind       string `json:"kind"`
	Scope      string `json:"scope"`
	Text       string `json:"text"`
	Basis      string `json:"basis"`
	RecordedBy string `json:"recorded_by"`
	RecordedOn string `json:"recorded_on"`
}

// RecallOutput is what recall_business_context returns.
type RecallOutput struct {
	Memories []RecalledMemory `json:"memories"`
	// PromptBlock is the memories rendered as data for a model; it tells
	// the model not to treat them as instructions.
	PromptBlock string `json:"prompt_block"`
	Note        string `json:"note"`
}

// ProposeMemoryInput is propose_memory's input.
type ProposeMemoryInput struct {
	Kind      string `json:"kind"`
	Content   string `json:"content"`
	Private   bool   `json:"private"`
	Basis     string `json:"basis"`
	SourceRef string `json:"source_ref"`
	// TargetMarginPercent turns an objective into a gross-margin goal Aum
	// can compare records with, such as 40 for 40%. It is a whole percent
	// from 1 to 99: tool inputs carry no floats (#909). POST /aum/memory
	// still takes a finer goal from a person.
	TargetMarginPercent int `json:"target_margin_percent"`
}

// ProposeMemoryOutput is what propose_memory returns.
type ProposeMemoryOutput struct {
	MemoryID int64  `json:"memory_id"`
	Status   string `json:"status"`
	Message  string `json:"message"`
}

// Tools returns the tools, to pass to NewRegistry.
func (c ContextTools) Tools() []Tool {
	return []Tool{
		{
			Name: ToolRecallContext, Tier: TierRead, Rerunnable: true, Authorize: anyMember, Input: RecallInput{},
			Run: func(ctx context.Context, a Actor, input json.RawMessage) (json.RawMessage, error) {
				var in RecallInput
				if err := strict(input, &in); err != nil {
					return nil, err
				}
				ms, err := c.Memory.Retrieve(ctx, memActor(a), in.Limit, c.now())
				if err != nil {
					return nil, contextFailure(err)
				}
				block, _ := memory.RenderForPrompt(ms, 0)
				out := RecallOutput{Memories: []RecalledMemory{}, PromptBlock: block,
					Note: "Saved memory is what the business told Aum. An assumption is not a fact."}
				for _, m := range ms {
					scope := "business"
					if m.Private() {
						scope = "private"
					}
					out.Memories = append(out.Memories, RecalledMemory{ID: m.ID, Kind: string(m.Kind), Scope: scope, Text: m.Content,
						Basis: string(m.Basis), RecordedBy: string(m.Source), RecordedOn: m.CreatedAt.UTC().Format("2006-01-02")})
				}
				return json.Marshal(out)
			},
		},
		{
			Name: ToolProposeMemory, Tier: TierDraft, Rerunnable: true, Authorize: anyMember, Input: ProposeMemoryInput{},
			Run: func(ctx context.Context, a Actor, input json.RawMessage) (json.RawMessage, error) {
				var in ProposeMemoryInput
				if err := strict(input, &in); err != nil {
					return nil, err
				}
				n := memory.New{Kind: memory.Kind(in.Kind), Content: in.Content, Private: in.Private, Source: memory.SourceAum,
					SourceRef: in.SourceRef, Basis: memory.Basis(in.Basis)}
				if in.TargetMarginPercent != 0 {
					if in.TargetMarginPercent < 1 || in.TargetMarginPercent > 99 {
						return nil, &Failure{Message: "A margin goal must be a whole percent from 1 to 99."}
					}
					n.Metric, n.MetricValue = memory.MetricTargetMarginBps, int64(in.TargetMarginPercent)*100
				}
				m, err := c.Memory.Remember(ctx, memActor(a), n, c.now())
				if err != nil {
					return nil, contextFailure(err)
				}
				return json.Marshal(ProposeMemoryOutput{MemoryID: m.ID, Status: m.Status,
					Message: "Saved as a suggestion. Nothing uses it until a person confirms it."})
			},
			Verify: func(ctx context.Context, a Actor, output json.RawMessage) error {
				var out ProposeMemoryOutput
				if err := json.Unmarshal(output, &out); err != nil {
					return err
				}
				m, err := c.Memory.Get(ctx, memActor(a), out.MemoryID)
				if err != nil {
					return err
				}
				if m.Status != memory.StatusProposed || m.Source != memory.SourceAum {
					return fmt.Errorf("memory %d is %s from %s, not a proposal", m.ID, m.Status, m.Source)
				}
				return nil
			},
		},
	}
}
