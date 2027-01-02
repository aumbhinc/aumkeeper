package handlers

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"aumkeeper/internal/config"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/services"
)

// ScheduleHandler serves the staff schedule: a week of shifts that owners
// and admins plan and publish, and staff read.
type ScheduleHandler struct {
	Renderer *render.Renderer
	Schedule *services.ScheduleService
	Staff    *services.StaffService
	Location *time.Location
	Routines *services.RoutineService // nil: published weeks are not checked against routines
	// Contact reads the business's saved address and phone for the printed
	// schedule. nil: the name prints alone.
	Contact func(ctx context.Context, workspaceID int) (address, phone string, err error)
}

func NewScheduleHandler(r *render.Renderer, s *services.ScheduleService, staff *services.StaffService, loc *time.Location) *ScheduleHandler {
	if loc == nil {
		loc = time.UTC
	}
	return &ScheduleHandler{Renderer: r, Schedule: s, Staff: staff, Location: loc}
}

// letterhead heads the printed week and the PDF. A failed read leaves out
// the contact line rather than the schedule.
func (h *ScheduleHandler) letterhead(r *http.Request) render.ScheduleLetterhead {
	head := render.ScheduleLetterhead{Name: accountFor(r).WorkspaceName}
	if h.Contact == nil {
		return head
	}
	address, phone, err := h.Contact(r.Context(), workspaceID(r))
	if err != nil {
		log.Println("❌ schedule letterhead:", err)
		return head
	}
	var parts []string
	for _, line := range strings.Split(address+"\n"+phone, "\n") {
		if line = strings.Trim(strings.Join(strings.Fields(line), " "), ", "); line != "" {
			parts = append(parts, line)
		}
	}
	head.Contact = strings.Join(parts, " · ")
	return head
}

var scheduleNotices = map[string]string{
	"added":     "Shift added. It's a draft until you publish the week.",
	"updated":   "Shift updated. Publish the week so your team sees the change.",
	"saved":     "Shift updated. Your team can see it now.",
	"deleted":   "Shift deleted.",
	"published": "Schedule published. Your team can see it now.",
	"rules":     "Open hours and rules saved. This week is checked against them.",
	"nothing":   "Everything this week is already published.",
	"copied":    "Last week's shifts were copied as drafts.",
	"nocopy":    "There was nothing new to copy from last week.",
}

// repeatErrors are shown inside the repeat form.
var repeatErrors = map[string]string{
	"days":  "Choose at least one other day.",
	"date":  "One of those dates isn't a date. Choose it again.",
	"limit": "Choose up to 62 days at a time.",
}

var scheduleErrors = map[string]string{
	"missing":        "That shift was not found.",
	"failed":         "That didn't work. Please try again.",
	"forbidden":      "Only owners and admins can change the schedule.",
	"blocked":        "Fix the problems below before publishing. Nothing was published.",
	"unacknowledged": "Confirm each warning below, or fix it, before publishing. Nothing was published.",
	"norepeat":       "There are no shifts on that day to repeat.",
}

// shiftClock is "9am" or "5:30pm".
func shiftClock(t time.Time) string {
	if t.Minute() == 0 {
		return strings.ToLower(t.Format("3pm"))
	}
	return strings.ToLower(t.Format("3:04pm"))
}

func shiftHours(h float64) string {
	if h == float64(int(h)) {
		return strconv.Itoa(int(h))
	}
	return strconv.FormatFloat(h, 'f', 1, 64)
}

func shiftChip(sh domain.Shift, loc *time.Location) render.ShiftChip {
	s, e := sh.Start.In(loc), sh.End.In(loc)
	return render.ShiftChip{ID: sh.ID, StaffID: sh.StaffID, StaffName: sh.StaffName,
		Time: shiftClock(s) + " – " + shiftClock(e), Start: shiftClock(s), End: shiftClock(e), Day: s.Format("Mon, Jan 2"), Hours: shiftHours(sh.Hours()),
		Position: sh.Position, Notes: sh.Notes, Draft: !sh.Published}
}

func (h *ScheduleHandler) loc(r *http.Request) *time.Location {
	return config.BusinessLocation(r.Context(), h.Location)
}

func (h *ScheduleHandler) week(r *http.Request) time.Time {
	loc := h.loc(r)
	day := time.Now().In(loc)
	if q := r.FormValue("week"); q != "" {
		if d, err := time.ParseInLocation(time.DateOnly, q, loc); err == nil {
			day = d
		}
	}
	return services.WeekStart(day, loc)
}

