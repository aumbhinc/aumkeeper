package handlers

import (
	"log"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/services"
)

// DashboardHandler serves GET /dashboard: the workspace overview.
type DashboardHandler struct {
	Renderer *render.Renderer
	Service  *services.DashboardService // nil when no database is configured
}

func NewDashboardHandler(r *render.Renderer) *DashboardHandler {
	return &DashboardHandler{Renderer: r}
}

// WithService sets the service that loads the dashboard's numbers.
func (h *DashboardHandler) WithService(svc *services.DashboardService) *DashboardHandler {
	h.Service = svc
	return h
}

func (h *DashboardHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET")
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
		return
	}

	data := &render.RenderData{
		Title:       "Dashboard",
		Description: "Your business at a glance",
		Page:        "dashboard",
	}
	acct, signedIn := AccountFrom(r.Context())
	if signedIn {
		data.Account = accountBar(acct)
		data.Welcome = r.URL.Query().Get("welcome") == "1"
		data.Joined = r.URL.Query().Get("joined") == "1"
		data.Account.SaveBlocked = data.Account.PlanEnded && r.URL.Query().Get("plan") == "ended"
		data.Dashboard.CanManage = acct.CanManageTeam()
	}

	if h.Service == nil || !signedIn {
		data.Dashboard.Unavailable = true
	} else if o, err := h.Service.Overview(r.Context(), workspaceID(r)); err != nil {
		log.Println("❌ Dashboard error:", err)
		data.Dashboard.Unavailable = true
	} else {
		fillDashboard(&data.Dashboard, o)
	}
	h.Renderer.OK(w, "dashboard", data)
}

// fillDashboard turns the overview into display strings.
func fillDashboard(v *render.DashboardView, o services.Overview) {
	c := o.Counts
	v.ActiveStaff, v.TotalStaff = c.ActiveStaff, c.Staff
	v.Customers, v.NewCustomers = c.Customers, c.NewCustomers
	v.Members, v.PendingInvites = c.Members, c.PendingInvites
	v.OpenTasks, v.OverdueTasks = c.OpenTasks, c.OverdueTasks
	v.OnClockCount = len(o.OnClock)

	v.WeekHours = formatDuration(o.Week.Total)
	if o.Week.Overtime > 0 {
		v.WeekOvertime = formatDuration(o.Week.Overtime)
	}
	v.WeekRange = weekRange(o.Week.WeekStart)

	var busiest time.Duration
	for _, d := range o.Week.DayTotals {
		busiest = max(busiest, d)
	}
	today := o.Now.Format("2006-01-02")
	for i, day := range o.Week.Days {
		d := o.Week.DayTotals[i]
		bar := render.DashboardDay{Label: day.Format("Mon"), Today: day.Format("2006-01-02") == today}
		if d > 0 {
			bar.Hours = formatDuration(d)
			bar.Short = shortHours(d)
			// At least a sliver, so a short day is still visible.
			bar.Percent = max(4, int(100*d/busiest))
		}
		v.Days = append(v.Days, bar)
	}

	for _, st := range o.OnClock {
		v.OnClock = append(v.OnClock, render.DashboardOnClock{
			Name:  st.Name,
			Role:  st.Role,
			Since: st.OpenShift.ClockIn.In(o.Location).Format("3:04 PM"),
			For:   formatDuration(st.OpenShift.Duration(o.Now)),
		})
	}

	for _, e := range o.Recent {
		row := render.DashboardShift{
			Name:   e.StaffName,
			Date:   e.ClockIn.In(o.Location).Format("Mon, Jan 2"),
			In:     e.ClockIn.In(o.Location).Format("3:04 PM"),
			Length: formatDuration(e.Duration(o.Now)),
			Open:   e.Open(),
		}
		if e.ClockOut != nil {
			row.Out = e.ClockOut.In(o.Location).Format("3:04 PM")
		}
		v.Recent = append(v.Recent, row)
	}

	v.Setup = []render.SetupStep{
		{Label: "Add your first staff member", Href: "/addstaff", Done: c.Staff > 0},
		{Label: "Clock in a shift", Href: "/timeclock", Done: c.Shifts > 0},
		{Label: "Add a customer", Href: "/addcustomer", Done: c.Customers > 0},
		{Label: "Invite a manager or partner", Href: "/team", Done: c.Members > 1 || c.PendingInvites > 0},
	}
	for _, s := range v.Setup {
		if s.Done {
			v.SetupDone++
		}
	}
}

// shortHours renders a day's hours compactly: "7.5h", "12h", "0.3h".
func shortHours(d time.Duration) string {
	s := strconv.FormatFloat(math.Round(d.Hours()*10)/10, 'f', -1, 64)
	if s == "0" {
		s = "0.1"
	}
	return s + "h"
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
