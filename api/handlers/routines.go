package handlers

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"aumkeeper/internal/config"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/routines"
	"aumkeeper/internal/services"
)

const (
	maxRoundBody = 17 << 20 // one photo and a form
	maxCSVBody   = 1 << 20
)

// RoutinesHandler serves setup and reports for owners and admins, and
// rounds for whoever is on shift.
type RoutinesHandler struct {
	Renderer *render.Renderer
	Service  *services.RoutineService // nil without a database
	Staff    *services.StaffService
	Location *time.Location
	Results  *services.ResultsService // nil: no before-and-after page
}

func NewRoutinesHandler(r *render.Renderer, s *services.RoutineService, staff *services.StaffService, loc *time.Location) *RoutinesHandler {
	if loc == nil {
		loc = time.UTC
	}
	return &RoutinesHandler{Renderer: r, Service: s, Staff: staff, Location: loc}
}

func (h *RoutinesHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if h.Service == nil {
		if r.URL.Path == "/routines" && r.Method != http.MethodPost {
			h.page(w, r, http.StatusOK, render.RoutinesView{Unavailable: true})
			return
		}
		serviceUnavailable(w, r)
		return
	}
	acct, _ := AccountFrom(r.Context())
	if strings.HasPrefix(r.URL.Path, "/routines") && !acct.CanManageTeam() {
		if r.Method == http.MethodPost {
			http.Error(w, "Only owners and admins can change routines.", http.StatusForbidden)
			return
		}
		http.Redirect(w, r, "/myday", http.StatusSeeOther)
		return
	}
	if r.Method == http.MethodPost {
		limit := int64(64 << 10)
		switch r.Pattern {
		case "POST /rounds/{id}/done":
			limit = maxRoundBody
		case "POST /routines/import":
			limit = maxCSVBody
		}
		r.Body = http.MaxBytesReader(w, r.Body, limit)
	}
	switch r.Pattern {
	case "GET /routines":
		h.show(w, r, acct, http.StatusOK, render.RoutinesView{})
	case "GET /routines/report":
		h.report(w, r, acct)
	case "GET /routines/workload":
		h.workload(w, r, acct)
	case "GET /routines/results":
		h.results(w, r, acct)
	case "GET /routines/week":
		h.week(w, r, acct)
	case "GET /routines/own.csv":
		h.exportOwn(w, r, acct)
	case "POST /routines/site":
		_ = r.ParseForm()
		h.after(w, r, acct, h.Service.SaveSite(r.Context(), acct, r.PostFormValue("place"), r.PostFormValue("night"), r.PostForm["has"]), "site")
	case "GET /routines/{id}/edit", "POST /routines/{id}/edit":
		h.edit(w, r, acct)
	case "POST /routines/settings":
		err := h.Service.SaveSettings(r.Context(), acct, r.PostFormValue("shifts"), r.PostFormValue("open"), r.PostFormValue("close"), r.PostFormValue("cook") == "1")
		if err != nil {
			h.fail(w, r, acct, err, render.RoutinesView{Shifts: r.PostFormValue("shifts"), Open: r.PostFormValue("open"), Close: r.PostFormValue("close"), Cook: true})
			return
		}
		h.back(w, r, "settings")
	case "POST /routines/stage":
		_, err := h.Service.StagePackage(r.Context(), acct, r.PostFormValue("package"))
		h.after(w, r, acct, err, "staged")
	case "POST /routines/import":
		h.importCSV(w, r, acct)
	case "POST /routines/approve":
		upTo, _ := strconv.Atoi(r.PostFormValue("up_to"))
		_, err := h.Service.Approve(r.Context(), acct, upTo, r.PostFormValue("seen"))
		h.after(w, r, acct, err, "approved")
	case "POST /routines/discard":
		h.after(w, r, acct, h.Service.DiscardDrafts(r.Context(), acct), "discarded")
	case "POST /routines/estimates":
		h.after(w, r, acct, h.Service.ConfirmEstimates(r.Context(), acct, r.PostFormValue("seen")), "confirmed")
	case "POST /routines/{id}/status":
		id, _ := strconv.Atoi(r.PathValue("id"))
		status := r.PostFormValue("status")
		h.after(w, r, acct, h.Service.SetStatus(r.Context(), acct, id, status, r.PostFormValue("sure") == "1"), status)
	case "GET /rounds/{id}":
		h.round(w, r, acct, http.StatusOK, nil, "")
	case "GET /rounds/{id}/photo":
		h.photo(w, r, acct)
	case "POST /rounds/{id}/done":
		h.finish(w, r, acct)
	case "POST /rounds/{id}/check":
		h.check(w, r, acct)
	case "POST /rounds/report":
		h.reportEvent(w, r, acct)
	default:
		http.NotFound(w, r)
	}
}

var routineNotices = map[string]string{
	"settings":  "Saved. Your routines use these times from now on.",
	"site":      "Saved. Sets you prepare from now on fit this store.",
	"staged":    "Ready to review. Nothing runs until the owner turns it on.",
	"approved":  "Your routines are on. The first rounds appear in My Day when they come due.",
	"discarded": "The routines waiting for approval were removed.",
	"confirmed": "Confirmed. These answers are yours now.",
	"active":    "Routine turned on. It starts with its next time.",
	"paused":    "Routine paused. Its past rounds are kept.",
	"removed":   "Routine removed. Its past rounds are kept.",
	"edited":    "Routine saved.",
}

