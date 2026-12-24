package assistant

import (
	"context"
	"testing"

	"aumkeeper/internal/repository"
)

// A gross profit question for a named period is answered from the records
// with no model call (#1473). Anything else still goes to the model.
func TestPlainProfitQuestionNeedsNoModel(t *testing.T) {
	m := &fakeModel{answer: ans(t, map[string]any{"intent": "unsupported"})}
	p := &fakeProfits{snap: repository.ProfitSnapshot{RevenueCents: 10000, KnownCostCents: 6500, TotalOrders: 3}}
	r := router(m, twoShops())
	r.Profits = p
	ctx := context.Background()

	for text, period := range map[string]string{
		"What was my gross profit today?":       "today",
		"gross profit yesterday":                "yesterday",
		"What’s our gross profit this week":     "this_week",
		"show me  gross profit for this month.": "this_month",
		"What is the gross profit last month":   "last_month",
	} {
		got := r.Route(ctx, owner, Command{Text: text})
		if got.Kind != KindProfitAnswer || got.Profit.Period != period {
			t.Errorf("%q: %s %q", text, got.Kind, got.Message)
		}
		call := r.RouteProposal(ctx, owner, Command{Text: text}).Call
		if call == nil || call.Name != string(IntentGrossProfit) || string(call.Input) != `{"period":"`+period+`"}` {
			t.Errorf("%q: proposed %+v", text, call)
		}
	}
	if len(m.calls) != 0 {
		t.Fatalf("model asked %d times", len(m.calls))
	}
	// The same permission check as after a model answer: nothing is read.
	reads := len(p.ws)
	if got := r.Route(ctx, member, Command{Text: "gross profit today"}); got.Kind != KindDenied || got.Message != msgDeniedCost || len(p.ws) != reads {
		t.Errorf("member: %s %q", got.Kind, got.Message)
	}

	for _, text := range []string{
		"what was my profit today?", "net profit today", "gross profit", "gross profit today and yesterday",
		"sell 2 coffee then show gross profit today", "gross profit last week", "why was gross profit today so low?",
	} {
		before := len(m.calls)
		r.Route(ctx, owner, Command{Text: text})
		if len(m.calls) != before+1 {
			t.Errorf("%q was not sent to the model", text)
		}
	}
}
