package handlers

import (
	"encoding/json"
	"log"
	"net/http"
	"strconv"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
)

// NewPickupAlertHandler reports the latest pickup order and the open count for the active workspace.
func NewPickupAlertHandler(db repository.StorefrontQueryer) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		acct, ok := AccountFrom(r.Context())
		ws := workspaceID(r)
		if !ok || !acct.CanManageTeam() || ws <= 0 ||
			r.URL.Query().Get("workspace") != strconv.Itoa(ws) {
			http.Error(w, http.StatusText(http.StatusForbidden), http.StatusForbidden)
			return
		}

		var alert struct {
			Latest int `json:"latest"`
			Open   int `json:"open"`
		}
		err := db.QueryRow(r.Context(), `
			SELECT COALESCE(MAX(number), 0), COUNT(*) FILTER (WHERE status = $3)
			FROM orders WHERE workspace_id = $1 AND channel = $2
		`, ws, domain.OrderChannelOnlinePickup, domain.OrderStatusOpen).Scan(&alert.Latest, &alert.Open)
		if err != nil {
			log.Printf("pickup alert for workspace %d: %v", ws, err)
			http.Error(w, http.StatusText(http.StatusServiceUnavailable), http.StatusServiceUnavailable)
			return
		}

		w.Header().Set("Content-Type", "application/json")
		if r.URL.Query().Get("summary") == "1" {
			_ = json.NewEncoder(w).Encode(alert)
			return
		}
		// An already-open dashboard may still be running the sound-only script.
		_ = json.NewEncoder(w).Encode(alert.Latest)
	})
}