func (h *RoutinesHandler) back(w http.ResponseWriter, r *http.Request, msg string) {
	http.Redirect(w, r, "/routines?msg="+msg, http.StatusSeeOther)
}

func (h *RoutinesHandler) after(w http.ResponseWriter, r *http.Request, acct domain.Account, err error, msg string) {
	if err != nil {
		h.fail(w, r, acct, err, render.RoutinesView{})
		return
	}
	h.back(w, r, msg)
}

// routineProblem is what to tell the person, or "" for a fault of ours.
func routineProblem(err error) string {
	var re services.RoutineError
	if errors.As(err, &re) {
		return string(re)
	}
	for _, known := range []error{services.ErrRoutineMissing, services.ErrRoundMissing, services.ErrRoundClosed, services.ErrRoundNotYours,
		services.ErrOwnerApproves, services.ErrNothingToApprove, services.ErrNoEventRoutine, services.ErrReportText} {
		if errors.Is(err, known) {
			return sentence(known.Error())
		}
	}
	if errors.Is(err, routines.ErrNoPackage) || errors.Is(err, services.ErrInvalidInput) {
		return "Choose one of the options on this page."
	}
	return ""
}

func (h *RoutinesHandler) fail(w http.ResponseWriter, r *http.Request, acct domain.Account, err error, v render.RoutinesView) {
	status := http.StatusUnprocessableEntity
	if v.Error = routineProblem(err); v.Error == "" {
		log.Println("❌ routines:", err)
		v.Error, status = "That didn't work. Please try again.", http.StatusInternalServerError
	}
	h.show(w, r, acct, status, v)
}

func (h *RoutinesHandler) page(w http.ResponseWriter, r *http.Request, status int, v render.RoutinesView) {
	h.Renderer.RenderStatus(w, status, "routines", &render.RenderData{
		Title: "Routines", Description: "Work that comes back, day and night", Page: "routines", Account: accountFor(r), Routines: v,
	})
}

func (h *RoutinesHandler) show(w http.ResponseWriter, r *http.Request, acct domain.Account, status int, v render.RoutinesView) {
	setup, err := h.Service.Setup(r.Context(), acct)
	if err != nil {
		log.Println("❌ routines page:", err)
		v.Unavailable = true
		h.page(w, r, http.StatusOK, v)
		return
	}
	if v.Notice = routineNotices[r.URL.Query().Get("msg")]; v.Error != "" {
		v.Notice = ""
	}
	v.IsOwner = acct.Role == domain.RoleOwner
	if !setup.Estimated.IsZero() {
		v.Estimate = &render.RoutineEstimate{
			When:  setup.Estimated.In(config.BusinessLocation(r.Context(), h.Location)).Format("January 2"),
			Lines: estimateLines(setup), Seen: setup.EstimatePrint(), CanConfirm: v.IsOwner && !acct.IsStore(),
		}
	}
	if v.Shifts+v.Open+v.Close == "" {
		var starts []string
		for _, m := range setup.Settings.ShiftStarts {
			starts = append(starts, hhmm(m))
		}
		v.Shifts = strings.Join(starts, ", ")
		if k := setup.Settings.Kitchen; k != nil {
			v.Open, v.Close = hhmm(k.From), hhmm(k.To)
		}
	}
	if len(setup.Routines) > 0 {
		v.Cover = h.nights(r, acct, setup)
	}
	v.PerDay, v.OpenRoles, v.Columns = int(math.Round(setup.PerDay)), setup.OpenRoles, services.CSVColumns
	for _, m := range setup.Missing {
		v.Missing = append(v.Missing, sentence(m.Error()))
	}
	v.Cook, v.CookConfirmed, v.NoEmails = v.Cook && oneAtNight(setup) || setup.CookStays, setup.CookConfirmed, setup.NoEmails
	now := h.Service.Now(r.Context())
	v.Ask, v.Gaps, v.Seen, v.Alone = setup.Ask, setup.Gaps, setup.DraftPrint, setup.Alone
	for _, n := range routines.Nights {
		v.Nights = append(v.Nights, render.RoutineChoice{Value: n.Key, Label: n.Name, On: setup.Site.Night() == n.Key})
	}
	if places, err := routines.Places(); err != nil {
		log.Println("❌ routine places:", err)
	} else {
		at := ""
		if n := len(setup.Site.Jurisdictions); n > 0 {
			at = setup.Site.Jurisdictions[n-1]
		}
		for _, p := range places {
			name := p.Name
			if p.Within != "" {
				name = p.Name
				for _, q := range places {
					if q.Key == p.Within {
						name = q.Name + ": " + p.Name
					}
				}
			}
			v.Places = append(v.Places, render.RoutineChoice{Value: p.Key, Label: name, On: p.Key == at})
		}
	}
	for k, name := range routines.Features {
		v.Features = append(v.Features, render.RoutineChoice{Value: k, Label: name, On: slices.Contains(setup.Site.Has, k)})
	}
	slices.SortFunc(v.Features, func(a, b render.RoutineChoice) int { return strings.Compare(a.Label, b.Label) })
	v.HasSite = len(setup.Site.Has) > 0
	for _, x := range setup.Routines {
		if services.Own(x) {
			v.OwnCount++
		}
		if x.Status == domain.RoutineDraft && x.Required() {
			v.RequiredCount++
		}
	}
	for _, c := range routines.Categories {
		var drafts, running []render.RoutineRow
		for _, x := range setup.Routines {
			if x.Category != c.Key {
				continue
			}
			row := routineRow(x, setup.Settings, now)
			if x.Status == domain.RoutineDraft {
				drafts = append(drafts, row)
				v.DraftCount++
				v.UpTo = max(v.UpTo, x.ID)
				continue
			}
			if x.Status == domain.RoutineActive {
				v.ActiveCount++
			}
			running = append(running, row)
		}
		if drafts != nil {
			v.Drafts = append(v.Drafts, render.RoutineGroup{Name: c.Name, Rows: drafts})
		}
		if running != nil {
			v.Running = append(v.Running, render.RoutineGroup{Name: c.Name, Rows: running})
		}
	}
	for _, p := range routines.Packages {
		_, list, err := routines.Load(p.Key)
		if err != nil {
			log.Println("❌ routine library:", err)
			continue
		}
		v.Packages = append(v.Packages, render.RoutinePackage{Key: p.Key, Name: p.Name, About: p.About, Count: len(list)})
	}
	if v.ActiveCount == 0 {
		v.Todo = routineSteps(setup, v)
	}
	for _, t := range v.Todo {
		if !t.Done && v.Next == nil && (!t.Look || v.DraftCount > 0 && v.ActiveCount == 0) {
			next := t
			v.Next = &next
		}
		if !t.Done && !t.Look {
			v.TodoLeft++
		}
	}
	h.page(w, r, status, v)
}

