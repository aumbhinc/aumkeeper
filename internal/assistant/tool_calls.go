package assistant

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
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

// InvoiceCall is supplier_invoice's typed input as the executor stores it:
// the lines of an invoice. A cost is whole cents, because a tool input
// carries no floats (#909); Route rounds a cost to cents in any case.
type InvoiceCall struct {
	Supplier string            `json:"supplier"`
	Lines    []InvoiceCallLine `json:"lines" aum:"max=200"`
	// Currency is the one the invoice shows; "" when it shows none.
	Currency string `json:"currency,omitempty"`
}

// InvoiceCallLine is one line of an InvoiceCall: Quantity of the counted
// item at UnitCostCents each; UnitsPerCase is 0 for single units.
type InvoiceCallLine struct {
	Description   string `json:"description"`
	Quantity      int    `json:"quantity"`
	UnitCostCents int64  `json:"unit_cost_cents"`
	UnitsPerCase  int    `json:"units_per_case"`
}

// invoiceCostCents is a unit cost the model read, in whole cents. A cost
// Route would question (negative, not a number, over the limit) stays out
// of range, so RunTool asks the same question.
func invoiceCostCents(cost float64) int64 {
	switch {
	case math.IsNaN(cost) || cost < 0:
		return -1
	case cost > maxUnitCost:
		return int64(maxUnitCost)*100 + 1
	}
	return int64(math.Round(cost * 100))
}

func proposeInvoice(a answer) Result {
	if len(a.Invoice.Lines) > maxInvoiceLines {
		return Result{Kind: KindError, Message: fmt.Sprintf("An invoice can have at most %d lines here.", maxInvoiceLines)}
	}
	// Text is trimmed to the lengths Route keeps, so a long description is
	// shortened as before and not refused by the input check.
	call := InvoiceCall{Supplier: cleanText(a.Invoice.Supplier, 100), Currency: cleanText(a.Currency, 10), Lines: make([]InvoiceCallLine, 0, len(a.Invoice.Lines))}
	for _, l := range a.Invoice.Lines {
		call.Lines = append(call.Lines, InvoiceCallLine{
			Description: cleanText(l.Description, maxTextRunes), Quantity: l.Quantity,
			UnitCostCents: invoiceCostCents(l.UnitCost), UnitsPerCase: l.UnitsPerCase,
		})
	}
	raw, err := json.Marshal(call)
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
		var call InvoiceCall
		if err := strictJSON(input, &call); err != nil {
			return Result{}, err
		}
		var a answer
		a.Invoice.Supplier, a.Currency = call.Supplier, call.Currency
		for _, l := range call.Lines {
			a.Invoice.Lines = append(a.Invoice.Lines, answerInvoiceLine{
				Description: l.Description, Quantity: l.Quantity,
				UnitCost: float64(l.UnitCostCents) / 100, UnitsPerCase: l.UnitsPerCase,
			})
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
// prices and barcodes well formed, a currency only with a price, and a
// question (with the currency it is about) only without one. The product_photo tool uses it to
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
	if code := fields[photoCurrency]; code != "" && clean["price"] != "" {
		clean[photoCurrency] = code
	}
	if q := fields[photoQuestion]; q != "" && clean["price"] == "" {
		clean[photoQuestion] = q
		if shown := fields[photoShown]; shown != "" {
			clean[photoShown] = shown
		}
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