func (h *ScheduleHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if h.Schedule == nil || h.Staff == nil {
		http.Error(w, "The schedule is unavailable right now.", http.StatusServiceUnavailable)
		return
	}
	if r.Method == http.MethodPost {
		r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
		if err := r.ParseForm(); err != nil {
			http.Error(w, "Invalid form submission.", http.StatusBadRequest)
			return
		}
		if !canManage(r) {
			http.Redirect(w, r, "/schedule?err=forbidden", http.StatusSeeOther)
			return
		}
	}
	start := h.week(r)
	back := "/schedule?week=" + start.Format(time.DateOnly)
	id, _ := strconv.Atoi(r.PathValue("id"))
	switch r.Pattern {
	case "GET /schedule":
		switch r.URL.Query().Get("format") {
		case "pdf":
			h.downloadSchedule(w, r, start)
			return
		case "csv":
			h.downloadScheduleCSV(w, r, start)
			return
		}
		h.show(w, r, start, http.StatusOK, nil, nil)
	case "GET /schedule/rules", "POST /schedule/rules":
		h.rules(w, r)
	case "POST /schedule/shifts":
		h.save(w, r, start, 0)
	case "GET /schedule/shifts/{id}/edit":
		h.edit(w, r, id)
	case "POST /schedule/shifts/{id}/edit":
		h.save(w, r, start, id)
	case "POST /schedule/shifts/{id}/delete":
		err := h.Schedule.Delete(r.Context(), workspaceID(r), id)
		h.after(w, r, back, err, "deleted")
	case "POST /schedule/publish":
		acct, _ := AccountFrom(r.Context())
		res, err := h.Schedule.Publish(r.Context(), workspaceID(r), start, h.loc(r), r.Form["ack"], acct.User.ID, acct.User.Email)
		switch {
		case errors.Is(err, services.ErrScheduleBlocked):
			http.Redirect(w, r, back+"&err=blocked#coverage", http.StatusSeeOther)
		case errors.Is(err, services.ErrScheduleUnacknowledged):
			http.Redirect(w, r, back+"&err=unacknowledged#coverage", http.StatusSeeOther)
		default:
			h.after(w, r, back, err, map[bool]string{true: "published", false: "nothing"}[res.Published > 0])
		}
	case "POST /schedule/copy":
		acct, _ := AccountFrom(r.Context())
		n, err := h.Schedule.CopyPrevious(r.Context(), workspaceID(r), start, h.loc(r), acct.User.ID)
		h.after(w, r, back, err, map[bool]string{true: "copied", false: "nocopy"}[n > 0])
	case "POST /schedule/repeat":
		h.repeat(w, r, back)
	case "POST /schedule/repeat/{batch}/undo":
		batch, _ := strconv.Atoi(r.PathValue("batch"))
		removed, kept, err := h.Schedule.UndoRepeat(r.Context(), workspaceID(r), batch)
		if err != nil {
			h.after(w, r, back, err, "")
			return
		}
		http.Redirect(w, r, fmt.Sprintf("%s&undone=%d-%d", back, removed, kept), http.StatusSeeOther)
	default:
		http.NotFound(w, r)
	}
}

func (h *ScheduleHandler) after(w http.ResponseWriter, r *http.Request, back string, err error, msg string) {
	switch {
	case err == nil:
		http.Redirect(w, r, back+"&msg="+msg, http.StatusSeeOther)
	case errors.Is(err, services.ErrShiftNotFound):
		http.Redirect(w, r, back+"&err=missing", http.StatusSeeOther)
	default:
		log.Println("❌ schedule:", err)
		http.Redirect(w, r, back+"&err=failed", http.StatusSeeOther)
	}
}

func (h *ScheduleHandler) staffPay(r *http.Request) ([]services.StaffPay, error) {
	return h.Schedule.Team(r.Context(), workspaceID(r))
}

