package handlers

import (
	"encoding/csv"
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"

	"aumkeeper/internal/config"
	"aumkeeper/internal/render"
	"aumkeeper/internal/services"
)

// TimesheetHandler serves GET /timesheet?week=YYYY-MM-DD[&format=csv].
// Any date in the week works; it is snapped to that week's Monday.
type TimesheetHandler struct {
	Renderer *render.Renderer
	Service  *services.TimeClockService // nil when no database is configured
	Location *time.Location
	Now      func() time.Time
}

func NewTimesheetHandler(r *render.Renderer, svc *services.TimeClockService, loc *time.Location) *TimesheetHandler {
	return &TimesheetHandler{Renderer: r, Service: svc, Location: loc, Now: time.Now}
}

const dateParam = "2006-01-02"

func (h *TimesheetHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", "GET")
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
		return
	}

	loc := config.BusinessLocation(r.Context(), h.Location)
	day := h.Now().In(loc)
	if q := r.URL.Query().Get("week"); q != "" {
		d, err := time.ParseInLocation(dateParam, q, loc)
		if err != nil {
			http.Error(w, "week must be a date like 2026-12-07", http.StatusBadRequest)
			return
		}
		day = d
	}
	start := services.WeekStart(day, loc)
	csvMode := r.URL.Query().Get("format") == "csv"

	var ts services.Timesheet
	unavailable := h.Service == nil
	if !unavailable {
		var err error
		if ts, err = h.Service.WeeklyTimesheet(r.Context(), workspaceID(r), start, loc); err != nil {
			log.Println("❌ Timesheet error:", err)
			unavailable = true
		}
	}

	if csvMode {
		if unavailable {
			http.Error(w, "Timesheet is unavailable right now", http.StatusServiceUnavailable)
			return
		}
		writeTimesheetCSV(w, ts)
		return
	}

	view := render.TimesheetView{
		Unavailable: unavailable,
		Timezone:    loc.String(),
		Range:       weekRange(start),
		PrevWeek:    start.AddDate(0, 0, -7).Format(dateParam),
		NextWeek:    start.AddDate(0, 0, 7).Format(dateParam),
		ThisWeek:    services.WeekStart(h.Now(), loc).Format(dateParam),
		CSVURL:      "/timesheet?week=" + start.Format(dateParam) + "&format=csv",
		CanReview:   h.Service != nil && canManagePay(r),
		Week:        start.Format(dateParam),
	}
	for i := range view.Days {
		view.Days[i] = config.BusinessDate(start, loc).AddDate(0, 0, i).Format("Mon 2")
	}
	view.OvertimeRule = services.OvertimeRuleFor(config.BusinessCountry(r.Context())).String()
	if !unavailable {
		for _, row := range ts.Rows {
			rv := render.TimesheetRowView{
				Name: row.Name, Total: hours(row.Total), Overtime: hours(row.Overtime), Open: row.OpenShift,
			}
			for i, d := range row.Daily {
				rv.Daily[i] = hours(d)
			}
			view.AnyOpen = view.AnyOpen || row.OpenShift
			view.Rows = append(view.Rows, rv)
		}
		for i, d := range ts.DayTotals {
			view.DayTotals[i] = hours(d)
		}
		view.Total, view.Overtime = hours(ts.Total), hours(ts.Overtime)
	}

	h.Renderer.OK(w, "timesheet", &render.RenderData{
		Account:     accountFor(r),
		Title:       "Timesheet",
		Description: "Weekly hours by staff",
		Page:        "timesheet",
		Timesheet:   view,
	})
}

func writeTimesheetCSV(w http.ResponseWriter, ts services.Timesheet) {
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition",
		fmt.Sprintf(`attachment; filename="timesheet-%s.csv"`, ts.WeekStart.Format(dateParam)))

	cw := csv.NewWriter(w)
	header := []string{"Staff ID", "Name"}
	for _, d := range ts.Days {
		header = append(header, d.Format("Mon 2006-01-02"))
	}
	header = append(header, "Total hours", "Overtime hours", "Open shift")
	cw.Write(header)

	for _, row := range ts.Rows {
		rec := []string{fmt.Sprint(row.StaffID), csvSafe(row.Name)}
		for _, d := range row.Daily {
			rec = append(rec, hours(d))
		}
		open := "no"
		if row.OpenShift {
			open = "yes"
		}
		rec = append(rec, hours(row.Total), hours(row.Overtime), open)
		cw.Write(rec)
	}
	cw.Flush()
}

// csvSafe stops spreadsheet apps from treating a cell as a formula.
func csvSafe(s string) string {
	if s != "" && strings.ContainsRune("=+-@\t\r", rune(s[0])) {
		return "'" + s
	}
	return s
}

// hours renders a duration as decimal hours, e.g. 7h30m → "7.50".
func hours(d time.Duration) string {
	return fmt.Sprintf("%.2f", d.Hours())
}

func weekRange(start time.Time) string {
	end := start.AddDate(0, 0, 6)
	if start.Year() != end.Year() {
		return start.Format("Jan 2, 2006") + " – " + end.Format("Jan 2, 2006")
	}
	return start.Format("Jan 2") + " – " + end.Format("Jan 2, 2006")
}

func canManagePay(r *http.Request) bool {
	acct, ok := AccountFrom(r.Context())
	return ok && acct.CanManagePay()
}
