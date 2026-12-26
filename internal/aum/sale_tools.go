package aum

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"aumkeeper/internal/assistant"
	"aumkeeper/internal/currency"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/services"
)

// SaleDrafter is the part of services.SaleDrafts the sale tools use. It
// has no Confirm, Cancel or Edit: confirming a sale is a person's approval
// (#567) and stays on the review page.
type SaleDrafter interface {
	Clean(ctx context.Context, ws int, d assistant.SaleDraft) (assistant.SaleDraft, error)
	Save(ctx context.Context, ws int, by domain.User, d assistant.SaleDraft) (services.SalePreview, error)
	Preview(ctx context.Context, ws, id int) (services.SalePreview, error)
	PreviewOwn(ctx context.Context, ws, id, author int) (services.SalePreview, error)
}

// Tool names, as in the action coverage manifest (#694).
const (
	ToolRecordSale      = "record_sale"
	ToolSaleDraftStatus = "sale_draft_status"
)

// maxSaleToolLines matches the router's limit on a sale's lines.
const maxSaleToolLines = 50

// RecordSaleInput is record_sale's input: catalog product IDs, not names.
type RecordSaleInput struct {
	Lines    []RecordSaleLine `json:"lines" aum:"required,max=50"`
	Payment  string           `json:"payment"`
	Customer string           `json:"customer"`
}

// RecordSaleLine is one line of record_sale's input.
type RecordSaleLine struct {
	ProductID int `json:"product_id" aum:"required"`
	Quantity  int `json:"quantity" aum:"required"`
}

// SaleDraftOutput is what both sale tools return: the draft as the review
// page shows it, and a plain statement that nothing is recorded yet.
type SaleDraftOutput struct {
	Draft         services.SalePreview `json:"draft"`
	NeedsApproval bool                 `json:"needs_approval"`
	Message       string               `json:"message"`
}

// SaleDraftStatusInput is sale_draft_status's input.
type SaleDraftStatusInput struct {
	DraftID int `json:"draft_id" aum:"required"`
}

// SaleTools returns record_sale and sale_draft_status over drafts.
//
// record_sale prepares a counter sale as a draft (services.SaleDrafts):
// the products are checked against the actor's own catalog, the server
// prices it, and nothing is sold, charged or taken from stock until a
// person confirms it on the review page. A run cut short may be run again:
// the worst case is an extra pending draft, which is not a business record.
func SaleTools(d SaleDrafter) []Tool {
	sells := func(_ context.Context, a Actor) error {
		if a.Role == domain.RoleOwner || a.Role == domain.RoleAdmin || a.Role == domain.RoleMember {
			return nil
		}
		return ErrDenied
	}
	return []Tool{
		{
			Name: ToolRecordSale, Tier: TierDraft, Rerunnable: true, Specialists: true, Authorize: sells,
			Input: RecordSaleInput{},
			Run: func(ctx context.Context, a Actor, input json.RawMessage) (json.RawMessage, error) {
				var in RecordSaleInput
				if err := strict(input, &in); err != nil {
					return nil, err
				}
				if len(in.Lines) == 0 || len(in.Lines) > maxSaleToolLines {
					return nil, &Failure{Message: fmt.Sprintf("A sale needs 1 to %d lines.", maxSaleToolLines)}
				}
				draft := assistant.SaleDraft{Payment: in.Payment, Customer: in.Customer}
				for _, l := range in.Lines {
					if l.ProductID <= 0 || l.Quantity <= 0 {
						return nil, &Failure{Message: "Each line needs a product and a quantity of at least 1."}
					}
					draft.Lines = append(draft.Lines, assistant.SaleLine{ProductID: l.ProductID, Quantity: l.Quantity})
				}
				clean, err := d.Clean(ctx, a.WorkspaceID, draft)
				if err != nil {
					return nil, draftFailure(err)
				}
				pv, err := d.Save(ctx, a.WorkspaceID, domain.User{ID: a.UserID}, clean)
				if err != nil {
					return nil, draftFailure(err)
				}
				return draftOutput(pv)
			},
			Verify: func(ctx context.Context, a Actor, output json.RawMessage) error {
				var out SaleDraftOutput
				if err := json.Unmarshal(output, &out); err != nil {
					return err
				}
				pv, err := d.Preview(ctx, a.WorkspaceID, out.Draft.ID)
				if err != nil {
					return err
				}
				if pv.Status != "pending" || len(pv.Lines) != len(out.Draft.Lines) {
					return fmt.Errorf("draft %d is %s with %d lines", pv.ID, pv.Status, len(pv.Lines))
				}
				// Read back from the drafts service, not taken from Run.
				NoteEvidence(ctx, Evidence{
					Check:    "Saved sale draft read back",
					Observed: draftObserved(pv) + ", as prepared; nothing is recorded until a person confirms it",
					Sources:  []string{Source("sale_draft", int64(pv.ID))},
				})
				return nil
			},
		},
		{
			Name: ToolSaleDraftStatus, Tier: TierRead, Rerunnable: true, Specialists: true, Authorize: sells,
			Input: SaleDraftStatusInput{},
			Run: func(ctx context.Context, a Actor, input json.RawMessage) (json.RawMessage, error) {
				var in SaleDraftStatusInput
				if err := strict(input, &in); err != nil {
					return nil, err
				}
				if in.DraftID <= 0 {
					return nil, &Failure{Message: "Which draft? Give its number."}
				}
				// A specialist reads only the drafts they made: the
				// team's drafts, their customers and totals stay inside
				// the business.
				read := d.Preview
				if a.Role == RoleSpecialist {
					read = func(ctx context.Context, ws, id int) (services.SalePreview, error) {
						return d.PreviewOwn(ctx, ws, id, a.UserID)
					}
				}
				pv, err := read(ctx, a.WorkspaceID, in.DraftID)
				if err != nil {
					return nil, draftFailure(err)
				}
				NoteEvidence(ctx, Evidence{
					Check:    "Sale draft status read",
					Observed: draftObserved(pv),
					Sources:  []string{Source("sale_draft", int64(pv.ID))},
				})
				return draftOutput(pv)
			},
		},
	}
}

// draftObserved describes a draft as read: its status, lines and total.
func draftObserved(pv services.SalePreview) string {
	return fmt.Sprintf("draft %d is %s with %d line(s), total %s", pv.ID, pv.Status, len(pv.Lines), currency.For(pv.Currency).Cents(pv.Total))
}

func draftOutput(pv services.SalePreview) (json.RawMessage, error) {
	out := SaleDraftOutput{Draft: pv}
	switch pv.Status {
	case "pending":
		out.NeedsApproval = true
		out.Message = "This sale is a draft. Nothing is recorded until a person checks and confirms it."
	case "posted":
		out.Message = "This sale was confirmed and recorded."
	case "cancelled":
		out.Message = "This draft was cancelled. Nothing was recorded."
	default:
		out.Message = "This draft is being recorded."
	}
	return json.Marshal(out)
}

// draftFailure turns a draft service error the person can act on into a
// Failure; anything else stays an internal error.
func draftFailure(err error) error {
	var de *services.DraftError
	if errors.As(err, &de) {
		return &Failure{Message: de.Message}
	}
	return err
}

// strict decodes exactly one JSON object with only known fields.
func strict(input json.RawMessage, v any) error {
	dec := json.NewDecoder(bytes.NewReader(input))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil || dec.More() {
		return &Failure{Message: "That request was not in the expected form."}
	}
	return nil
}