func (h *ScheduleHandler) show(w http.ResponseWriter, r *http.Request, start time.Time, status int, form *render.ShiftForm, errs map[string]string) {
	loc := h.loc(r)
	v := &render.ScheduleView{CanEdit: canManage(r), Errors: errs}
	q := r.URL.Query()
	v.Notice, v.Error = scheduleNotices[q.Get("msg")], scheduleErrors[q.Get("err")]
	if n := listNotice(r, services.ListShifts); n != "" {
		v.Notice = n + " They are drafts until you publish the week."
	}
	if v.CanEdit {
		h.repeatNotice(r, v, loc)
	}
	if len(errs) > 0 {
		v.Error = "Please fix the highlighted fields."
	}
	end := start.AddDate(0, 0, 6)
	if start.Month() == end.Month() {
		v.WeekLabel = start.Format("Jan 2") + " – " + end.Format("2, 2006")
	} else {
		v.WeekLabel = start.Format("Jan 2") + " – " + end.Format("Jan 2, 2006")
	}
	v.Week, v.PrevWeek, v.NextWeek = start.Format(time.DateOnly), start.AddDate(0, 0, -7).Format(time.DateOnly), start.AddDate(0, 0, 7).Format(time.DateOnly)
	v.Letterhead = h.letterhead(r)
	v.IsThisWeek = services.WeekStart(time.Now().In(loc), loc).Equal(start)

	staff, err := h.staffPay(r)
	var wk services.WeekSchedule
	if err == nil {
		wk, err = h.Schedule.Week(r.Context(), workspaceID(r), start, loc, staff, !v.CanEdit)
	}
	if err != nil {
		log.Println("❌ schedule week:", err)
		v.Unavailable = true
	}
	for _, s := range staff {
		if s.Active {
			v.Staff = append(v.Staff, render.Option{Value: strconv.Itoa(s.ID), Label: s.Name})
		}
	}
	for i, d := range wk.Days {
		var hours float64
		for _, sh := range d.Shifts {
			hours += sh.Hours()
		}
		v.Days[i] = render.ScheduleDayHead{Name: d.Date.Format("Mon"), Num: d.Date.Format("2"), Date: d.Date.Format(time.DateOnly),
			Long: d.Date.Format("Monday, Jan 2"), IsToday: d.IsToday}
		if hours > 0 {
			v.Days[i].Hours = shiftHours(hours) + "h"
		}
		list := render.ScheduleDayList{Head: v.Days[i]}
		for _, sh := range d.Shifts {
			list.Shifts = append(list.Shifts, shiftChip(sh, loc))
		}
		v.DayList = append(v.DayList, list)
	}
	symbol := businessCurrency(r).Symbol
	for _, row := range wk.Rows {
		rv := render.ScheduleRowView{StaffID: row.StaffID, Name: row.Name, Hours: shiftHours(row.Hours) + "h", Overlap: row.Overlap}
		if row.Cost > 0 && payAllowed(r) { // pay is for owners and admins only
			rv.Cost = fmt.Sprintf("%s%.0f", symbol, row.Cost)
		}
		for i, cell := range row.Days {
			for _, sh := range cell {
				rv.Cells[i] = append(rv.Cells[i], shiftChip(sh, loc))
			}
		}
		v.Rows = append(v.Rows, rv)
	}
	v.Hours = shiftHours(wk.Hours)
	v.Cost, v.ShowCost = fmt.Sprintf("%s%.0f", symbol, wk.Cost), payAllowed(r) && wk.Cost > 0
	v.Drafts, v.Shifts = wk.Drafts, wk.Shifts
	if v.CanEdit && !v.Unavailable {
		h.coverage(r, v, start, loc)
		h.routineFit(r, v, start, loc)
	}
	if v.CanEdit && !v.Unavailable && form == nil && (q.Get("repeat") != "" || q.Get("repeat_shift") != "") {
		h.repeatForm(r, v, start, loc)
	}
	v.OpenSheet = v.CanEdit && v.Repeat == nil && (form != nil || q.Get("date") != "" || q.Get("staff") != "")
	if form != nil {
		v.Form = *form
	} else {
		v.Form = render.ShiftForm{StaffID: q.Get("staff"), Date: q.Get("date"), Start: "09:00", End: "17:00"}
		if v.Form.Date == "" {
			today := time.Now().In(loc)
			if today.Before(start) || !today.Before(start.AddDate(0, 0, 7)) {
				today = start
			}
			v.Form.Date = today.Format(time.DateOnly)
		}
	}
	w.Header().Set("Cache-Control", "private, no-store")
	h.Renderer.RenderStatus(w, status, "schedule", &render.RenderData{Title: "Schedule", Page: "schedule", Account: accountFor(r), Schedule: v})
}

