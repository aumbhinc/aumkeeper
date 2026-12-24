package handlers

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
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
	Export(ctx context.Context, workspaceID int, access export.Access, sink export.Sink) error
	Delete(ctx context.Context, workspaceID int, deletedBy string) error
	SetTimeZone(ctx context.Context, workspaceID, userID int, name string) error
	// CurrencyState tells whether the country and currency can change:
	// freely (SetCountry), only with every price entered again (Reprice),
	// or not at all. SetCountry and Reprice check it again themselves.
	CurrencyState(ctx context.Context, workspaceID int) (repository.CurrencyState, error)
	SetCountry(ctx context.Context, workspaceID, userID int, country string) error
	RepriceItems(ctx context.Context, workspaceID int) (items []repository.RepriceItem, version string, err error)
	Reprice(ctx context.Context, workspaceID, userID int, in repository.RepriceInput) error
}

// DataHandler is the "Your data" page (#62):
//
//	GET  /data             export and delete options
//	GET  /data/export.zip  business records as CSV files (owners and admins)
//	POST /data/country     change the country and currency (owner)
//	GET  /data/currency    enter every price again in another currency (owner)
//	POST /data/currency    review those prices, then approve them
//	POST /data/delete      delete the business (owner, typing its name)
type DataHandler struct {
	Renderer *render.Renderer
	Data     WorkspaceData // nil without a database
	Loc      *time.Location

	exports chan struct{} // one slot per export running on this machine
}

const (
	// exportStall is how long the person's connection may take no data
	// before the download is given up.
	exportStall = 30 * time.Second
	// maxExports running at once on one machine. Each holds one of the
	// pool's connections (db.DefaultMaxConns) while it sends.
	maxExports = 3
)

func NewDataHandler(r *render.Renderer, data WorkspaceData, loc *time.Location) *DataHandler {
	if loc == nil {
		loc = time.UTC
	}
	return &DataHandler{Renderer: r, Data: data, Loc: loc, exports: make(chan struct{}, maxExports)}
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
	case r.URL.Path == "/data/country" && r.Method == http.MethodPost:
		h.setCountry(w, r, acct)
	case r.URL.Path == "/data/currency" && (r.Method == http.MethodGet || r.Method == http.MethodPost):
		h.reprice(w, r, acct)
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
	if r.URL.Query().Get("saved") == "currency" {
		v.Notice = "Done. " + acct.Workspace.Name + " now uses " + moneyName(acct.Workspace.Currency) + ", with the prices you approved. Check the business time zone below, and enter your tax rate again on New sale."
	}
	if r.URL.Query().Get("saved") == "country" {
		v.Notice = "Country and currency saved. Check the business time zone below, and enter your tax rate again on New sale."
	}
	h.countryView(r, acct, v)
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

// export sends the business's records as CSV files in one ZIP, streamed as
// they are read, so a large business doesn't fill the machine's memory.
func (h *DataHandler) export(w http.ResponseWriter, r *http.Request, acct domain.Account) {
	if !acct.CanManageTeam() {
		http.Error(w, "Only owners and admins can export the business's data.", http.StatusForbidden)
		return
	}
	if h.Data == nil {
		http.Error(w, "Your data is unavailable right now. Please try again shortly.", http.StatusServiceUnavailable)
		return
	}
	select {
	case h.exports <- struct{}{}:
		defer func() { <-h.exports }()
	default:
		http.Error(w, "Several downloads are being made right now. Please try again in a few minutes.", http.StatusTooManyRequests)
		return
	}
	// Payroll follows the payroll page's rule; owner-only pages stay owner-only.
	access := export.Access{Payroll: acct.CanManagePay(), Owner: acct.Role == domain.RoleOwner}
	now := time.Now().In(config.BusinessLocation(r.Context(), h.Loc))
	name := "aumkeeper"
	if slug := export.Slug(acct.Workspace.Name); slug != "" {
		name += "-" + slug
	}
	name += "-" + now.Format("2006-01-02") + ".zip"

	out := &exportStream{w: w, name: name}
	zw := export.NewWriter(out, acct.Workspace.Name, now)
	err := h.Data.Export(r.Context(), acct.Workspace.ID, access, zw)
	if err == nil {
		err = zw.Close()
	}
	switch {
	case err == nil:
		log.Printf("📦 workspace %d exported by %s", acct.Workspace.ID, acct.User.Email)
	case out.started:
		// Part of the ZIP is already sent, so no error page can follow.
		// Drop the connection: the browser reports a failed download, and
		// what arrived has no ZIP directory, so it can't pass as complete.
		log.Printf("❌ export: workspace %d stopped partway, download incomplete: %v", acct.Workspace.ID, err)
		panic(http.ErrAbortHandler)
	case errors.Is(err, repository.ErrExportRunning):
		out.extend()
		http.Error(w, "A download of this business's records is already running. Wait for it to finish, then try again.", http.StatusConflict)
	default:
		log.Printf("❌ export: workspace %d: %v", acct.Workspace.ID, err)
		out.extend()
		http.Error(w, "The export could not be made. Please try again.", http.StatusInternalServerError)
	}
}

// exportStream is the response of an export. It sends the download's headers
// with the first bytes, so a failure before then still gets an error page,
// and each write gets exportStall in place of the server's WriteTimeout.
type exportStream struct {
	w       http.ResponseWriter
	name    string
	started bool
}

func (s *exportStream) Write(p []byte) (int, error) {
	if !s.started {
		s.started = true
		hdr := s.w.Header()
		hdr.Set("Content-Type", "application/zip")
		hdr.Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", s.name))
		hdr.Set("Cache-Control", "private, no-store")
	}
	s.extend()
	return s.w.Write(p)
}

func (s *exportStream) extend() {
	// Writers that don't support deadlines (tests) keep the default.
	_ = http.NewResponseController(s.w).SetWriteDeadline(time.Now().Add(exportStall))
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
