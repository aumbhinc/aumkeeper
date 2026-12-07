package handlers

import (
	"fmt"
	"log"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"aumkeeper/internal/render"
	"aumkeeper/internal/services"
)

// ExecutiveHandler serves GET /executive: this week so far against the
// same point last week, for owners and managers.
type ExecutiveHandler struct {
	Renderer *render.Renderer
	Service  *services.ExecutiveService // nil when no database is configured
	Location *time.Location
}

func NewExecutiveHandler(r *render.Renderer, svc *services.ExecutiveService, loc *time.Location) *ExecutiveHandler {
	return &ExecutiveHandler{Renderer: r, Service: svc, Location: loc}
}

func (h *ExecutiveHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", "GET")
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
		return
	}
	loc := h.Location
	if loc == nil {
		loc = time.UTC
	}

	data := &render.RenderData{
		Title:       "Executive",
		Description: "This week at a glance",
		Page:        "executive",
	}
	acct, signedIn := AccountFrom(r.Context())
	if signedIn {
		data.Account = accountBar(acct)
	}

	view := &data.Executive
	view.Timezone = loc.String()
	if h.Service == nil {
		view.Unavailable = true
	} else if sum, err := h.Service.Summary(r.Context(), workspaceID(r), loc); err != nil {
		log.Println("❌ Executive summary error:", err)
		view.Unavailable = true
	} else {
		*view = executiveView(sum, signedIn && acct.CanManageTeam())
		view.Timezone = loc.String()
	}

	h.Renderer.OK(w, "executive", data)
}

func executiveView(sum services.ExecutiveSummary, showCost bool) render.ExecutiveView {
	this, last := sum.ThisWeek, sum.LastWeekFull
	v := render.ExecutiveView{
		Range:    weekRange(sum.WeekStart),
		AsOf:     sum.Now.Format("Mon 3:04 PM"),
		ShowCost: showCost,
		Unpriced: sum.Unpriced,
	}

	v.KPIs = append(v.KPIs,
		render.ExecutiveKPI{
			Label: "Active staff", Value: strconv.Itoa(sum.ActiveStaff), Link: "/staffs",
		},
		render.ExecutiveKPI{
			Label: "On the clock now", Value: strconv.Itoa(sum.OnClock), Link: "/timeclock",
		},
		compareKPI("Hours this week", this.Total.Hours(), sum.LastWeek.Total.Hours(), oneDecimal, "/timesheet"),
		compareKPI("Overtime hours", this.Overtime.Hours(), sum.LastWeek.Overtime.Hours(), oneDecimal, "/timesheet"),
	)
	if showCost {
		v.KPIs = append(v.KPIs, compareKPI("Labor cost (est.)", sum.LaborCost, sum.LastLaborCost, money, ""))
	}
	v.KPIs = append(v.KPIs,
		render.ExecutiveKPI{
			Label: "Customers", Value: strconv.Itoa(sum.Customers),
			Note: fmt.Sprintf("%d new this week · %d by now last week", sum.NewCustomers, sum.LastNewCustomers),
			Link: "/customers",
		},
	)

	maxDay := 0.0
	for i := range this.DayTotals {
		maxDay = math.Max(maxDay, math.Max(this.DayTotals[i].Hours(), last.DayTotals[i].Hours()))
	}
	today := int(sum.Now.Sub(sum.WeekStart) / (24 * time.Hour))
	if today > 6 {
		today = 6
	}
	for i := range this.DayTotals {
		day := render.ExecutiveDay{
			Label:   sum.WeekStart.AddDate(0, 0, i).Format("Mon 2"),
			Last:    oneDecimal(last.DayTotals[i].Hours()),
			LastPct: pct(last.DayTotals[i].Hours(), maxDay),
			Today:   i == today,
		}
		if i <= today {
			day.This = oneDecimal(this.DayTotals[i].Hours())
			day.ThisPct = pct(this.DayTotals[i].Hours(), maxDay)
		}
		v.Days = append(v.Days, day)
	}

	for _, r := range sum.OvertimeWatch {
		v.OvertimeWatch = append(v.OvertimeWatch, executiveStaff(r))
	}
	for _, r := range sum.TopStaff {
		v.TopStaff = append(v.TopStaff, executiveStaff(r))
	}
	return v
}

// compareKPI is a figure with its change from the same point last week.
func compareKPI(label string, now, before float64, format func(float64) string, link string) render.ExecutiveKPI {
	k := render.ExecutiveKPI{Label: label, Value: format(now), Note: "vs " + format(before) + " by now last week", Link: link}
	switch {
	case before == 0 && now == 0:
		k.Note = "none by now last week either"
	case before == 0:
		k.Delta, k.Trend = "new", "up"
	default:
		change := math.Round((now - before) / before * 100)
		switch {
		case change > 0:
			k.Delta, k.Trend = fmt.Sprintf("+%.0f%%", change), "up"
		case change < 0:
			k.Delta, k.Trend = fmt.Sprintf("−%.0f%%", -change), "down"
		default:
			k.Delta = "0%"
		}
	}
	return k
}

func executiveStaff(r services.TimesheetRow) render.ExecutiveStaff {
	s := render.ExecutiveStaff{Name: r.Name, Hours: oneDecimal(r.Total.Hours()), Open: r.OpenShift}
	if r.Overtime > 0 {
		s.Overtime = oneDecimal(r.Overtime.Hours())
	}
	return s
}

func oneDecimal(v float64) string { return strconv.FormatFloat(v, 'f', 1, 64) }

// money formats whole dollars with thousands separators, e.g. "$12,340".
func money(v float64) string {
	n := strconv.FormatInt(int64(math.Round(v)), 10)
	neg := strings.HasPrefix(n, "-")
	n = strings.TrimPrefix(n, "-")
	for i := len(n) - 3; i > 0; i -= 3 {
		n = n[:i] + "," + n[i:]
	}
	if neg {
		return "-$" + n
	}
	return "$" + n
}

func pct(v, max float64) int {
	if max <= 0 || v <= 0 {
		return 0
	}
	p := int(math.Round(v / max * 100))
	if p < 2 {
		p = 2 // keep a sliver visible for small non-zero days
	}
	return p
}
