package handlers

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"

	"aumkeeper/internal/assistant"
	"aumkeeper/internal/aum"
	"aumkeeper/internal/domain"
)

// The command, invoice photo and product photo routes run their tools
// through the durable executor (#961): the member is rechecked in the
// database, the run is stored under an idempotency key, and a retry with
// the same key returns the stored answer instead of asking the model again.

type idemKey struct{}

// idempotencyKey is the client's Idempotency-Key, or a fresh one: each
// typed command or photo is its own request.
func idempotencyKey(r *http.Request) (string, error) {
	if k := r.Header.Get("Idempotency-Key"); k != "" {
		return k, nil
	}
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return "cmd-" + hex.EncodeToString(b[:]), nil
}

// WithIdempotencyKey makes the request's key available to ExecInvoicePhoto
// and ExecProductPhoto.
func WithIdempotencyKey(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key, err := idempotencyKey(r)
		if err != nil {
			http.Error(w, "Try again", http.StatusServiceUnavailable)
			return
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), idemKey{}, key)))
	})
}

// ExecInvoicePhoto reads an invoice photo through supplier_invoice. Use it
// as InvoicePhotoHandler's reader, behind WithIdempotencyKey.
func ExecInvoicePhoto(exec *aum.Executor) func(context.Context, domain.ProductImage) (assistant.InvoicePhotoDraft, error) {
	return func(ctx context.Context, img domain.ProductImage) (assistant.InvoicePhotoDraft, error) {
		res, err := runPhotoTool(ctx, exec, aum.ToolSupplierInvoice, img)
		if err != nil {
			return assistant.InvoicePhotoDraft{}, err
		}
		var out aum.CommandToolOutput
		err = unmarshalOutput(res, &out)
		if err == nil && out.Result != nil && out.Result.Kind == assistant.KindClarify {
			return assistant.InvoicePhotoDraft{}, &assistant.CurrencyQuestion{Message: out.Result.Message}
		}
		if err != nil || out.Photo == nil {
			return assistant.InvoicePhotoDraft{}, errors.New("invoice photo: stored result has no draft")
		}
		return *out.Photo, nil
	}
}

// ExecProductPhoto drafts product fields through product_photo. Use it as
// ProductPhotoHandler's drafter, behind WithIdempotencyKey.
func ExecProductPhoto(exec *aum.Executor) func(context.Context, domain.ProductImage) (map[string]string, error) {
	return func(ctx context.Context, img domain.ProductImage) (map[string]string, error) {
		res, err := runPhotoTool(ctx, exec, aum.ToolProductPhoto, img)
		if err != nil {
			return nil, err
		}
		var fields map[string]string
		if err := unmarshalOutput(res, &fields); err != nil || fields == nil {
			return nil, errors.New("product photo: stored result has no fields")
		}
		return fields, nil
	}
}

// runPhotoTool runs tool on img for the signed-in actor. The workspace and
// user come from the session, never from the upload.
func runPhotoTool(ctx context.Context, exec *aum.Executor, tool string, img domain.ProductImage) (aum.Result, error) {
	acct, ok := AccountFrom(ctx)
	if !ok || acct.Workspace == nil || acct.User.ID == 0 {
		return aum.Result{}, aum.ErrDenied
	}
	key, _ := ctx.Value(idemKey{}).(string)
	actor := assistant.Actor{WorkspaceID: acct.Workspace.ID, UserID: acct.User.ID, Role: acct.Role, Business: businessOf(acct)}
	res, err := exec.Execute(aum.WithImage(ctx, img), actor, tool, key, aum.ImageInput(img))
	if err != nil {
		return aum.Result{}, err
	}
	if res.Status != aum.StatusSucceeded || !res.Verified {
		if res.Error == aum.MsgInvoiceUnreadable {
			return aum.Result{}, assistant.ErrUnreadable
		}
		return aum.Result{}, errors.New("photo tool " + tool + " did not finish: " + res.Error)
	}
	return res, nil
}

func unmarshalOutput(res aum.Result, v any) error {
	return json.Unmarshal(res.Output, v)
}

// photoExecProblem says how a photo route answers an executor error that
// is the caller's to fix. status is 0 for any other error.
func photoExecProblem(err error) (status int, msg string) {
	switch {
	case errors.Is(err, aum.ErrKeyReused), errors.Is(err, aum.ErrBadKey):
		// The message must not say whose request holds the key.
		return http.StatusBadRequest, "That request code can't be used. Send the photo again without it."
	case errors.Is(err, aum.ErrDenied):
		return http.StatusForbidden, "Your account cannot do that here."
	}
	return 0, ""
}

func photoExecStatus(err error) int {
	status, _ := photoExecProblem(err)
	return status
}