// routineSteps walks an owner from an empty page to routines that run. Each
// step is read from what is saved, so it can't be ticked by hand.
func routineSteps(s services.Setup, v render.RoutinesView) []render.RoutineStep {
	any := v.DraftCount+len(v.Running) > 0
	steps := []render.RoutineStep{
		{Name: "Save your shift times", Hint: "When each shift starts, and kitchen hours if you cook", URL: "#times", Done: len(s.Settings.ShiftStarts) > 0},
		{Name: "Say where your store is, what it has and who works at night", Hint: "This decides which rules and safety steps you get", URL: "#site", Done: v.HasSite},
		{Name: "Prepare a set", Hint: "Nothing runs yet", URL: "#add", Done: any},
		{Name: "Give people the jobs these need", Hint: "Until then those rounds go to everyone on shift", URL: "/staffs", Done: any && len(v.OpenRoles) == 0},
		{Name: "See how things are today", Hint: "Four weeks of sales, waste and hours to compare with later", URL: "/routines/results", Look: true},
		{Name: "Check that your crew can do it", Hint: "Without cutting anything a rule or safety asks for", URL: "/routines/workload", Look: true},
	}
	// Answers support entered must be confirmed before anything can be
	// turned on (#1683), so that comes first.
	if v.Estimate != nil {
		steps = append(steps, render.RoutineStep{Name: "Confirm the answers AumKeeper filled in", Hint: "Only the owner can do this", URL: "#estimates"})
	}
	return append(steps, render.RoutineStep{Name: "Read them, then turn them on", Hint: "Only the owner can do this", URL: "#review", Done: v.ActiveCount > 0})
}

func oneAtNight(s services.Setup) bool { return s.Site.Night() == routines.NightOne }

func hhmm(m int) string { return fmt.Sprintf("%02d:%02d", m/60, m%60) }

func routineRow(x domain.Routine, set routines.Settings, now time.Time) render.RoutineRow {
	row := render.RoutineRow{
		ID: x.ID, Title: x.Title, HowOften: howOften(x.Cadence), Who: capital(x.Role), Location: x.Location,
		Priority: x.Priority, PriorityLabel: priorityLabel(x.Priority), Status: x.Status, Steps: x.Steps,
		Approval: x.Approval, StartsPaused: x.StartsPaused, Source: x.Source, Confirm: x.Confirm,
		Required: x.Required(), Basis: basisLabel(x.Basis), Qualified: x.Qualified,
		CanResume: x.Status == domain.RoutinePaused, CanStop: x.Status == domain.RoutineActive,
	}
	if x.StaffName != "" {
		row.Who = x.StaffName
	}
	for _, p := range x.Proof {
		l := p.Label
		if lim := limitText(p); lim != "" {
			l += " (" + lim + ")"
		}
		row.Proof = append(row.Proof, l)
	}
	if c, err := routines.ParseCadence(x.Cadence); err == nil && x.Status == domain.RoutineActive {
		if n := c.Next(now, 1, now.Location(), set); len(n) == 1 {
			row.Next = n[0].Format("Mon, Jan 2, 3:04 PM")
		}
	}
	return row
}

// basisLabel keeps what a rule requires apart from what we recommend.
func basisLabel(b string) string {
	switch b {
	case routines.BasisLaw:
		return "Law applies"
	case routines.BasisStandard:
		return "Safety standard"
	case routines.BasisSafety:
		return "Protects people"
	}
	return "Recommended"
}

