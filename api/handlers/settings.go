package handlers

import (
	"errors"
	"log"
	"net/http"
	"strconv"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/services"
)

// SettingsHandler serves the workspace settings page (/settings): business
// details and invoice terms. Owners and admins can edit; members can view.
type SettingsHandler struct {
	Renderer *render.Renderer
	Settings *services.SettingsService // nil when no database is configured
}

func NewSettingsHandler(r *render.Renderer, svc *services.SettingsService) *SettingsHandler {
	return &SettingsHandler{Renderer: r, Settings: svc}
}

func (h *SettingsHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.URL.Path != "/settings":
		http.NotFound(w, r)
	case r.Method == http.MethodGet:
		h.show(w, r)
	case r.Method == http.MethodPost:
		h.save(w, r)
	default:
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
	}
}

func newSettingsData(r *http.Request) *render.RenderData {
	data := &render.RenderData{Title: "Settings", Description: "Business details and invoice terms", Page: "settings"}
	v := &data.Settings
	v.Industries, v.TeamSizes, v.States = services.Industries, services.TeamSizes, services.USStates
	if acct, ok := AccountFrom(r.Context()); ok {
		v.CanEdit = acct.CanManageTeam()
	}
	return data
}

func (h *SettingsHandler) show(w http.ResponseWriter, r *http.Request) {
	data := newSettingsData(r)
	v := &data.Settings
	if h.Settings == nil {
		v.Unavailable = true
	} else if ws, err := h.Settings.Settings(r.Context(), workspaceID(r)); err != nil {
		log.Println("❌ Settings error:", err)
		v.Unavailable = true
	} else {
		v.Form = settingsForm(ws)
	}
	v.CanEdit = v.CanEdit && !v.Unavailable
	if r.URL.Query().Get("saved") == "1" {
		v.Notice = "Settings saved."
	}
	h.Renderer.OK(w, "settings", data)
}

func (h *SettingsHandler) save(w http.ResponseWriter, r *http.Request) {
	if h.Settings == nil {
		http.Error(w, "Settings are unavailable right now.", http.StatusServiceUnavailable)
		return
	}
	acct, _ := AccountFrom(r.Context())
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Bad form.", http.StatusBadRequest)
		return
	}
	f := r.PostForm.Get
	in := services.SettingsInput{
		Name: f("name"), Industry: f("industry"), TeamSize: f("teamSize"),
		Street: f("street"), City: f("city"), State: f("state"), ZipCode: f("zipCode"),
		PhoneNumber: f("phoneNumber"), Email: f("email"), InvoiceTermsDays: f("invoiceTermsDays"),
	}
	_, errs, err := h.Settings.Save(r.Context(), acct, in)
	switch {
	case errors.Is(err, services.ErrSettingsForbidden), errors.Is(err, services.ErrNoWorkspace):
		http.Error(w, "Only owners and admins can change settings.", http.StatusForbidden)
		return
	case err != nil:
		log.Println("❌ SaveSettings error:", err)
		http.Error(w, "Couldn't save settings. Please try again.", http.StatusInternalServerError)
		return
	case len(errs) > 0:
		data := newSettingsData(r)
		data.Errors = errs
		data.Settings.Form = render.SettingsForm{
			Name: in.Name, Industry: in.Industry, TeamSize: in.TeamSize,
			Street: in.Street, City: in.City, State: in.State, ZipCode: in.ZipCode,
			PhoneNumber: in.PhoneNumber, Email: in.Email, InvoiceTermsDays: in.InvoiceTermsDays,
		}
		h.Renderer.RenderStatus(w, http.StatusUnprocessableEntity, "settings", data)
		return
	}
	http.Redirect(w, r, "/settings?saved=1", http.StatusSeeOther)
}

func settingsForm(ws domain.WorkspaceSettings) render.SettingsForm {
	return render.SettingsForm{
		Name: ws.Name, Industry: ws.Industry, TeamSize: ws.TeamSize,
		Street: ws.Street, City: ws.City, State: ws.State, ZipCode: ws.ZipCode,
		PhoneNumber: ws.PhoneNumber, Email: ws.Email,
		InvoiceTermsDays: strconv.Itoa(ws.InvoiceTermsDays),
	}
}