func (h *ScheduleHandler) edit(w http.ResponseWriter, r *http.Request, id int) {
	if !canManage(r) {
		http.Redirect(w, r, "/schedule?err=forbidden", http.StatusSeeOther)
		return
	}
	sh, err := h.Schedule.Get(r.Context(), workspaceID(r), id)
	if err != nil {
		if !errors.Is(err, services.ErrShiftNotFound) {
			log.Println("❌ edit shift:", err)
		}
		http.Redirect(w, r, "/schedule?err=missing", http.StatusSeeOther)
		return
	}
	loc := h.loc(r)
	s, e := sh.Start.In(loc), sh.End.In(loc)
	form := render.ShiftForm{EditID: sh.ID, StaffID: strconv.Itoa(sh.StaffID), Date: s.Format(time.DateOnly),
		Start: s.Format("15:04"), End: e.Format("15:04"), Position: sh.Position, Notes: sh.Notes}
	h.show(w, r, services.WeekStart(s, loc), http.StatusOK, &form, nil)
}

func (h *ScheduleHandler) save(w http.ResponseWriter, r *http.Request, start time.Time, id int) {
	f := r.PostForm
	form := render.ShiftForm{EditID: id, StaffID: f.Get("staff"), Date: f.Get("date"), Start: f.Get("start"),
		End: f.Get("end"), Position: f.Get("position"), Notes: f.Get("notes")}
	staffID, _ := strconv.Atoi(form.StaffID)
	in := services.ShiftInput{WorkspaceID: workspaceID(r), StaffID: staffID, Date: form.Date, Start: form.Start,
		End: form.End, Position: form.Position, Notes: form.Notes}
	loc := h.loc(r)
	var err error
	msg := "added"
	if id == 0 {
		acct, _ := AccountFrom(r.Context())
		_, err = h.Schedule.Add(r.Context(), in, loc, acct.User.ID)
	} else {
		var published bool
		published, err = h.Schedule.Update(r.Context(), id, in, loc)
		msg = map[bool]string{true: "saved", false: "updated"}[published]
	}
	var fe services.TaskErrors
	switch {
	case err == nil:
		wk := start
		if d, perr := time.ParseInLocation(time.DateOnly, form.Date, loc); perr == nil {
			wk = services.WeekStart(d, loc)
		}
		http.Redirect(w, r, "/schedule?week="+wk.Format(time.DateOnly)+"&msg="+msg, http.StatusSeeOther)
	case errors.As(err, &fe):
		if d, perr := time.ParseInLocation(time.DateOnly, form.Date, loc); perr == nil {
			start = services.WeekStart(d, loc)
		}
		h.show(w, r, start, http.StatusUnprocessableEntity, &form, fe)
	case errors.Is(err, services.ErrShiftNotFound):
		http.Redirect(w, r, "/schedule?err=missing", http.StatusSeeOther)
	default:
		log.Println("❌ save shift:", err)
		http.Redirect(w, r, "/schedule?err=failed", http.StatusSeeOther)
	}
}

// coverage adds the week's staffing warnings and its last publication to
// the manager's view (#429).
func (h *ScheduleHandler) coverage(r *http.Request, v *render.ScheduleView, start time.Time, loc *time.Location) {
	warnings, err := h.Schedule.CoverageWarnings(r.Context(), workspaceID(r), start, loc)
	if err != nil {
		log.Println("❌ schedule coverage:", err)
	}
	for _, w := range warnings {
		wv := render.ScheduleWarningView{Key: w.Key, Message: w.Message, Blocking: w.Blocking}
		if len(w.ShiftIDs) > 0 {
			wv.EditURL = fmt.Sprintf("/schedule/shifts/%d/edit", w.ShiftIDs[0])
		}
		if w.Suggestion != "" {
			wv.Suggestion, wv.SuggestionURL = w.Suggestion, fmt.Sprintf("/schedule/shifts/%d/edit", w.SuggestionShift)
		}
		if w.Blocking {
			v.Blocking++
		}
		v.Warnings = append(v.Warnings, wv)
	}
	if rules, err := h.Schedule.Rules(r.Context(), workspaceID(r)); err != nil {
		log.Println("❌ schedule rules:", err)
	} else {
		v.AskHours = !rules.Saved && v.Shifts > 0
	}
	last, err := h.Schedule.LastPublication(r.Context(), workspaceID(r), start)
	if err != nil {
		log.Println("❌ schedule publication:", err)
	}
	if last != nil {
		p := last.PublishedAt.In(loc)
		v.LastPublished = fmt.Sprintf("Published %s at %s by %s: %d shift%s.", p.Format("Mon, Jan 2"),
			strings.ToLower(p.Format("3:04pm")), last.ActorEmail, last.Shifts, map[bool]string{true: "", false: "s"}[last.Shifts == 1])
		v.PublishedAcknowledged = last.Acknowledged
	}
}

