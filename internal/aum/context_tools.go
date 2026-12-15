package aum

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"time"

	"aumkeeper/internal/aum/advice"
	"aumkeeper/internal/aum/memory"
	"aumkeeper/internal/domain"
)

// Tool names for Aum's business context (#642, #652). They are listed in
// assistant.Tools so the action coverage manifest can name them.
const (
	ToolRecallContext          = "recall_business_context"
	ToolProfitRecommendations  = "profit_recommendations"
	ToolProposeMemory          = "propose_memory"
	ToolOutcomeReport          = "outcome_report"
	ToolWatchDecisionOutcome   = "watch_decision_outcome"
	ToolMeasureDecisionOutcome = "measure_decision_outcome"
)

// ContextTools are the tools that let Aum use what a business has told it
// and what its records show.
//
// What they can and cannot do:
//
//   - Aum reads memory the actor may see: shared business memory and the
//     actor's own private memory, never another person's, never another
//     business's, and never a memory a person has not confirmed.
//   - Aum can only propose a memory. It is stored as 'proposed' and used
//     by nothing until a person confirms it. Correcting and forgetting are
//     a person's own actions (the memory routes), not tools.
//   - Recommendations are computed from the business's records by fixed
//     rules (package advice). A model writes no figure.
//   - The outcome ledger takes no figure from anyone: the server measures
//     it from orders. The two ledger tools are draft-tier because they
//     write Aum's own analysis, never a business record.
type ContextTools struct {
	Memory *memory.Store
	Advice *advice.PG
	// Now and Loc give the business's current date; they default to the
	// clock and UTC.
	Now func() time.Time
	Loc *time.Location
}

func (c ContextTools) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

func (c ContextTools) today() time.Time {
	loc := c.Loc
	if loc == nil {
		loc = time.UTC
	}
	n := c.now().In(loc)
	return time.Date(n.Year(), n.Month(), n.Day(), 0, 0, 0, 0, time.UTC)
}

func memActor(a Actor) memory.Actor {
	return memory.Actor{WorkspaceID: a.WorkspaceID, UserID: a.UserID}
}

