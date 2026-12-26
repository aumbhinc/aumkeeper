package aum

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"

	"aumkeeper/internal/assistant"
	"aumkeeper/internal/domain"
)

// Tool names of the command bar and photo tools, as in the action coverage
// manifest (#694). They run through the executor (#961), so each run has a
// database membership check, an idempotency key and a stored record.
const (
	ToolSupplierInvoice = "supplier_invoice"
	ToolGrossProfit     = "gross_profit"
	ToolProductPhoto    = "product_photo"
)

// MsgInvoiceUnreadable is the stored failure for a photo with no lines we
// could trust. Handlers turn it into "retake the photo".
const MsgInvoiceUnreadable = "No invoice lines could be read from that photo."

// CommandRunner runs the supplier_invoice and gross_profit tools on typed
// input. *assistant.Router is one.
type CommandRunner interface {
	RunTool(ctx context.Context, actor assistant.Actor, name string, input json.RawMessage) (assistant.Result, error)
}

// PhotoReader reads a photo with the model. *assistant.Claude is one.
type PhotoReader interface {
	InvoicePhoto(ctx context.Context, b assistant.Business, img domain.ProductImage) (assistant.InvoicePhotoDraft, error)
	ProductPhoto(ctx context.Context, b assistant.Business, img domain.ProductImage) (map[string]string, error)
}

// PhotoInput is the input recorded for a photo request: a hash and the
// type, never the picture. The executor stores its input and hashes it for
// the idempotency check, and a picture can be 5 MB against MaxInput's 64
// KB. The bytes travel in the context (WithImage) and are checked against
// the hash, so the same key with another photo is a different request and
// is refused, and a replay never needs the photo again.
type PhotoInput struct {
	ImageSHA256 string `json:"image_sha256"`
	ImageType   string `json:"image_type"`
}

// SupplierInvoiceInput is supplier_invoice's input: an invoice's typed
// lines (assistant.InvoiceCall, costs in whole cents), or the hash and type
// of a photo of one (PhotoInput).
type SupplierInvoiceInput struct {
	Supplier    string                      `json:"supplier"`
	Lines       []assistant.InvoiceCallLine `json:"lines" aum:"max=200"`
	ImageSHA256 string                      `json:"image_sha256"`
	ImageType   string                      `json:"image_type"`
	// Currency is the one a typed invoice shows, or "" for the business's.
	Currency string `json:"currency"`
}

// GrossProfitInput is gross_profit's input: a period the assistant knows,
// such as "today" or "this_month".
type GrossProfitInput struct {
	Period string `json:"period"`
}

// ImageInput is the executor input for img.
func ImageInput(img domain.ProductImage) json.RawMessage {
	sum := sha256.Sum256(img.Data)
	raw, _ := json.Marshal(PhotoInput{ImageSHA256: hex.EncodeToString(sum[:]), ImageType: img.ContentType})
	return raw
}

type imageKey struct{}

// WithImage carries a request's photo to the tool that reads it.
func WithImage(ctx context.Context, img domain.ProductImage) context.Context {
	return context.WithValue(ctx, imageKey{}, img)
}

// CommandToolOutput is what supplier_invoice and gross_profit return:
// Result for a typed request, Photo for an invoice photo. A photo of an
// invoice in another currency gives a Result with the question instead.
type CommandToolOutput struct {
	Result *assistant.Result            `json:"result,omitempty"`
	Photo  *assistant.InvoicePhotoDraft `json:"photo,omitempty"`
}