// repeat copies a day's shifts, or one shift, onto the chosen days as
// drafts (#1738), then shows the week with what was added and an undo.
func (h *ScheduleHandler) repeat(w http.ResponseWriter, r *http.Request, back string) {
	f := r.PostForm
	shiftID, _ := strconv.Atoi(f.Get("shift"))
	in := services.RepeatInput{WorkspaceID: workspaceID(r), Day: f.Get("day"), ShiftID: shiftID, To: f["to"]}
	acct, _ := AccountFrom(r.Context())
	res, err := h.Schedule.Repeat(r.Context(), in, h.loc(r), acct.User.ID)
	// A problem with the chosen days goes back to the form, which says
	// what to fix.
	again := back + "&repeat=" + url.QueryEscape(in.Day)
	if shiftID > 0 {
		again = back + "&repeat_shift=" + strconv.Itoa(shiftID)
	}
	switch {
	case err == nil:
		http.Redirect(w, r, fmt.Sprintf("%s&repeated=%d-%d", back, res.Batch, res.Skipped), http.StatusSeeOther)
	case errors.Is(err, services.ErrRepeatNoDays):
		http.Redirect(w, r, again+"&rerr=days", http.StatusSeeOther)
	case errors.Is(err, services.ErrRepeatBadDate):
		http.Redirect(w, r, again+"&rerr=date", http.StatusSeeOther)
	case errors.Is(err, services.ErrRepeatTooManyDays):
		http.Redirect(w, r, again+"&rerr=limit", http.StatusSeeOther)
	case errors.Is(err, services.ErrNothingToRepeat):
		http.Redirect(w, r, back+"&err=norepeat", http.StatusSeeOther)
	default:
		h.after(w, r, back, err, "")
	}
}

// counts reads "3-24-1" style numbers from a redirect, or nil if they are
// not n whole numbers in a sensible range.
func counts(v string, n int) []int {
	parts := strings.Split(v, "-")
	if len(parts) != n {
		return nil
	}
	out := make([]int, n)
	for i, p := range parts {
		x, err := strconv.Atoi(p)
		if err != nil || x < 0 || x > 1_000_000_000 {
			return nil
		}
		out[i] = x
	}
	return out
}

func shiftsLabel(n int) string {
	if n == 1 {
		return "1 shift"
	}
	return strconv.Itoa(n) + " shifts"
}

// repeatNotice says what a repeat or its undo did. What was added is read
// from the schedule itself, so the notice never claims more than is there.
func (h *ScheduleHandler) repeatNotice(r *http.Request, v *render.ScheduleView, loc *time.Location) {
	q := r.URL.Query()
	if c := counts(q.Get("undone"), 2); c != nil {
		removed, kept := c[0], c[1]
		switch {
		case removed == 0 && kept == 0:
			v.Notice = "There was nothing left to undo."
		case removed == 0:
			v.Notice = "Nothing was removed: " + shiftsLabel(kept) + " from that repeat " +
				map[bool]string{true: "was", false: "were"}[kept == 1] + " changed or published since, so " +
				map[bool]string{true: "it stays", false: "they stay"}[kept == 1] + "."
		default:
			v.Notice = "Undone: " + shiftsLabel(removed) + " removed."
			if kept > 0 {
				v.Notice += " " + shiftsLabel(kept) + " stayed, because " +
					map[bool]string{true: "it was", false: "they were"}[kept == 1] + " changed or published since."
			}
		}
		return
	}
	c := counts(q.Get("repeated"), 2)
	if c == nil {
		return
	}
	batch, skipped := c[0], c[1]
	added, err := h.Schedule.Repeated(r.Context(), workspaceID(r), batch)
	if err != nil {
		log.Println("❌ schedule repeat notice:", err)
		return
	}
	if len(added) == 0 {
		if batch == 0 && skipped > 0 {
			v.Notice = "Nothing was added. On the days you chose, each person already works at that time or is no longer on the team."
		}
		return
	}
	var hours float64
	days := map[string]bool{}
	drafts := 0
	for _, sh := range added {
		hours += sh.Hours()
		days[sh.Start.In(loc).Format(time.DateOnly)] = true
		if !sh.Published {
			drafts++
		}
	}
	on := fmt.Sprintf("on %d day%s: %s hours.", len(days), map[bool]string{true: "", false: "s"}[len(days) == 1], shiftHours(hours))
	switch {
	case drafts == len(added):
		v.Notice = "Added " + shiftsLabel(len(added)) + " as drafts " + on + " Your team sees nothing until you publish."
	case drafts == 0: // opened again later: say what is true now
		v.Notice = "Added " + shiftsLabel(len(added)) + " " + on + " They have been published since."
	default:
		v.Notice = fmt.Sprintf("Added %s %s %d still not published.", shiftsLabel(len(added)), on, drafts)
	}
	if skipped > 0 {
		v.Notice += " " + shiftsLabel(skipped) + map[bool]string{true: " was", false: " were"}[skipped == 1] +
			" left out, because the person already works then or is no longer on the team."
	}
	if drafts > 0 {
		v.UndoRepeat = batch
	}
}

