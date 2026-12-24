package handlers

import (
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"aumkeeper/internal/config"
	"aumkeeper/internal/currency"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

// PayrollHandler serves the payroll page (/payroll[?id=|?start=&weeks=]),
// saving a run (POST /payroll), marking it paid (POST /payroll/{id}/paid)
// and deleting a draft (POST /payroll/{id}/delete).
type PayrollHandler struct {
	Renderer *render.Renderer
	Payroll  *services.PayrollService // nil when no database is configured
}

func NewPayrollHandler(r *render.Renderer, svc *services.PayrollService) *PayrollHandler {
	return &PayrollHandler{Renderer: r, Payroll: svc}
}

func (h *PayrollHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// Payroll shows what every person is paid, so only owners and admins
	// may open it. Checked here, not only in the route, so no path skips it.
	if acct, _ := AccountFrom(r.Context()); !acct.CanManagePay() {
		http.Error(w, "Only the workspace owner or an admin can use payroll.", http.StatusForbidden)
		return
	}
	switch {
	case r.URL.Path == "/payroll" && r.Method == http.MethodGet:
		h.page(w, r, http.StatusOK, "")
	case r.URL.Path == "/payroll" && r.Method == http.MethodPost:
		h.save(w, r)
	case strings.HasPrefix(r.URL.Path, "/payroll/") && r.Method == http.MethodPost &&
		(strings.HasSuffix(r.URL.Path, "/paid") || strings.HasSuffix(r.URL.Path, "/delete")):
		h.action(w, r)
	case r.URL.Path == "/payroll" || strings.HasPrefix(r.URL.Path, "/payroll/"):
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
	default:
		http.NotFound(w, r)
	}
}

const payDay = "Jan 2"

func period(run domain.PayrollRun) string {
	return run.PeriodStart.Format(payDay) + " – " + run.PeriodEnd.Format("Jan 2, 2006")
}

func (h *PayrollHandler) page(w http.ResponseWriter, r *http.Request, status int, errMsg string) {
	data := &render.RenderData{Title: "Payroll prep", Description: "Gross pay from hours and wages, before taxes", Page: "payroll"}
	v := &data.Payroll
	country := config.BusinessCountry(r.Context())
	v.OvertimeRule = services.OvertimeRuleFor(country).String()
	if c, ok := currency.LookupCountry(country); ok && country != currency.DefaultCountry {
		v.Country = c.Name
	}
	v.Error = errMsg
	if h.Payroll == nil {
		v.Unavailable = true
		data.Account = accountFor(r)
		h.Renderer.RenderStatus(w, status, "payroll", data)
		return
	}
	ws := workspaceID(r)
	q := r.URL.Query()

	switch q.Get("done") {
	case "saved":
		v.Notice = "Pay run saved as a draft. Review it, then mark it paid."
	case "paid":
		v.Notice = "Pay run marked paid. It now appears in the ledger as a Payroll expense."
	case "deleted":
		v.Notice = "Draft pay run deleted."
	}

	runs, err := h.Payroll.Runs(r.Context(), ws)
	if err != nil {
		log.Println("❌ Payroll runs error:", err)
		v.Unavailable = true
		data.Account = accountFor(r)
		h.Renderer.RenderStatus(w, status, "payroll", data)
		return
	}
	selected, _ := strconv.Atoi(q.Get("id"))
	for _, run := range runs {
		v.Runs = append(v.Runs, render.PayRunRow{ID: run.ID, Period: period(run), Status: run.Status, Total: run.TotalGross, Active: run.ID == selected})
		if run.ID == selected {
			v.Detail = runDetail(run, false)
		}
	}

	// New pay run form: the last 12 Mondays whose week has ended.
	start := h.Payroll.LastFullWeek(r.Context())
	if s, err := time.Parse(time.DateOnly, q.Get("start")); err == nil {
		start = s
	}
	v.Weeks = 1
	if q.Get("weeks") == "2" {
		v.Weeks = 2
	}
	last := h.Payroll.LastFullWeek(r.Context())
	for i := 0; i < 12; i++ {
		m := last.AddDate(0, 0, -7*i)
		v.Starts = append(v.Starts, render.PayStartOption{
			Value: m.Format(time.DateOnly), Label: m.Format(payDay) + " – " + m.AddDate(0, 0, 6).Format(payDay), Selected: m.Equal(start),
		})
	}

	if q.Get("start") != "" && v.Detail == nil {
		p, err := h.Payroll.Preview(r.Context(), ws, start, v.Weeks)
		switch {
		case errors.Is(err, services.ErrPayPeriod):
			v.Error = "Choose a Monday to start the pay run, and 1 or 2 weeks."
			status = http.StatusBadRequest
		case err != nil:
			log.Println("❌ Payroll preview error:", err)
			v.Error = "The pay run could not be calculated. Please try again."
		default:
			d := runDetail(p.Run, true)
			d.Start, d.Weeks, d.OpenShifts = start.Format(time.DateOnly), v.Weeks, p.OpenShifts
			d.Unreviewed, d.ReviewWeek = p.Unreviewed, start.Format(time.DateOnly)
			switch {
			case !p.Ended:
				d.Blocker = "This period has not ended yet, so it can't be saved."
			case len(p.OpenShifts) > 0:
				d.Blocker = "Some staff are still clocked in during this period. Clock them out on the time clock, or add the clock-out time in Review hours."
			default:
				d.CanSave = true
			}
			end := start.AddDate(0, 0, 7*v.Weeks-1)
			for _, run := range runs {
				if run.PeriodStart.Equal(start) {
					d.CanSave = false
					d.Blocker = "A pay run for this period already exists. Delete its draft to redo it."
				} else if !run.PeriodStart.After(end) && !run.PeriodEnd.Before(start) {
					d.CanSave = false
					d.Blocker = payOverlapMessage
				}
			}
			v.Detail = d
		}
	}

	data.Account = accountFor(r)
	h.Renderer.RenderStatus(w, status, "payroll", data)
}

const payOverlapMessage = "This period overlaps a pay run that already exists. Choose a period that does not overlap, or delete that run's draft to redo it."

func runDetail(run domain.PayrollRun, preview bool) *render.PayRunDetail {
	d := &render.PayRunDetail{ID: run.ID, Period: period(run), Status: run.Status, Total: run.TotalGross,
		Draft: run.Status == domain.PayrollDraft && !preview, Preview: preview}
	if !run.PaidOn.IsZero() {
		d.PaidOn = run.PaidOn.Format("Jan 2, 2006")
	}
	for _, l := range run.Lines {
		d.Lines = append(d.Lines, render.PayLineRow{
			Name: l.Name, PayType: l.PayType, Rate: l.Rate, Gross: l.Gross, Note: l.Note,
			Regular:  strconv.FormatFloat(l.RegularHours, 'f', 2, 64),
			Overtime: strconv.FormatFloat(l.OvertimeHours, 'f', 2, 64),
		})
	}
	return d
}

func (h *PayrollHandler) save(w http.ResponseWriter, r *http.Request) {
	if h.Payroll == nil {
		http.Error(w, "Payroll is unavailable right now.", http.StatusServiceUnavailable)
		return
	}
	start, err := time.Parse(time.DateOnly, r.PostFormValue("start"))
	weeks, _ := strconv.Atoi(r.PostFormValue("weeks"))
	if err != nil {
		h.page(w, r, http.StatusBadRequest, "Choose a Monday to start the pay run.")
		return
	}
	userID := 0
	if acct, ok := AccountFrom(r.Context()); ok {
		userID = acct.User.ID
	}
	run, err := h.Payroll.Save(r.Context(), workspaceID(r), start, weeks, userID)
	back := "/payroll?" + url.Values{"start": {start.Format(time.DateOnly)}, "weeks": {strconv.Itoa(weeks)}}.Encode()
	var msg string
	switch {
	case errors.Is(err, services.ErrPayPeriod):
		msg = "Choose a Monday to start the pay run, and 1 or 2 weeks."
	case errors.Is(err, services.ErrPayPeriodOpen):
		msg = "This period has not ended yet, so it can't be saved."
	case errors.Is(err, services.ErrOpenShifts):
		msg = "Some staff are still clocked in during this period. Clock them out on the time clock first."
	case errors.Is(err, services.ErrUnpaidHours):
		msg = unpaidHoursMessage
	case errors.Is(err, services.ErrPayRunExists):
		msg = "A pay run for this period already exists. Delete its draft to redo it."
	case errors.Is(err, services.ErrPayRunOverlap):
		msg = payOverlapMessage
	case errors.Is(err, services.ErrPayHoursChanged):
		msg = "Shifts in this period changed while saving. Review the pay run again, then save."
	case err != nil:
		log.Println("❌ Payroll save error:", err)
		http.Error(w, "The pay run could not be saved. Please try again.", http.StatusInternalServerError)
		return
	default:
		log.Printf("✅ Pay run saved: id=%d", run.ID)
		http.Redirect(w, r, fmt.Sprintf("/payroll?id=%d&done=saved", run.ID), http.StatusSeeOther)
		return
	}
	// Show the preview again with the reason.
	r2 := r.Clone(r.Context())
	r2.URL, _ = url.Parse(back)
	h.page(w, r2, http.StatusUnprocessableEntity, msg)
}

const unpaidHoursMessage = "Someone in this pay run has hours but no pay. Set their wage and pay frequency on the staff page, then try again."

func (h *PayrollHandler) action(w http.ResponseWriter, r *http.Request) {
	if h.Payroll == nil {
		http.Error(w, "Payroll is unavailable right now.", http.StatusServiceUnavailable)
		return
	}
	rest := strings.TrimPrefix(r.URL.Path, "/payroll/")
	idText, verb, _ := strings.Cut(rest, "/")
	id, err := strconv.Atoi(idText)
	if err != nil || id <= 0 {
		http.NotFound(w, r)
		return
	}
	ws := workspaceID(r)
	var target string
	if verb == "paid" {
		err = h.Payroll.MarkPaid(r.Context(), ws, id)
		target = fmt.Sprintf("/payroll?id=%d&done=paid", id)
	} else {
		err = h.Payroll.DeleteDraft(r.Context(), ws, id)
		target = "/payroll?done=deleted"
	}
	switch {
	case errors.Is(err, repository.ErrNotFound):
		http.NotFound(w, r)
	case errors.Is(err, services.ErrUnpaidHours):
		r2 := r.Clone(r.Context())
		r2.URL, _ = url.Parse(fmt.Sprintf("/payroll?id=%d", id))
		h.page(w, r2, http.StatusUnprocessableEntity, unpaidHoursMessage)
	case errors.Is(err, services.ErrPayRunPaid):
		r2 := r.Clone(r.Context())
		r2.URL, _ = url.Parse(fmt.Sprintf("/payroll?id=%d", id))
		h.page(w, r2, http.StatusConflict, "This pay run is already paid and can't be changed.")
	case err != nil:
		log.Println("❌ Payroll action error:", err)
		http.Error(w, "The pay run could not be updated. Please try again.", http.StatusInternalServerError)
	default:
		http.Redirect(w, r, target, http.StatusSeeOther)
	}
}
