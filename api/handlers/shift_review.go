package handlers

import (
	"errors"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"aumkeeper/internal/config"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

// ShiftReviewHandler lets owners and admins check a week's shifts before
// payroll prep, correct missed or wrong punches with a reason, add a shift
// someone forgot to punch, and mark hours reviewed (#428):
//
//	GET  /timesheet/review?week=YYYY-MM-DD
//	GET  /timesheet/shifts/new?week=   POST /timesheet/shifts/new
//	GET  /timesheet/shifts/{id}        POST /timesheet/shifts/{id} (action=correct|review)
type ShiftReviewHandler struct {
	Renderer *render.Renderer
	DB       repository.ShiftDB
	Clock    *services.TimeClockService
	Location *time.Location
	Now      func() time.Time
}

func NewShiftReviewHandler(r *render.Renderer, db repository.ShiftDB, clock *services.TimeClockService, loc *time.Location) *ShiftReviewHandler {
	return &ShiftReviewHandler{Renderer: r, DB: db, Clock: clock, Location: loc, Now: time.Now}
}

// formTime is the datetime-local input format.
const formTime = "2006-01-02T15:04"

var shiftNotices = map[string]string{
	"corrected": "Shift corrected and marked reviewed.",
	"added":     "Missed shift added and marked reviewed.",
	"reviewed":  "Shift marked reviewed.",
}

func (h *ShiftReviewHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// Hours decide pay, so the same people who run payroll review them.
	acct, ok := AccountFrom(r.Context())
	if !ok || !acct.CanManagePay() {
		http.Error(w, "Only the workspace owner or an admin can review hours.", http.StatusForbidden)
		return
	}
	loc := config.BusinessLocation(r.Context(), h.Location)
	switch {
	case r.URL.Path == "/timesheet/review" && r.Method == http.MethodGet:
		h.list(w, r, loc)
	case r.URL.Path == "/timesheet/shifts/new" && r.Method == http.MethodGet:
		h.addForm(w, r, loc, render.ShiftEditView{Week: r.URL.Query().Get("week")}, http.StatusOK)
	case r.URL.Path == "/timesheet/shifts/new" && r.Method == http.MethodPost:
		h.add(w, r, acct, loc)
	case r.PathValue("id") != "" && r.Method == http.MethodGet:
		h.edit(w, r, loc, nil, http.StatusOK)
	case r.PathValue("id") != "" && r.Method == http.MethodPost:
		h.save(w, r, acct, loc)
	default:
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
	}
}

// weekOf parses ?week= (any date in the week) or uses this week.
func (h *ShiftReviewHandler) weekOf(value string, loc *time.Location) time.Time {
	day := h.Now().In(loc)
	if d, err := time.ParseInLocation(time.DateOnly, value, loc); err == nil {
		day = d
	}
	return services.WeekStart(day, loc)
}

func shiftWhen(t time.Time, loc *time.Location) string {
	return t.In(loc).Format("Mon Jan 2, 3:04 PM")
}

func reviewURL(week string, notice string) string {
	q := url.Values{}
	if week != "" {
		q.Set("week", week)
	}
	if notice != "" {
		q.Set("saved", notice)
	}
	return "/timesheet/review?" + q.Encode()
}

func (h *ShiftReviewHandler) list(w http.ResponseWriter, r *http.Request, loc *time.Location) {
	start := h.weekOf(r.URL.Query().Get("week"), loc)
	v := render.ShiftReviewView{
		Range:    weekRange(start),
		Week:     start.Format(time.DateOnly),
		PrevWeek: start.AddDate(0, 0, -7).Format(time.DateOnly),
		NextWeek: start.AddDate(0, 0, 7).Format(time.DateOnly),
		Timezone: loc.String(),
		Notice:   shiftNotices[r.URL.Query().Get("saved")],
	}
	end := config.BusinessDayStart(config.BusinessDate(start, loc).AddDate(0, 0, 7), loc)
	entries, err := h.Clock.Shifts(r.Context(), workspaceID(r), start, end)
	if err != nil {
		log.Println("❌ Shift review error:", err)
		v.Unavailable = true
	}
	now := h.Now()
	issues := services.ShiftIssues(entries, now)
	for _, e := range entries {
		row := render.ShiftRowView{
			ID: e.ID, Version: e.Version, Name: e.StaffName, In: shiftWhen(e.ClockIn, loc),
			Hours: hours(e.Duration(now)), Open: e.Open(), Reviewed: e.Reviewed, Issues: issues[e.ID],
		}
		if e.ClockOut != nil {
			row.Out = shiftWhen(*e.ClockOut, loc)
		}
		if (row.Open && len(row.Issues) > 0) || (!row.Open && !row.Reviewed) {
			v.NeedsReview++
		}
		v.Rows = append(v.Rows, row)
	}
	h.Renderer.OK(w, "timesheet_review", &render.RenderData{
		Account: accountFor(r), Title: "Review hours", Description: "Check shifts before payroll prep",
		Page: "timesheet", ShiftReview: v,
	})
}

func (h *ShiftReviewHandler) entryID(r *http.Request) int {
	id, _ := strconv.Atoi(r.PathValue("id"))
	return id
}

// edit shows a shift's correction form and history. form carries the
// submitted values back after an error.
func (h *ShiftReviewHandler) edit(w http.ResponseWriter, r *http.Request, loc *time.Location, form *render.ShiftEditView, status int) {
	e, changes, err := repository.ShiftForReview(r.Context(), h.DB, workspaceID(r), h.entryID(r))
	if errors.Is(err, repository.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		log.Println("❌ Shift load error:", err)
		http.Error(w, "This shift is unavailable right now. Please try again.", http.StatusInternalServerError)
		return
	}
	v := render.ShiftEditView{
		ID: e.ID, Version: e.Version, Name: e.StaffName, Open: e.Open(), Reviewed: e.Reviewed,
		Timezone: loc.String(), Week: services.WeekStart(e.ClockIn.In(loc), loc).Format(time.DateOnly),
		In: e.ClockIn.In(loc).Format(formTime),
	}
	if e.ClockOut != nil {
		v.Out = e.ClockOut.In(loc).Format(formTime)
	}
	span := func(in *time.Time, out *time.Time) string {
		if in == nil {
			return ""
		}
		s := shiftWhen(*in, loc) + " – "
		if out == nil {
			return s + "still clocked in"
		}
		return s + shiftWhen(*out, loc)
	}
	for _, c := range changes {
		cv := render.ShiftChangeView{Reason: c.Reason, Who: c.ActorEmail, When: shiftWhen(c.At, loc)}
		newIn := c.NewClockIn
		switch c.Kind {
		case domain.ShiftAdded:
			cv.What = "Added: " + span(&newIn, c.NewClockOut)
		case domain.ShiftCorrected:
			cv.What = "Corrected: " + span(c.OldClockIn, c.OldClockOut) + " → " + span(&newIn, c.NewClockOut)
			if v.Original == "" {
				v.Original = span(c.OldClockIn, c.OldClockOut)
			}
		case domain.ShiftReviewed:
			cv.What = "Reviewed: " + span(&newIn, c.NewClockOut)
		}
		v.Changes = append(v.Changes, cv)
	}
	if form != nil {
		v.In, v.Out, v.Reason, v.Error = form.In, form.Out, form.Reason, form.Error
	}
	h.Renderer.RenderStatus(w, status, "shift_edit", &render.RenderData{
		Account: accountFor(r), Title: "Correct shift", Description: "Fix a shift's times with a reason",
		Page: "timesheet", ShiftEdit: v,
	})
}

func (h *ShiftReviewHandler) save(w http.ResponseWriter, r *http.Request, acct domain.Account, loc *time.Location) {
	id := h.entryID(r)
	version, _ := strconv.Atoi(r.PostFormValue("version"))
	by := repository.ShiftActor{UserID: acct.User.ID, Email: acct.User.Email}
	week := r.PostFormValue("week")

	if r.PostFormValue("action") == "review" {
		err := repository.MarkShiftReviewed(r.Context(), h.DB, workspaceID(r), id, version, by)
		switch {
		case errors.Is(err, repository.ErrNotFound):
			http.NotFound(w, r)
		case errors.Is(err, repository.ErrShiftOverlap):
			h.edit(w, r, loc, &render.ShiftEditView{Error: "This shift overlaps another shift for the same person. Correct the times first."}, http.StatusConflict)
		case errors.Is(err, repository.ErrShiftChanged), errors.Is(err, repository.ErrShiftOpen):
			// Show the latest times instead of approving ones the manager didn't see.
			h.edit(w, r, loc, &render.ShiftEditView{Error: "This shift changed or is still open. Check the latest times below."}, http.StatusConflict)
		case err != nil:
			log.Println("❌ Shift review error:", err)
			http.Error(w, "The shift could not be marked reviewed. Please try again.", http.StatusInternalServerError)
		default:
			http.Redirect(w, r, reviewURL(week, "reviewed"), http.StatusSeeOther)
		}
		return
	}

	form := render.ShiftEditView{In: r.PostFormValue("clock_in"), Out: r.PostFormValue("clock_out"), Reason: r.PostFormValue("reason")}
	fail := func(status int, msg string) {
		form.Error = msg
		h.edit(w, r, loc, &form, status)
	}
	in, out, err := parseShiftTimes(form.In, form.Out, loc)
	if err != nil {
		fail(http.StatusBadRequest, err.Error())
		return
	}
	// The form shows no offset, so on the night clocks go back 1:30 AM can
	// mean either of two times. The stored punches say which (#1512).
	// CorrectShift refuses the change if they moved since the form opened.
	stored, _, err := repository.ShiftForReview(r.Context(), h.DB, workspaceID(r), id)
	if errors.Is(err, repository.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		log.Println("❌ Shift load error:", err)
		fail(http.StatusInternalServerError, "The shift could not be saved. Please try again.")
		return
	}
	in = matchPunch(in, stored.ClockIn, loc)
	if out != nil {
		*out = matchClockOut(in, *out, stored.ClockOut, loc)
	}
	// Leaving clock-out empty keeps an open shift open; the form only
	// offers that for a shift still in progress.
	if err := services.ValidateShift(in, out, out == nil, form.Reason, h.Now()); err != nil {
		fail(http.StatusBadRequest, err.Error())
		return
	}
	err = repository.CorrectShift(r.Context(), h.DB, workspaceID(r), id, version, in, out, form.Reason, by, loc)
	var locked *repository.ShiftInPayRunError
	switch {
	case errors.Is(err, repository.ErrNotFound):
		http.NotFound(w, r)
	case errors.As(err, &locked):
		fail(http.StatusConflict, payRunLockMessage(locked))
	case errors.Is(err, repository.ErrShiftChanged):
		fail(http.StatusConflict, "This shift changed since you opened it. Check the latest times and try again.")
	case errors.Is(err, repository.ErrShiftOverlap):
		fail(http.StatusConflict, "These times overlap another shift for the same person.")
	case errors.Is(err, repository.ErrShiftUnchanged):
		fail(http.StatusBadRequest, "The times are the same as before. Change a time, or go back and mark the shift reviewed.")
	case err != nil:
		log.Println("❌ Shift correction error:", err)
		fail(http.StatusInternalServerError, "The shift could not be saved. Please try again.")
	default:
		http.Redirect(w, r, reviewURL(week, "corrected"), http.StatusSeeOther)
	}
}

// payRunLockMessage tells a manager why hours inside a saved pay run were
// not changed, and what they can do about it.
func payRunLockMessage(e *repository.ShiftInPayRunError) string {
	period := e.PeriodStart.Format(payDay) + " – " + e.PeriodEnd.Format("Jan 2, 2006")
	if e.Paid {
		return "These hours are in the pay run for " + period + ", which is already paid, so they can't be changed. Nothing was saved."
	}
	return "These hours are in the draft pay run for " + period + ". Delete that draft on the Payroll page, change the hours, then save the pay run again. Nothing was saved."
}

// parseShiftTimes reads datetime-local values in the business time zone.
// An empty clock-out gives a nil out.
func parseShiftTimes(inValue, outValue string, loc *time.Location) (time.Time, *time.Time, error) {
	in, err := time.ParseInLocation(formTime, inValue, loc)
	if err != nil {
		return time.Time{}, nil, services.ShiftInputError("Enter the clock-in date and time.")
	}
	if outValue == "" {
		return in, nil, nil
	}
	out, err := time.ParseInLocation(formTime, outValue, loc)
	if err != nil {
		return time.Time{}, nil, services.ShiftInputError("Enter the clock-out date and time.")
	}
	return in, &out, nil
}

// matchPunch settles what a submitted time means next to the stored punch it
// replaces. A field left as the form showed it keeps the stored time, seconds
// included. When clocks go back, an hour happens twice: a time changed within
// that hour stays on the stored punch's side of the change. When the stored
// punch was outside it, nothing says which of the two times was meant, so the
// submitted one is used as it was read (the pay question is open on #1512).
func matchPunch(submitted, stored time.Time, loc *time.Location) time.Time {
	if stored.In(loc).Format(formTime) == submitted.In(loc).Format(formTime) {
		return stored
	}
	if !happensTwice(stored, loc) {
		return submitted
	}
	return onSideOf(submitted, stored, loc)
}

// onSideOf returns the submitted wall-clock time in the UTC offset in force
// at ref, or submitted itself when that is a different wall-clock time.
func onSideOf(submitted, ref time.Time, loc *time.Location) time.Time {
	_, submittedOffset := submitted.In(loc).Zone()
	_, refOffset := ref.In(loc).Zone()
	other := submitted.Add(time.Duration(submittedOffset-refOffset) * time.Second)
	if other.In(loc).Format(formTime) == submitted.In(loc).Format(formTime) {
		return other
	}
	return submitted
}

// happensTwice reports whether t's wall-clock time comes round again, because
// clocks go back within hours of it.
func happensTwice(t time.Time, loc *time.Location) bool {
	return !onSideOf(t, t.Add(-6*time.Hour), loc).Equal(t) || !onSideOf(t, t.Add(6*time.Hour), loc).Equal(t)
}

// matchClockOut settles a submitted clock-out. A shift still open has no
// stored one, so a repeated time that would come before the clock-in is the
// second of the two, the one after the change.
func matchClockOut(in, submitted time.Time, stored *time.Time, loc *time.Location) time.Time {
	if stored != nil {
		return matchPunch(submitted, *stored, loc)
	}
	if submitted.After(in) {
		return submitted
	}
	// Six hours on, the change is over; its offset gives the second time.
	return onSideOf(submitted, submitted.Add(6*time.Hour), loc)
}

func (h *ShiftReviewHandler) addForm(w http.ResponseWriter, r *http.Request, loc *time.Location, v render.ShiftEditView, status int) {
	staff, err := repository.ShiftStaff(r.Context(), h.DB, workspaceID(r))
	if err != nil {
		log.Println("❌ Shift staff error:", err)
		http.Error(w, "Staff are unavailable right now. Please try again.", http.StatusInternalServerError)
		return
	}
	for _, s := range staff {
		name := s.Name
		if s.Status != "active" {
			name += " (inactive)"
		}
		v.Staff = append(v.Staff, render.ShiftStaffOption{ID: s.ID, Name: name})
	}
	v.New, v.Timezone = true, loc.String()
	if v.Week == "" {
		v.Week = h.weekOf("", loc).Format(time.DateOnly)
	}
	h.Renderer.RenderStatus(w, status, "shift_edit", &render.RenderData{
		Account: accountFor(r), Title: "Add a missed shift", Description: "Record a shift someone forgot to punch",
		Page: "timesheet", ShiftEdit: v,
	})
}

func (h *ShiftReviewHandler) add(w http.ResponseWriter, r *http.Request, acct domain.Account, loc *time.Location) {
	staffID, _ := strconv.Atoi(r.PostFormValue("staff"))
	v := render.ShiftEditView{
		StaffID: staffID, In: r.PostFormValue("clock_in"), Out: r.PostFormValue("clock_out"),
		Reason: r.PostFormValue("reason"), Week: r.PostFormValue("week"),
	}
	fail := func(status int, msg string) {
		v.Error = msg
		h.addForm(w, r, loc, v, status)
	}
	if staffID <= 0 {
		fail(http.StatusBadRequest, "Choose who the shift is for.")
		return
	}
	in, out, err := parseShiftTimes(v.In, v.Out, loc)
	if err == nil {
		err = services.ValidateShift(in, out, false, v.Reason, h.Now())
	}
	if err != nil {
		fail(http.StatusBadRequest, err.Error())
		return
	}
	by := repository.ShiftActor{UserID: acct.User.ID, Email: acct.User.Email}
	_, err = repository.AddMissedShift(r.Context(), h.DB, workspaceID(r), staffID, in, *out, v.Reason, by, loc)
	var locked *repository.ShiftInPayRunError
	switch {
	case errors.Is(err, repository.ErrNotFound):
		fail(http.StatusBadRequest, "Choose who the shift is for.")
	case errors.As(err, &locked):
		fail(http.StatusConflict, payRunLockMessage(locked))
	case errors.Is(err, repository.ErrShiftOverlap):
		fail(http.StatusConflict, "This shift overlaps one already recorded for this person, so it was not added again.")
	case err != nil:
		log.Println("❌ Add shift error:", err)
		fail(http.StatusInternalServerError, "The shift could not be added. Please try again.")
	default:
		week := services.WeekStart(in, loc).Format(time.DateOnly)
		http.Redirect(w, r, reviewURL(week, "added"), http.StatusSeeOther)
	}
}
