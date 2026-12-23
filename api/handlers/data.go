package handlers

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"aumkeeper/internal/config"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/export"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
)

// WorkspaceData exports and deletes a whole business
// (repository.WorkspaceDataStore).
type WorkspaceData interface {
	Export(ctx context.Context, workspaceID int, access export.Access) ([]export.Table, error)
	Delete(ctx context.Context, workspaceID int, deletedBy string) error
	SetTimeZone(ctx context.Context, workspaceID, userID int, name string) error
}

// DataHandler is the "Your data" page (#62):
//
//	GET  /data             export and delete options
//	GET  /data/export.zip  business records as CSV files (owners and admins)
//	POST /data/delete      delete the business (owner, typing its name)
type DataHandler struct {
	Renderer *render.Renderer
	Data     WorkspaceData // nil without a database
	Loc      *time.Location
}

func NewDataHandler(r *render.Renderer, data WorkspaceData, loc *time.Location) *DataHandler {
	if loc == nil {
		loc = time.UTC
	}
	return &DataHandler{Renderer: r, Data: data, Loc: loc}
}

func (h *DataHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	acct, ok := AccountFrom(r.Context())
	if !ok || acct.Workspace == nil {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	switch {
	case r.URL.Path == "/data" && (r.Method == http.MethodGet || r.Method == http.MethodHead):
		h.page(w, r, acct, "")
	case r.URL.Path == "/data/export.zip" && r.Method == http.MethodGet:
		h.export(w, r, acct)
	case r.URL.Path == "/data/time-zone" && r.Method == http.MethodPost:
		h.setTimeZone(w, r, acct)
	case r.URL.Path == "/data/delete" && r.Method == http.MethodPost:
		h.delete(w, r, acct)
	default:
		http.NotFound(w, r)
	}
}

func (h *DataHandler) page(w http.ResponseWriter, r *http.Request, acct domain.Account, errMsg string) {
	data := &render.RenderData{Title: "Your data", Description: "Download everything, or delete your business", Page: "data",
		Account: accountBar(acct)}
	v := &data.YourData
	v.Error = errMsg
	v.TimeZone = acct.Workspace.TimeZone
	v.EffectiveTimeZone = config.BusinessLocation(r.Context(), h.Loc).String()
	if r.URL.Query().Get("saved") == "time-zone" {
		v.Notice = "Business time zone saved."
	}
	v.Business = acct.Workspace.Name
	v.CanExport = acct.CanManageTeam()
	v.CanDelete = acct.Role == domain.RoleOwner
	v.CanExportPayroll = acct.CanManagePay()
	v.Unavailable = h.Data == nil
	st := acct.Workspace.Subscription.Status
	v.PlanActive = st == domain.SubActive || st == domain.SubPastDue
	status := http.StatusOK
	if errMsg != "" {
		status = http.StatusUnprocessableEntity
	}
	h.Renderer.RenderStatus(w, status, "data", data)
}

// export sends the business's records as CSV files in one ZIP.
func (h *DataHandler) export(w http.ResponseWriter, r *http.Request, acct domain.Account) {
	if !acct.CanManageTeam() {
		http.Error(w, "Only owners and admins can export the business's data.", http.StatusForbidden)
		return
	}
	if h.Data == nil {
		http.Error(w, "Your data is unavailable right now. Please try again shortly.", http.StatusServiceUnavailable)
		return
	}
	// Payroll follows the payroll page's rule; owner-only pages stay owner-only.
	access := export.Access{Payroll: acct.CanManagePay(), Owner: acct.Role == domain.RoleOwner}
	tables, err := h.Data.Export(r.Context(), acct.Workspace.ID, access)
	if err != nil {
		log.Println("❌ export:", err)
		http.Error(w, "The export could not be made. Please try again.", http.StatusInternalServerError)
		return
	}
	now := time.Now().In(config.BusinessLocation(r.Context(), h.Loc))
	zipped, err := export.Zip(tables, acct.Workspace.Name, now)
	if err != nil {
		log.Println("❌ export zip:", err)
		http.Error(w, "The export could not be made. Please try again.", http.StatusInternalServerError)
		return
	}
	name := "aumkeeper"
	if slug := export.Slug(acct.Workspace.Name); slug != "" {
		name += "-" + slug
	}
	name += "-" + now.Format("2006-01-02") + ".zip"
	hdr := w.Header()
	hdr.Set("Content-Type", "application/zip")
	hdr.Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", name))
	hdr.Set("Content-Length", strconv.Itoa(len(zipped)))
	hdr.Set("Cache-Control", "private, no-store")
	log.Printf("📦 workspace %d exported by %s", acct.Workspace.ID, acct.User.Email)
	w.Write(zipped)
}

// delete removes the business once the owner types its name.
func (h *DataHandler) delete(w http.ResponseWriter, r *http.Request, acct domain.Account) {
	if acct.Role != domain.RoleOwner {
		http.Error(w, "Only the owner can delete the business.", http.StatusForbidden)
		return
	}
	if h.Data == nil {
		http.Error(w, "Your data is unavailable right now. Please try again shortly.", http.StatusServiceUnavailable)
		return
	}
	typed := strings.Join(strings.Fields(r.PostFormValue("confirm")), " ")
	want := strings.Join(strings.Fields(acct.Workspace.Name), " ")
	if want == "" || !strings.EqualFold(typed, want) {
		h.page(w, r, acct, fmt.Sprintf("To delete, type the business name exactly: %s", want))
		return
	}
	err := h.Data.Delete(r.Context(), acct.Workspace.ID, acct.User.Email)
	switch {
	case errors.Is(err, repository.ErrPlanActive):
		h.page(w, r, acct, "Cancel the paid plan on the Billing page first, so you aren't charged for a deleted business.")
		return
	case errors.Is(err, repository.ErrNotFound):
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	case err != nil:
		log.Println("❌ delete workspace:", err)
		h.page(w, r, acct, "The business could not be deleted. Nothing was removed. Please try again.")
		return
	}
	log.Printf("🗑️ workspace %d deleted by %s", acct.Workspace.ID, acct.User.Email)
	http.Redirect(w, r, "/onboarding?deleted=1", http.StatusSeeOther)
}

func (h *DataHandler) setTimeZone(w http.ResponseWriter, r *http.Request, acct domain.Account) {
	if acct.Role != domain.RoleOwner {
		http.Error(w, "Only the owner can change the business time zone.", http.StatusForbidden)
		return
	}
	if h.Data == nil {
		http.Error(w, "Business settings are unavailable.", http.StatusServiceUnavailable)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Invalid time zone form.", http.StatusBadRequest)
		return
	}
	zone := strings.TrimSpace(r.PostForm.Get("time_zone"))
	switch err := h.Data.SetTimeZone(r.Context(), acct.Workspace.ID, acct.User.ID, zone); {
	case errors.Is(err, config.ErrTimeZone):
		h.page(w, r, acct, "Enter an IANA time zone such as America/Chicago or UTC.")
	case errors.Is(err, repository.ErrNotFound):
		http.Error(w, "Only the owner can change the business time zone.", http.StatusForbidden)
	case err != nil:
		log.Printf("save business time zone: %v", err)
		http.Error(w, "The time zone could not be saved. Try again.", http.StatusInternalServerError)
	default:
		http.Redirect(w, r, "/data?saved=time-zone", http.StatusSeeOther)
	}
}
