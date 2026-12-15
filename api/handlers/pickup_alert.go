package handlers

import (
	"encoding/json"
	"log"
	"net/http"
	"strconv"
	"time"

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
			// Overdue counts orders nobody has accepted or declined within the
			// escalation threshold. It is omitted when zero.
			Overdue int `json:"overdue,omitempty"`
		}
		err := db.QueryRow(r.Context(), `
			SELECT COALESCE(MAX(o.number), 0), COUNT(*) FILTER (WHERE o.status = $3),
			       COUNT(*) FILTER (WHERE o.status = $3 AND COALESCE(p.stage, 'new') = 'new'
			                          AND o.created_at <= NOW() - make_interval(secs => $4))
			FROM orders o LEFT JOIN pickup_workflows p ON p.order_id = o.id
			WHERE o.workspace_id = $1 AND o.channel = $2
		`, ws, domain.OrderChannelOnlinePickup, domain.OrderStatusOpen,
			int(domain.UnattendedThreshold()/time.Second)).Scan(&alert.Latest, &alert.Open, &alert.Overdue)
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