// AssistantTools returns supplier_invoice and gross_profit (read) and
// product_photo (draft) over the command router and the photo model.
//
// None reaches specialists, so none can be delegated yet. supplier_invoice
// and gross_profit show costs, so they are for owners and admins as in the
// router; product_photo is for members too. Each takes the workspace from
// the actor the executor rechecked, never from input.
func AssistantTools(cmds CommandRunner, photos PhotoReader) []Tool {
	costs := func(_ context.Context, a Actor) error {
		if a.Role == domain.RoleOwner || a.Role == domain.RoleAdmin {
			return nil
		}
		return ErrDenied
	}
	members := func(_ context.Context, a Actor) error {
		if a.Role == domain.RoleOwner || a.Role == domain.RoleAdmin || a.Role == domain.RoleMember {
			return nil
		}
		return ErrDenied
	}
	command := func(name string) func(context.Context, Actor, json.RawMessage) (json.RawMessage, error) {
		return func(ctx context.Context, a Actor, input json.RawMessage) (json.RawMessage, error) {
			res, err := cmds.RunTool(ctx, a, name, input)
			if err != nil {
				return nil, commandFailure(err)
			}
			return commandOutput(CommandToolOutput{Result: &res})
		}
	}
	return []Tool{
		{
			Name: ToolSupplierInvoice, Tier: TierRead, Rerunnable: true, Authorize: costs,
			Input: SupplierInvoiceInput{},
			Run: func(ctx context.Context, a Actor, input json.RawMessage) (json.RawMessage, error) {
				var in SupplierInvoiceInput
				if err := json.Unmarshal(input, &in); err != nil {
					return nil, commandFailure(assistant.ErrToolInput)
				}
				if in.ImageSHA256 == "" {
					typed, err := json.Marshal(assistant.InvoiceCall{Supplier: in.Supplier, Lines: in.Lines, Currency: in.Currency})
					if err != nil {
						return nil, err
					}
					return command(ToolSupplierInvoice)(ctx, a, typed)
				}
				img, err := photoFrom(ctx, a, input)
				if err != nil {
					return nil, err
				}
				draft, err := photos.InvoicePhoto(ctx, a.Business, img)
				if errors.Is(err, assistant.ErrUnreadable) {
					return nil, &Failure{Message: MsgInvoiceUnreadable}
				}
				var ask *assistant.CurrencyQuestion
				if errors.As(err, &ask) {
					return commandOutput(CommandToolOutput{Result: &assistant.Result{Kind: assistant.KindClarify, Message: ask.Message}})
				}
				if err != nil {
					return nil, err
				}
				return commandOutput(CommandToolOutput{Photo: &draft})
			},
		},
		{
			Name: ToolGrossProfit, Tier: TierRead, Rerunnable: true, Authorize: costs,
			Input: GrossProfitInput{},
			Run:   command(ToolGrossProfit),
		},
		{
			Name: ToolProductPhoto, Tier: TierDraft, Rerunnable: true, Authorize: members,
			Input: PhotoInput{},
			Run: func(ctx context.Context, a Actor, input json.RawMessage) (json.RawMessage, error) {
				img, err := photoFrom(ctx, a, input)
				if err != nil {
					return nil, err
				}
				fields, err := photos.ProductPhoto(ctx, a.Business, img)
				if err != nil {
					return nil, err
				}
				if fields == nil {
					fields = map[string]string{}
				}
				return json.Marshal(fields)
			},
			// A draft holds nothing to look up; verifying is checking that
			// what is reported is a product record the form could take.
			Verify: func(_ context.Context, _ Actor, output json.RawMessage) error {
				var fields map[string]string
				if err := json.Unmarshal(output, &fields); err != nil || fields == nil {
					return errors.New("product draft is not an object of text fields")
				}
				return assistant.CheckPhotoFields(fields)
			},
		},
	}
}

// photoFrom takes the request's photo from the context and checks it is
// the one the input names. The photo is placed in the actor's workspace.
func photoFrom(ctx context.Context, a Actor, input json.RawMessage) (domain.ProductImage, error) {
	var in PhotoInput
	if err := strict(input, &in); err != nil {
		return domain.ProductImage{}, err
	}
	img, ok := ctx.Value(imageKey{}).(domain.ProductImage)
	if !ok || len(img.Data) == 0 {
		return domain.ProductImage{}, &Failure{Message: "Send the photo to the photo endpoint."}
	}
	sum := sha256.Sum256(img.Data)
	if in.ImageSHA256 != hex.EncodeToString(sum[:]) || in.ImageType != img.ContentType {
		return domain.ProductImage{}, &Failure{Message: "That photo is not the one this request names."}
	}
	img.WorkspaceID = a.WorkspaceID
	return img, nil
}

func commandFailure(err error) error {
	if errors.Is(err, assistant.ErrToolInput) {
		return &Failure{Message: "That request was not in the expected form."}
	}
	return err
}

// commandOutput stores a router answer. An error or a refusal is a
// failure, not a result to replay: a retry under the same key must be able
// to run again.
func commandOutput(out CommandToolOutput) (json.RawMessage, error) {
	if r := out.Result; r != nil && (r.Kind == assistant.KindError || r.Kind == assistant.KindDenied) {
		return nil, &Failure{Message: r.Message, Retryable: r.Retry}
	}
	return json.Marshal(out)
}