// howOften words a cadence for a person.
func howOften(spec string) string {
	c, err := routines.ParseCadence(spec)
	if err != nil {
		return spec
	}
	switch c.Unit {
	case routines.ShiftStart:
		return "At the start of every shift"
	case routines.ShiftEnd:
		return "Before every shift ends"
	case routines.OnEvent:
		return "When reported: " + eventName(c.Event)
	}
	s := c.String()
	for _, x := range [][2]string{
		{"every 1 hours", "every hour"}, {"every 1 days", "every day"}, {"every 1 weeks", "every week"}, {"every 1 months in jan", "every month"},
		{"every 3 months in jan", "every quarter"}, {"every 12 months", "every year"}, {" at " + strconv.Itoa(c.BeforeNight) + " minutes before night", ", " + strconv.Itoa(c.BeforeNight) + " minutes before the night shift"}, {" hours night", " hours during the night shift"}, {" minutes night", " minutes during the night shift"},
		{" kitchen", " while the kitchen is open"},
		{"at while the kitchen is open open", "when the kitchen opens"}, {"at while the kitchen is open close", "when the kitchen closes"},
	} {
		s = strings.Replace(s, x[0], x[1], 1)
	}
	return capital(s)
}

// capital makes a label of a phrase, with no full stop.
func capital(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

func eventName(e string) string {
	switch e {
	case "incident":
		return "robbery, theft, injury or threat"
	case "medical":
		return "medical emergency"
	case "severe_weather":
		return "storm, tornado or flood warning"
	case "hazard":
		return "something unsafe"
	case "gas_smell":
		return "smell of gas"
	case "no_water":
		return "no water, no hot water or sewage backup"
	case "illness":
		return "sick worker, or food made someone ill"
	case "delivery":
		return "dry or drinks delivery"
	case "cold_delivery":
		return "cold or frozen delivery"
	case "equipment_failure":
		return "broken equipment"
	case "inspection_visit":
		return "an inspector is here"
	}
	return strings.ReplaceAll(e, "_", " ")
}

func limitText(p routines.Proof) string {
	unit := ""
	if p.Kind == routines.ProofTemperature {
		unit = "°F"
	}
	n := func(v float64) string { return strconv.FormatFloat(v, 'f', -1, 64) + unit }
	switch {
	case p.Min != nil && p.Max != nil && *p.Min == *p.Max:
		return "should be " + n(*p.Min)
	case p.Min != nil && p.Max != nil:
		return n(*p.Min) + " to " + n(*p.Max)
	case p.Min != nil:
		return n(*p.Min) + " or more"
	case p.Max != nil:
		return n(*p.Max) + " or less"
	}
	return ""
}

func (h *RoutinesHandler) importCSV(w http.ResponseWriter, r *http.Request, acct domain.Account) {
	if err := r.ParseMultipartForm(maxCSVBody); err != nil {
		h.fail(w, r, acct, services.RoutineError("Choose a CSV file up to 1 MB."), render.RoutinesView{})
		return
	}
	defer r.MultipartForm.RemoveAll()
	f, _, err := r.FormFile("file")
	if err != nil {
		h.fail(w, r, acct, services.RoutineError("Choose a CSV file."), render.RoutinesView{})
		return
	}
	defer f.Close()
	_, err = h.Service.ImportCSV(r.Context(), acct, f)
	h.after(w, r, acct, err, "staged")
}

func (h *RoutinesHandler) edit(w http.ResponseWriter, r *http.Request, acct domain.Account) {
	id, _ := strconv.Atoi(r.PathValue("id"))
	x, err := h.Service.Routine(r.Context(), acct, id)
	if err != nil {
		h.fail(w, r, acct, err, render.RoutinesView{})
		return
	}
	form := render.RoutineForm{ID: id, Required: x.Required(), Title: x.Title, Role: x.Role, Location: x.Location, Priority: x.Priority, HowOften: x.Cadence,
		Steps: strings.Join(x.Steps, "\n"), DueMinutes: strconv.Itoa(x.DueMinutes), Approval: x.Approval}
	if x.StaffID != 0 {
		form.StaffID = strconv.Itoa(x.StaffID)
	}
	status := http.StatusOK
	if r.Method == http.MethodPost {
		form = render.RoutineForm{ID: id, Required: x.Required(), Title: r.PostFormValue("title"), Role: r.PostFormValue("role"), StaffID: r.PostFormValue("staff"),
			Location: r.PostFormValue("location"), Priority: r.PostFormValue("priority"), HowOften: r.PostFormValue("how_often"),
			Steps: r.PostFormValue("steps"), DueMinutes: r.PostFormValue("due_minutes"), Approval: r.PostFormValue("approval") != ""}
		x.Title, x.Role = strings.Join(strings.Fields(form.Title), " "), strings.Join(strings.Fields(form.Role), " ")
		x.Location, x.Priority, x.Cadence, x.Approval = strings.Join(strings.Fields(form.Location), " "), form.Priority, form.HowOften, form.Approval
		x.Steps = nil
		for _, l := range strings.Split(form.Steps, "\n") {
			if l = strings.Join(strings.Fields(l), " "); l != "" {
				x.Steps = append(x.Steps, l)
			}
		}
		var badStaff, badDue error
		if x.StaffID = 0; form.StaffID != "" {
			x.StaffID, badStaff = strconv.Atoi(form.StaffID)
		}
		x.DueMinutes, badDue = strconv.Atoi(strings.TrimSpace(form.DueMinutes))
		switch {
		case badStaff != nil:
			err = services.RoutineError("Choose someone on your team.")
		case badDue != nil || x.DueMinutes < 1:
			err = services.RoutineError("Enter the minutes allowed as a whole number.")
		default:
			err = h.Service.Update(r.Context(), acct, x, r.PostFormValue("sure") == "1")
		}
		if err == nil {
			http.Redirect(w, r, "/routines?msg=edited#routine-"+strconv.Itoa(id), http.StatusSeeOther)
			return
		}
		status = http.StatusUnprocessableEntity
		if form.Error = routineProblem(err); form.Error == "" {
			log.Println("❌ edit routine:", err)
			form.Error, status = "That didn't save. Please try again.", http.StatusInternalServerError
		}
	}
	v := render.RoutinesView{Edit: &form, Priorities: routines.Priorities}
	if h.Staff != nil {
		staff, err := h.Staff.ListStaff(r.Context(), acct.Workspace.ID)
		if err != nil {
			log.Println("❌ routine staff:", err)
		}
		for _, s := range staff {
			if s.Status == "" || s.Status == "active" {
				v.Staff = append(v.Staff, render.Option{Value: strconv.Itoa(s.ID), Label: strings.TrimSpace(s.FirstName + " " + s.LastName)})
			}
		}
	}
	h.page(w, r, status, v)
}

func roundCard(x domain.Round, now time.Time) render.RoundCard {
	c := render.RoundCard{ID: x.ID, Title: x.Title, Location: x.Location, Who: capital(x.Role), Status: x.Status,
		Critical: x.Priority == "critical", Late: x.Late(now), Flagged: x.OutOfRange, Repair: x.TaskID != 0,
		CheckNote: x.CheckNote, DoneBy: x.DoneByName, Note: x.Note, HasPhoto: x.HasPhoto}
	if x.StaffName != "" {
		c.Who = x.StaffName
	}
	at := func(t time.Time) string {
		t = t.In(now.Location())
		if config.BusinessDate(t, now.Location()).Equal(config.BusinessDate(now, now.Location())) {
			return t.Format("3:04 PM")
		}
		return t.Format("Jan 2, 3:04 PM")
	}
	switch {
	case x.DoneAt != nil:
		c.Due = "Done " + at(*x.DoneAt)
	case x.Status == domain.RoundMissed:
		c.Due = "Missed, was due " + at(x.DueAt)
	case c.Late:
		c.Due = "Late, was due " + at(x.DueAt)
	default:
		c.Due = "Due by " + at(x.DueAt)
	}
	if c.DoneBy != "" && x.DoneAt != nil {
		c.Due += " by " + c.DoneBy
	}
	for _, rd := range x.Readings {
		v := rd.Text
		if rd.Why != "" {
			v = "not possible, " + rd.Why
		}
		if rd.Value != nil {
			v = strconv.FormatFloat(*rd.Value, 'f', -1, 64)
			if rd.Kind == routines.ProofTemperature {
				v += "°F"
			}
		}
		c.Readings = append(c.Readings, render.RoundReading{Label: rd.Label, Value: v, Out: rd.Out && rd.Why == ""})
	}
	return c
}

func roundCards(list []domain.Round, now time.Time) []render.RoundCard {
	out := make([]render.RoundCard, 0, len(list))
	for _, x := range list {
		out = append(out, roundCard(x, now))
	}
	return out
}

func (h *RoutinesHandler) round(w http.ResponseWriter, r *http.Request, acct domain.Account, status int, typed *services.RoundInput, problem string) {
	id, _ := strconv.Atoi(r.PathValue("id"))
	x, err := h.Service.Round(r.Context(), acct, id)
	if err != nil {
		h.toMyDay(w, r, err)
		return
	}
	now := h.Service.Now(r.Context())
	v := render.RoundView{Card: roundCard(x, now), Report: x.Report, Emergency: x.Emergency(), Qualified: x.Qualified, Basis: basisLabel(x.Basis), Steps: x.Steps, Approval: x.Approval, Error: problem,
		Open: h.Service.CanRecord(x), Missed: x.Status == domain.RoundMissed}
	if x.Report != "" && r.URL.Query().Get("joined") == "1" {
		v.Joined, v.NewToken = x.OccursAt.In(now.Location()).Format("3:04 PM"), newReportToken()
	}
	if v.Open {
		repairs, err := h.Service.OpenRepairs(r.Context(), x)
		if err != nil {
			log.Println("❌ round repairs:", err)
		}
		for _, t := range repairs {
			v.Repairs = append(v.Repairs, render.Option{Value: strconv.Itoa(t.ID), Label: t.Title})
		}
	}
	for i, p := range x.Proof {
		rp := render.RoundProof{Index: i, Kind: p.Kind, Label: p.Label, Limit: limitText(p)}
		if typed != nil && i < len(typed.Values) {
			rp.Value = typed.Values[i]
		}
		if typed != nil && i < len(typed.Why) {
			rp.Why = typed.Why[i]
		}
		v.Proof = append(v.Proof, rp)
	}
	if typed != nil {
		v.Note, v.Broken = typed.Note, typed.Broken
	}
	h.Renderer.RenderStatus(w, status, "round", &render.RenderData{Title: x.Title, Description: "One round", Page: "round", Account: accountFor(r), Round: v})
}

// toMyDay sends a person back to My Day saying why.
func (h *RoutinesHandler) toMyDay(w http.ResponseWriter, r *http.Request, err error) {
	code := "failed"
	for known, c := range map[error]string{services.ErrRoundClosed: "round_closed", services.ErrRoundNotYours: "round_not_yours",
		services.ErrRoundMissing: "round_missing", services.ErrReportText: "report_text", services.ErrNoEventRoutine: "report_none"} {
		if errors.Is(err, known) {
			code = c
		}
	}
	if code == "failed" {
		log.Println("❌ round:", err)
	}
	http.Redirect(w, r, "/myday?err="+code, http.StatusSeeOther)
}

func (h *RoutinesHandler) photo(w http.ResponseWriter, r *http.Request, acct domain.Account) {
	id, _ := strconv.Atoi(r.PathValue("id"))
	ct, data, at, err := h.Service.Photo(r.Context(), acct, id)
	if err != nil {
		if routineProblem(err) == "" {
			log.Println("❌ round photo:", err)
			http.Error(w, "Something went wrong. Please try again.", http.StatusInternalServerError)
			return
		}
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", ct)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; img-src 'self'")
	w.Header().Set("Cache-Control", "private, no-cache")
	http.ServeContent(w, r, "", at, bytes.NewReader(data))
}

func (h *RoutinesHandler) finish(w http.ResponseWriter, r *http.Request, acct domain.Account) {
	id, _ := strconv.Atoi(r.PathValue("id"))
	err := r.ParseMultipartForm(8 << 20)
	if errors.Is(err, http.ErrNotMultipart) {
		err = nil // ParseMultipartForm already read the plain form
	}
	if r.MultipartForm != nil {
		defer r.MultipartForm.RemoveAll()
	}
	if err != nil {
		h.round(w, r, acct, http.StatusUnprocessableEntity, nil, "That photo is too big. Use one up to 15 MB and fill in the round again.")
		return
	}
	in := services.RoundInput{Note: r.PostFormValue("note"), Broken: r.PostFormValue("broken")}
	in.SameAs, _ = strconv.Atoi(r.PostFormValue("same_as"))
	for i := range routines.ProofMax {
		in.Values = append(in.Values, r.PostFormValue("proof"+strconv.Itoa(i)))
		in.Why = append(in.Why, r.PostFormValue("why"+strconv.Itoa(i)))
	}
	if r.MultipartForm != nil && len(r.MultipartForm.File["photo"]) > 0 {
		f, err := r.MultipartForm.File["photo"][0].Open()
		if err == nil {
			in.Photo, err = io.ReadAll(io.LimitReader(f, services.MaxTaskPhotoBytes+1))
			f.Close()
		}
		if err != nil {
			h.round(w, r, acct, http.StatusUnprocessableEntity, &in, "That photo could not be read. Take it again.")
			return
		}
	}
	x, err := h.Service.Finish(r.Context(), acct, id, in)
	var re services.RoutineError
	switch {
	case errors.As(err, &re):
		h.round(w, r, acct, http.StatusUnprocessableEntity, &in, string(re))
	case err != nil:
		h.toMyDay(w, r, err)
	case x.OutOfRange:
		http.Redirect(w, r, "/myday?msg=round_flagged", http.StatusSeeOther)
	case x.Status == domain.RoundSubmitted:
		http.Redirect(w, r, "/myday?msg=round_check", http.StatusSeeOther)
	default:
		http.Redirect(w, r, "/myday?msg=round_done", http.StatusSeeOther)
	}
}

func (h *RoutinesHandler) check(w http.ResponseWriter, r *http.Request, acct domain.Account) {
	id, _ := strconv.Atoi(r.PathValue("id"))
	rng := r.PostFormValue("range")
	if !slices.Contains(services.RoutineRanges, rng) {
		rng = "shift"
	}
	ok := r.PostFormValue("ok") == "1"
	err := h.Service.Check(r.Context(), acct, id, ok, r.PostFormValue("note"))
	q := "&msg=approved"
	if !ok {
		q = "&msg=sentback"
	}
	if errors.Is(err, services.ErrForbidden) {
		http.Error(w, "Only owners and admins can check work.", http.StatusForbidden)
		return
	}
	if err != nil {
		if q = "&err=note"; errors.Is(err, services.ErrRoundMissing) {
			q = "&err=gone"
		} else if errors.Is(err, services.ErrOwnWork) {
			q = "&err=own"
		} else if routineProblem(err) == "" {
			log.Println("❌ check round:", err)
			q = "&err=failed"
		}
	}
	http.Redirect(w, r, "/routines/report?range="+rng+q, http.StatusSeeOther)
}

func (h *RoutinesHandler) reportEvent(w http.ResponseWriter, r *http.Request, acct domain.Account) {
	id, joined, err := h.Service.Report(r.Context(), acct, r.PostFormValue("event"), r.PostFormValue("what"), r.PostFormValue("token"), r.PostFormValue("new") == "1")
	if err != nil {
		h.toMyDay(w, r, err)
		return
	}
	if id != 0 { // straight to the steps
		to := "/rounds/" + strconv.Itoa(id)
		if joined {
			to += "?joined=1"
		}
		http.Redirect(w, r, to, http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, "/myday?msg=reported#rounds", http.StatusSeeOther)
}

var reportNotices = map[string]string{"approved": "Checked and approved.", "sentback": "Sent back with your note."}
var reportErrors = map[string]string{
	"note": "Say what needs fixing, in up to 500 characters.", "gone": "That round was already checked.", "own": "Someone else has to check work you did yourself.", "failed": "That didn't work. Please try again."}

func (h *RoutinesHandler) report(w http.ResponseWriter, r *http.Request, acct domain.Account) {
	q := r.URL.Query()
	v := render.RoutineReportView{Notice: reportNotices[q.Get("msg")], Error: reportErrors[q.Get("err")], Range: q.Get("range"),
		Ranges: []render.Option{{Value: "shift", Label: "This shift"}, {Value: "day", Label: "24 hours"}, {Value: "week", Label: "7 days"}, {Value: "month", Label: "Month"}}}
	if !slices.Contains(services.RoutineRanges, v.Range) {
		v.Range = "shift"
	}
	data := &render.RenderData{Title: "Routine report", Description: "What was done, late and missed", Page: "routines", Account: accountFor(r)}
	rep, err := h.Service.Summary(r.Context(), acct, v.Range)
	if err == nil {
		var waiting []domain.Round
		if waiting, err = h.Service.Waiting(r.Context(), acct); err == nil {
			now := h.Service.Now(r.Context())
			v.Heading = map[string]string{"shift": "Shift handover", "day": "Daily summary", "week": "Weekly summary", "month": "Monthly summary"}[v.Range]
			v.Period = rep.From.In(now.Location()).Format("Mon, Jan 2, 3:04 PM") + " to " + now.Format("Mon, Jan 2, 3:04 PM")
			v.Total, v.Done, v.Late, v.Waiting, v.Missed, v.Open = rep.Total(), rep.Done, rep.Late, rep.Waiting, rep.Missed, rep.Open
			if due := v.Total - v.Open; due > 0 {
				v.Percent = (due - v.Missed) * 100 / due
			}
			v.ToCheck, v.Attention, v.StillOpen = roundCards(waiting, now), roundCards(rep.Attention, now), roundCards(rep.StillOpen, now)
			for _, p := range rep.People {
				row := render.RoundPersonRow{Name: p.Name, Done: p.Done, Late: p.Late}
				if p.Hours >= 0.5 {
					row.Hours, row.PerHour = fmt.Sprintf("%.1f", p.Hours), fmt.Sprintf("%.1f", float64(p.Done)/p.Hours)
				}
				v.People = append(v.People, row)
			}
		}
	}
	if err != nil {
		log.Println("❌ routine report:", err)
		v.Unavailable = true
	}
	data.Report = v
	h.Renderer.OK(w, "routine_report", data)
}

// attachRounds adds the rounds this person should do now, and what they
// can report, to My Day.
func attachRounds(r *http.Request, s *services.RoutineService, acct domain.Account, v *render.MyDayView) {
	if s == nil {
		return
	}
	list, err := s.Mine(r.Context(), acct)
	if err != nil {
		log.Println("❌ MyDay rounds:", err)
		return
	}
	v.Rounds = roundCards(list, s.Now(r.Context()))
	events, err := s.Events(r.Context(), acct)
	if err != nil {
		log.Println("❌ MyDay events:", err)
		return
	}
	for _, e := range events {
		if slices.Contains(services.Emergencies, e) {
			v.Emergencies = append(v.Emergencies, render.Option{Value: e, Label: capital(eventName(e))})
		}
		v.Events = append(v.Events, render.Option{Value: e, Label: capital(eventName(e))})
	}
	// The link "Something else?" brings its own token, so the form is the
	// same one after a reload or Back, when this page is fetched again.
	if t := r.URL.Query().Get("new"); isReportToken(t) {
		v.ReportToken, v.ReportNew = t, true
	} else {
		v.ReportToken = newReportToken()
	}
}

// newReportToken marks one form, so sending it twice makes one report. It is
// "" when there is no randomness to be had, and then the form is refused.
func newReportToken() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return ""
	}
	return hex.EncodeToString(b)
}

