package handlers

import (
	"context"
	"net/http"

	"aumkeeper/internal/domain"
)

type OwnerDecisionStore interface {
	Decide(context.Context, int, int, string, string, string) error
}

func NewOwnerDecisionHandler(store OwnerDecisionStore) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", "POST")
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}
		acct, ok := AccountFrom(r.Context())
		if !ok || acct.Workspace == nil || acct.Role != domain.RoleOwner || acct.User.ID <= 0 {
			http.Error(w, "Owner access required", http.StatusForbidden)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 8192)
		if err := r.ParseForm(); err != nil {
			http.Error(w, "Invalid decision", http.StatusBadRequest)
			return
		}
		status := r.PostForm.Get("status")
		if status != "approved" && status != "rejected" {
			http.Error(w, "Invalid decision", http.StatusBadRequest)
			return
		}
		if err := store.Decide(r.Context(), acct.Workspace.ID, acct.User.ID, r.PathValue("id"), status, r.PostForm.Get("reason")); err != nil {
			http.Error(w, "Decision could not be recorded", http.StatusConflict)
			return
		}
		http.Redirect(w, r, "/dashboard", http.StatusSeeOther)
	})
}