// repeatForm fills the form for repeating a day (?repeat=2026-12-21) or
// one shift (?repeat_shift=12) on other days of the week on screen.
func (h *ScheduleHandler) repeatForm(r *http.Request, v *render.ScheduleView, start time.Time, loc *time.Location) {
	q := r.URL.Query()
	shiftID, _ := strconv.Atoi(q.Get("repeat_shift"))
	plan, err := h.Schedule.PlanRepeat(r.Context(), workspaceID(r), q.Get("repeat"), shiftID, start, loc)
	switch {
	case errors.Is(err, services.ErrShiftNotFound):
		v.Error = scheduleErrors["missing"]
		return
	case errors.Is(err, services.ErrNothingToRepeat):
		v.Error = scheduleErrors["norepeat"]
		return
	case err != nil:
		log.Println("❌ schedule repeat form:", err)
		v.Error = scheduleErrors["failed"]
		return
	}
	rv := &render.ScheduleRepeatView{ShiftID: shiftID, Error: repeatErrors[q.Get("rerr")],
		Summary: shiftsLabel(len(plan.Source)) + ", " + shiftHours(plan.Hours) + " hours"}
	if shiftID == 0 {
		rv.Day = plan.From.Format(time.DateOnly)
		rv.Title = "Repeat " + plan.From.Format("Monday, Jan 2")
	} else {
		rv.Title = "Repeat this shift"
	}
	for _, sh := range plan.Source {
		rv.Shifts = append(rv.Shifts, shiftChip(sh, loc))
	}
	prev := ""
	for _, d := range plan.Days {
		date := d.Date.Format(time.DateOnly)
		day := render.ScheduleRepeatDay{Date: date, Long: d.Date.Format("Monday, Jan 2"),
			Weekend: d.Date.Weekday() == time.Saturday || d.Date.Weekday() == time.Sunday,
			Adds:    d.Adds, Hours: strconv.FormatFloat(d.Hours, 'f', 2, 64),
			AfterAdds: d.AfterAdds, AfterHours: strconv.FormatFloat(d.AfterHours, 'f', 2, 64)}
		if prev == d.Date.AddDate(0, 0, -1).Format(time.DateOnly) {
			day.Prev = prev
		}
		prev = date
		// What is there now, then what would be left out and why.
		var notes []string
		switch {
		case d.Adds == 0:
			notes = append(notes, "Nothing to add")
		case d.Already > 0:
			notes = append(notes, shiftsLabel(d.Already)+" already")
		case d.Busy+d.Gone == 0:
			notes = append(notes, "Empty now")
		}
		if d.Busy > 0 {
			notes = append(notes, strconv.Itoa(d.Busy)+" left out, already working then")
		}
		if d.Gone > 0 {
			notes = append(notes, strconv.Itoa(d.Gone)+" left out, no longer on the team")
		}
		day.Note = strings.Join(notes, "; ")
		rv.Days = append(rv.Days, day)
	}
	v.Repeat = rv
}
