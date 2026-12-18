package handlers

import (
	"aumkeeper/internal/domain"
	"aumkeeper/internal/services"
	"context"
	"encoding/json"
	"net/http"
	"time"
)

// canDraftPhoto reports whether the signed-in person may draft product
// details from a photo: an owner, admin or member of the workspace, the
// same people who may add products (#962). Store PIN sign-ins and
// accounts without a member role (support access, specialists) may not.
func canDraftPhoto(r *http.Request) bool {
	acct, ok := AccountFrom(r.Context())
	if !ok || acct.Workspace == nil || acct.IsStore() {
		return false
	}
	switch acct.Role {
	case domain.RoleOwner, domain.RoleAdmin, domain.RoleMember:
		return true
	}
	return false
}

func ProductPhotoHandler(draft func(context.Context, domain.ProductImage) (map[string]string, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if !canDraftPhoto(r) {
			http.Error(w, "Forbidden", http.StatusForbidden)
			return
		}
		data, reason := readUploadedImage(w, r)
		if reason == "image-large" {
			http.Error(w, "Photo too large", http.StatusRequestEntityTooLarge)
			return
		}
		img, err := services.CheckProductImage(data)
		if err != nil {
			http.Error(w, "Invalid photo", http.StatusBadRequest)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 35*time.Second)
		defer cancel()
		fields, err := draft(ctx, img)
		if err != nil {
			if status, msg := photoExecProblem(err); status != 0 {
				http.Error(w, msg, status)
				return
			}
			http.Error(w, "Could not draft product details", http.StatusBadGateway)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(fields)
	}
}