// contextFailure turns a store error into something the person can act on.
func contextFailure(err error) error {
	switch {
	case errors.Is(err, memory.ErrDenied), errors.Is(err, advice.ErrDenied):
		return &Failure{Message: "You do not have access to that."}
	case errors.Is(err, memory.ErrNotFound), errors.Is(err, advice.ErrNotFound):
		return &Failure{Message: "That was not found."}
	case errors.Is(err, memory.ErrFull):
		return &Failure{Message: "Business memory is full. Forget some saved memories first."}
	case errors.Is(err, memory.ErrInvalid), errors.Is(err, advice.ErrInvalid):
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

// managers matches the dashboard: costs, margins and profit are for owners
// and admins.
func managers(_ context.Context, a Actor) error {
	if a.Role == domain.RoleOwner || a.Role == domain.RoleAdmin {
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
	// MeasuredOutcomes are results the server measured from records, for
	// owners and admins only. They are not memories and nobody typed them.
	MeasuredOutcomes []advice.Watch `json:"measured_outcomes,omitempty"`
	Note             string         `json:"note"`
}

// ProfitRecommendationsInput is profit_recommendations' input.
type ProfitRecommendationsInput struct {
	Days int `json:"days"`
}

// ProposeMemoryInput is propose_memory's input.
type ProposeMemoryInput struct {
	Kind      string `json:"kind"`
	Content   string `json:"content"`
	Private   bool   `json:"private"`
	Basis     string `json:"basis"`
	SourceRef string `json:"source_ref"`
	// TargetMarginPercent turns an objective into a gross-margin goal Aum
	// can compare records with, such as 40 for 40%.
	TargetMarginPercent float64 `json:"target_margin_percent"`
}

// ProposeMemoryOutput is what propose_memory returns.
type ProposeMemoryOutput struct {
	MemoryID int64  `json:"memory_id"`
	Status   string `json:"status"`
	Message  string `json:"message"`
}

// WatchInput is watch_decision_outcome's input.
type WatchInput struct {
	MemoryID     int64  `json:"memory_id"`
	ProductID    int64  `json:"product_id"`
	DecisionDate string `json:"decision_date"`
	WindowDays   int    `json:"window_days"`
}

// MeasureInput is measure_decision_outcome's input.
type MeasureInput struct {
	OutcomeID int64 `json:"outcome_id"`
}

// WatchOutput is what the ledger tools return.
type WatchOutput struct {
	Watch   advice.Watch `json:"watch"`
	Message string       `json:"message"`
}

// OutcomeReportOutput is outcome_report's output.
type OutcomeReportOutput struct {
	Watches []advice.Watch `json:"watches"`
	Note    string         `json:"note"`
}

func watchMessage(w advice.Watch) string {
	switch w.Outcome.Status {
	case advice.OutcomeMeasured:
		return "Measured from the business's own orders. It is an estimate and does not prove the decision caused the change."
	case advice.OutcomeUnverifiable:
		return "The records cannot support a comparison, so no figure is given: " + w.Outcome.Reason
	}
	return "Not measured yet: " + w.Outcome.Reason
}

// Tools returns the tools, to pass to NewRegistry.
func (c ContextTools) Tools() []Tool {
	return []Tool{
		{
			Name: ToolRecallContext, Tier: TierRead, Rerunnable: true, Authorize: anyMember,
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
					Note: "Saved memory is what the business told Aum. An assumption is not a fact. Measured outcomes come from records."}
				for _, m := range ms {
					scope := "business"
					if m.Private() {
						scope = "private"
					}
					out.Memories = append(out.Memories, RecalledMemory{ID: m.ID, Kind: string(m.Kind), Scope: scope, Text: m.Content,
						Basis: string(m.Basis), RecordedBy: string(m.Source), RecordedOn: m.CreatedAt.UTC().Format("2006-01-02")})
				}
				if a.Role == domain.RoleOwner || a.Role == domain.RoleAdmin {
					ws, err := c.Advice.Watches(ctx, memActor(a))
					if err != nil {
						return nil, contextFailure(err)
					}
					for _, w := range ws {
						if w.Outcome.Status == advice.OutcomeMeasured {
							out.MeasuredOutcomes = append(out.MeasuredOutcomes, w)
						}
					}
				}
				return json.Marshal(out)
			},
		},
		{
			Name: ToolProfitRecommendations, Tier: TierRead, Rerunnable: true, Authorize: managers,
			Run: func(ctx context.Context, a Actor, input json.RawMessage) (json.RawMessage, error) {
				var in ProfitRecommendationsInput
				if err := strict(input, &in); err != nil {
					return nil, err
				}
				res, err := c.Advice.Recommend(ctx, memActor(a), in.Days, c.today(), c.now())
				if err != nil {
					return nil, contextFailure(err)
				}
				return json.Marshal(res)
			},
		},
		{
			Name: ToolProposeMemory, Tier: TierDraft, Rerunnable: true, Authorize: anyMember,
			Run: func(ctx context.Context, a Actor, input json.RawMessage) (json.RawMessage, error) {
				var in ProposeMemoryInput
				if err := strict(input, &in); err != nil {
					return nil, err
				}
				n := memory.New{Kind: memory.Kind(in.Kind), Content: in.Content, Private: in.Private, Source: memory.SourceAum,
					SourceRef: in.SourceRef, Basis: memory.Basis(in.Basis)}
				if in.TargetMarginPercent != 0 {
					bps := int64(math.Round(in.TargetMarginPercent * 100))
					if in.TargetMarginPercent < 0 || in.TargetMarginPercent >= 100 || bps < 1 {
						return nil, &Failure{Message: "A margin goal must be between 0 and 100 percent."}
					}
					n.Metric, n.MetricValue = memory.MetricTargetMarginBps, bps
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
		{
			Name: ToolOutcomeReport, Tier: TierRead, Rerunnable: true, Authorize: managers,
			Run: func(ctx context.Context, a Actor, input json.RawMessage) (json.RawMessage, error) {
				var in struct{}
				if err := strict(input, &in); err != nil {
					return nil, err
				}
				ws, err := c.Advice.Watches(ctx, memActor(a))
				if err != nil {
					return nil, contextFailure(err)
				}
				if ws == nil {
					ws = []advice.Watch{}
				}
				return json.Marshal(OutcomeReportOutput{Watches: ws,
					Note: "Figures are measured from orders and are estimates. A pending or unverifiable row has no figure."})
			},
		},
		{
			Name: ToolWatchDecisionOutcome, Tier: TierDraft, Rerunnable: true, Authorize: managers,
			Run: func(ctx context.Context, a Actor, input json.RawMessage) (json.RawMessage, error) {
				var in WatchInput
				if err := strict(input, &in); err != nil {
					return nil, err
				}
				day, err := time.Parse("2006-01-02", in.DecisionDate)
				if err != nil {
					return nil, &Failure{Message: "The decision date must look like 2026-12-01."}
				}
				w, err := c.Advice.NewWatch(ctx, memActor(a), in.MemoryID, in.ProductID, day, in.WindowDays, c.today())
				if err != nil {
					return nil, contextFailure(err)
				}
				return json.Marshal(WatchOutput{Watch: w, Message: watchMessage(w)})
			},
			Verify: func(ctx context.Context, a Actor, output json.RawMessage) error {
				var out WatchOutput
				if err := json.Unmarshal(output, &out); err != nil {
					return err
				}
				ws, err := c.Advice.Watches(ctx, memActor(a))
				if err != nil {
					return err
				}
				for _, w := range ws {
					if w.ID == out.Watch.ID && w.MemoryID == out.Watch.MemoryID && w.ProductID == out.Watch.ProductID {
						return nil
					}
				}
				return fmt.Errorf("outcome watch %d is not in the ledger", out.Watch.ID)
			},
		},
		{
			Name: ToolMeasureDecisionOutcome, Tier: TierDraft, Rerunnable: true, Authorize: managers,
			Run: func(ctx context.Context, a Actor, input json.RawMessage) (json.RawMessage, error) {
				var in MeasureInput
				if err := strict(input, &in); err != nil {
					return nil, err
				}
				w, err := c.Advice.Measure(ctx, memActor(a), in.OutcomeID, c.today(), c.now())
				if err != nil {
					return nil, contextFailure(err)
				}
				return json.Marshal(WatchOutput{Watch: w, Message: watchMessage(w)})
			},
			Verify: func(ctx context.Context, a Actor, output json.RawMessage) error {
				var out WatchOutput
				if err := json.Unmarshal(output, &out); err != nil {
					return err
				}
				ws, err := c.Advice.Watches(ctx, memActor(a))
				if err != nil {
					return err
				}
				for _, w := range ws {
					if w.ID != out.Watch.ID {
						continue
					}
					// A pending answer must match a pending row; a final one
					// must match the stored figures exactly.
					if w.Outcome.Status != out.Watch.Outcome.Status {
						return fmt.Errorf("outcome %d is %s, not %s", w.ID, w.Outcome.Status, out.Watch.Outcome.Status)
					}
					if !sameFigure(w.Outcome.ChangeCents, out.Watch.Outcome.ChangeCents) {
						return fmt.Errorf("outcome %d change differs from the ledger", w.ID)
					}
					return nil
				}
				return fmt.Errorf("outcome %d is not in the ledger", out.Watch.ID)
			},
		},
	}
}

func sameFigure(a, b *int64) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}
