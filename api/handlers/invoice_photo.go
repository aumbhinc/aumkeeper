package handlers

import (
	"context"
	"errors"
	"log"
	"net/http"
	"time"

	"aumkeeper/internal/assistant"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/services"
)

// InvoicePhotoPath reads a photo of a supplier invoice into editable lines
// (#566). It never changes inventory and never stores the photo: the
// picture is held in memory for this request only, and the owner's browser
// keeps showing its own copy beside the lines (docs/assistant.md).
const InvoicePhotoPath = "/assistant/invoice-photo"

// Messages the owner sees.
const (
	msgPhotoForbidden  = "Only owners and admins can enter supplier invoices."
	msgPhotoTooLarge   = "That photo is over 5 MB. Retake it at a lower size, or crop it."
	msgPhotoInvalid    = "That file isn't a photo we can read. Use a JPEG, PNG, GIF or WebP picture."
	msgPhotoUnreadable = "I couldn't read any invoice lines. Retake the photo flat, in good light and in focus, with the whole invoice in the frame."
	msgPhotoFailed     = "Reading the photo didn't work this time. Nothing was changed; try again or retake it."
	msgPhotoRead       = "Check every highlighted field against the photo, correct anything wrong, then use the lines. Nothing has been received yet."
)

// InvoicePhotoReply is the JSON answer. Retake says a new photo is the
// likely fix; Retry says the same photo may work if sent again.
type InvoicePhotoReply struct {
	Message string                       `json:"message"`
	Draft   *assistant.InvoicePhotoDraft `json:"draft,omitempty"`
	Retake  bool                         `json:"retake,omitempty"`
	Retry   bool                         `json:"retry,omitempty"`
	Money   *moneyFormat                 `json:"money,omitempty"` // how to write the draft's amounts
}

// canEnterInvoices: owners and admins of a workspace, signed in as
// themselves (not a store login), as for typed invoices in the router.
func canEnterInvoices(r *http.Request) bool {
	acct, ok := AccountFrom(r.Context())
	return ok && acct.Workspace != nil && !acct.IsStore() &&
		(acct.Role == domain.RoleOwner || acct.Role == domain.RoleAdmin)
}

// InvoicePhotoHandler serves POST InvoicePhotoPath with a multipart
// "image" field.
func InvoicePhotoHandler(read func(context.Context, domain.ProductImage) (assistant.InvoicePhotoDraft, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if !canEnterInvoices(r) {
			writeJSON(w, http.StatusForbidden, InvoicePhotoReply{Message: msgPhotoForbidden})
			return
		}
		acct, _ := AccountFrom(r.Context())
		data, reason := readUploadedImage(w, r)
		switch reason {
		case "":
		case "image-large":
			writeJSON(w, http.StatusRequestEntityTooLarge, InvoicePhotoReply{Message: msgPhotoTooLarge, Retake: true})
			return
		default:
			writeJSON(w, http.StatusBadRequest, InvoicePhotoReply{Message: msgPhotoInvalid, Retake: true})
			return
		}
		img, err := services.CheckProductImage(data)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, InvoicePhotoReply{Message: msgPhotoInvalid, Retake: true})
			return
		}
		img.WorkspaceID = acct.Workspace.ID
		ctx, cancel := context.WithTimeout(r.Context(), 45*time.Second)
		defer cancel()
		draft, err := read(ctx, img)
		var ask *assistant.CurrencyQuestion
		switch {
		case err == nil:
			money := moneyOf(acct)
			writeJSON(w, http.StatusOK, InvoicePhotoReply{Message: msgPhotoRead, Draft: &draft, Money: &money})
		case errors.As(err, &ask):
			// In another currency: ask the owner, draft nothing (#1342).
			writeJSON(w, http.StatusUnprocessableEntity, InvoicePhotoReply{Message: ask.Message})
		case errors.Is(err, assistant.ErrUnreadable):
			writeJSON(w, http.StatusUnprocessableEntity, InvoicePhotoReply{Message: msgPhotoUnreadable, Retake: true})
		case photoExecStatus(err) != 0:
			status, msg := photoExecProblem(err)
			writeJSON(w, status, InvoicePhotoReply{Message: msg})
		default:
			log.Printf("⚠️ invoice photo (workspace %d): %v", acct.Workspace.ID, err)
			writeJSON(w, http.StatusBadGateway, InvoicePhotoReply{Message: msgPhotoFailed, Retry: true, Retake: true})
		}
	}
}
