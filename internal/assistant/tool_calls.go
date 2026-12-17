package assistant

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"unicode/utf8"

	"aumkeeper/internal/config"
)

// ToolCall is a request for the supplier_invoice or gross_profit tool,
// built from the model's checked answer. The executor (internal/aum) runs
// it, so every run has a membership recheck, an idempotency key and a
// stored record (#961).
type ToolCall struct {
	Name  string
	Input json.RawMessage
}

// ErrToolInput means a tool's input was not in the expected form.
var ErrToolInput = errors.New("assistant: tool input was not in the expected form")

// RouteProposal is Route, except that a supplier invoice or a gross profit
// question comes back as Result.Call to run through the executor, not as an
// answer. Everything else, including every permission check made before
// the answer is built, is the same.
func (rt *Router) RouteProposal(ctx context.Context, actor Actor, cmd Command) Result {
	c := *rt
	c.propose = true
	return c.Route(ctx, actor, cmd)
}

func proposeInvoice(a answer) Result {
	raw, err := json.Marshal(a.Invoice)
	if err != nil {
		return Result{Kind: KindError, Message: msgGarbled, Retry: true}
	}
	return Result{Call: &ToolCall{Name: string(IntentSupplierInvoice), Input: raw}}
}

func proposeProfit(period string) Result {
	raw, err := json.Marshal(struct {
		Period string `json:"period"`
	}{period})
	if err != nil {
		return Result{Kind: KindError, Message: msgGarbled, Retry: true}
	}
	return Result{Call: &ToolCall{Name: string(IntentGrossProfit), Input: raw}}
}

// RunTool runs supplier_invoice (typed lines) or gross_profit (a period)
// for actor, in actor's workspace only. It is what the executor calls; the
// actor's role comes from the database there. Input is checked strictly,
// and invoice lines get the same checks as a model answer in Route.
func (rt *Router) RunTool(ctx context.Context, actor Actor, name string, input json.RawMessage) (Result, error) {
	switch name {
	case string(IntentSupplierInvoice):
		var a answer
		if err := strictJSON(input, &a.Invoice); err != nil {
			return Result{}, err
		}
		return rt.invoice(ctx, actor, a), nil
	case string(IntentGrossProfit):
		if !actor.seesCost() {
			return Result{Kind: KindDenied, Message: msgDeniedCost}, nil
		}
		var in struct {
			Period string `json:"period"`
		}
		if err := strictJSON(input, &in); err != nil {
			return Result{}, err
		}
		res := profitQuery(in.Period, rt.now(), config.BusinessLocation(ctx, rt.Location))
		if res.Kind != KindProfitQuery {
			return res, nil
		}
		if rt.Profits == nil {
			return Result{}, errors.New("assistant: no profit reader")
		}
		return rt.answerProfit(ctx, actor, res.Profit), nil
	}
	return Result{}, errors.New("assistant: unknown command tool")
}

func strictJSON(input json.RawMessage, v any) error {
	dec := json.NewDecoder(bytes.NewReader(input))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil || dec.More() {
		return ErrToolInput
	}
	return nil
}

// CheckPhotoFields reports whether fields is what ProductPhoto could have
// returned: only known keys, each already trimmed and within its limit,
// prices and barcodes well formed. The product_photo tool uses it to
// verify a draft.
func CheckPhotoFields(fields map[string]string) error {
	raw, err := json.Marshal(fields)
	if err != nil {
		return err
	}
	clean, err := photoFields(string(raw))
	if err != nil {
		return err
	}
	if len(clean) != len(fields) {
		return errors.New("assistant: product draft has fields that are unknown or not valid")
	}
	for k, v := range fields {
		if clean[k] != v || utf8.RuneCountInString(v) == 0 {
			return errors.New("assistant: product draft field " + k + " is not valid")
		}
	}
	return nil
}
