package handlers

import (
	"net/http"
	"strings"
	"time"

	"aumkeeper/internal/domain"

	"aumkeeper/api/viewdata"
	"aumkeeper/internal/render"
)

type DashboardHandler struct {
	Renderer *render.Renderer
}

func NewDashboardHandler(r *render.Renderer) *DashboardHandler {
	return &DashboardHandler{Renderer: r}
}

func (h *DashboardHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {

	if r.Method != http.MethodGet {
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
		return
	}

	layout := viewdata.Layout{
		Title:              "Dashboard",
		Description:        "AumKeeper Executive Control Panel",
		Year:               time.Now().Year(),
		Page:               "dashboard",
		IncludeDashboardJS: true,
	}

	data := &render.RenderData{
		Title:       layout.Title,
		Description: layout.Description,
		Page:        "dashboard",
	}
	if acct, ok := AccountFrom(r.Context()); ok {
		data.Account = accountBar(acct)
		data.Welcome = r.URL.Query().Get("welcome") == "1"
		data.Joined = r.URL.Query().Get("joined") == "1"
		data.Account.SaveBlocked = data.Account.PlanEnded && r.URL.Query().Get("plan") == "ended"
	}
	h.Renderer.OK(w, "dashboard", data)
}

func accountBar(acct domain.Account) render.AccountBar {
	bar := render.AccountBar{Email: acct.User.Email}
	if f := strings.Fields(acct.User.FullName); len(f) > 0 {
		bar.FirstName = f[0]
	}
	if acct.Workspace != nil {
		bar.WorkspaceName = acct.Workspace.Name
		sub := acct.Workspace.Subscription
		switch sub.Access(now()) {
		case domain.AccessReadOnly:
			bar.PlanEnded = true
		case domain.AccessGrace:
			bar.PaymentDue = true
		default:
			bar.TrialDaysLeft = sub.TrialDaysLeft(now())
		}
	}
	return bar
}