func isReportToken(t string) bool {
	b, err := hex.DecodeString(t)
	return err == nil && len(b) == 16
}

// crewJobs are the jobs the workload page asks about, and their fields.
var crewJobs = []struct{ Field, Job string }{{"c", "Cashier"}, {"k", "Kitchen"}, {"l", "Shift lead"}, {"m", "Manager"}}

// nights says what the published schedule means for safety at night. It
// never stays silent: not checked is not the same as fine.
func (h *RoutinesHandler) nights(r *http.Request, acct domain.Account, setup services.Setup) render.NightCheck {
	c, err := h.Service.NightCover(r.Context(), acct, setup.Settings, setup.Site)
	switch {
	case err != nil:
		log.Println("❌ night cover:", err)
		return render.NightCheck{Failed: true}
	case !c.Someone.IsZero():
		return render.NightCheck{Someone: c.Someone.Format("Monday, January 2")}
	case c.Closed:
		return render.NightCheck{}
	case c.Unknown:
		return render.NightCheck{Unknown: true}
	case c.Nights == 0:
		return render.NightCheck{None: true}
	}
	out := render.NightCheck{Nights: c.Nights, Last: c.Last.Format("Monday, January 2"), Hours: c.From.Format("3:04 PM") + " to " + c.To.Format("3:04 PM")}
	for _, g := range c.Gaps {
		who := "one person"
		if g.People == 0 {
			who = "nobody"
		}
		if g.More {
			who += ", and too few at other times that night"
		}
		out.Gaps = append(out.Gaps, fmt.Sprintf("%s, %s to %s: %s", g.From.Format("Monday, January 2"), g.From.Format("3:04 PM"), g.To.Format("3:04 PM"), who))
	}
	return out
}

// workload shows whether a crew can do the work. It changes nothing.
func (h *RoutinesHandler) workload(w http.ResponseWriter, r *http.Request, acct domain.Account) {
	q := r.URL.Query()
	v := render.WorkloadView{Free: 40}
	if n, err := strconv.Atoi(q.Get("free")); err == nil && n >= 10 && n <= 90 {
		v.Free = n
	}
	setup, err := h.Service.Setup(r.Context(), acct)
	if err != nil {
		log.Println("❌ workload:", err)
		v.Error = "This can't be loaded right now. Please refresh in a few seconds."
	}
	starts := setup.Settings.ShiftStarts
	// Without typed numbers, plan with the people on the published schedule.
	typed := q.Get("plan") == "1"
	var planned services.PlannedCrew
	if v.Error == "" {
		var titles []string
		for _, j := range crewJobs {
			titles = append(titles, j.Job)
		}
		if planned, err = h.Service.PlannedCrew(r.Context(), acct, setup.Settings, titles); err != nil {
			log.Println("❌ planned crew:", err)
			planned = services.PlannedCrew{}
		}
		v.FromSchedule = planned.Found && !typed
		v.Nights = h.nights(r, acct, setup)
	}
	var crews []routines.Crew
	for i, m := range starts {
		c := routines.Crew{Shift: i, Jobs: map[string]int{}}
		row := render.CrewRow{Name: hhmm(m) + " to " + hhmm(starts[(i+1)%len(starts)])}
		for _, j := range crewJobs {
			n, _ := strconv.Atoi(q.Get(j.Field + strconv.Itoa(i)))
			if v.FromSchedule {
				n = planned.Crews[i].Jobs[j.Job]
			}
			n = max(0, min(n, 20))
			if n > 0 {
				c.Jobs[j.Job] = n
			}
			row.Jobs = append(row.Jobs, render.CrewJob{Field: j.Field + strconv.Itoa(i), Job: j.Job, Count: n})
		}
		if v.FromSchedule && !planned.Days[i].IsZero() {
			row.Name += ", as on " + planned.Days[i].Format("Mon, Jan 2")
		}
		v.Crews = append(v.Crews, row)
		crews = append(crews, c)
	}
	if len(starts) == 0 && v.Error == "" {
		v.Error = "Add the times your shifts start on the Routines page first."
	}
	if (typed || v.FromSchedule) && v.Error == "" {
		loads, moves, cut, err := h.Service.PlanWorkload(r.Context(), acct, crews, float64(v.Free)/100)
		if err != nil {
			if v.Error = routineProblem(err); v.Error == "" {
				log.Println("❌ workload:", err)
				v.Error = "That didn't work. Please try again."
			}
		}
		for i, l := range loads {
			row := render.LoadRow{Name: v.Crews[i].Name, People: l.People, Rounds: l.Rounds, Hours: fmt.Sprintf("%.1f", float64(l.Minutes)/60),
				Required: int(math.Round(l.RequiredShare * 100)), Load: int(math.Round(l.Load() * 100)), NoCrew: l.People == 0, Passed: l.Passed}
			for _, c := range l.Conflicts {
				row.Conflicts = append(row.Conflicts, render.LoadConflict{At: c.At.Format("Mon 3:04 PM"), Title: c.Title, Why: c.Why, Required: c.Required})
			}
			v.Loads = append(v.Loads, row)
		}
		v.Cut = cut
		ids := map[string]int{}
		for _, x := range setup.Routines {
			ids[x.Key] = x.ID
		}
		for _, m := range moves {
			v.Moves = append(v.Moves, render.LoadMove{ID: ids[m.Key], Title: m.Title, From: howOften(m.From), To: howOften(m.To)})
		}
	}
	h.Renderer.OK(w, "routine_workload", &render.RenderData{Title: "Can your crew do it?", Description: "Work per shift", Page: "routines", Account: accountFor(r), Workload: v})
}
