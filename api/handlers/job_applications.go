package handlers

// Job applications (#467). A business shares one link, /apply/{code}.
// Anyone with it can apply without an account. Owners and admins see the
// applicants in the Staff section, contact them, and mark an interview,
// decline, or hire, which adds the person to the staff directory. Nothing
// here emails or texts an applicant, and nobody gets a sign-in from being
// hired: the manager invites them from the directory.

import (
	"context"
	"crypto/rand"
	"encoding/base32"
	"errors"
	"fmt"
	"html/template"
	"log"
	"net/http"
	netmail "net/mail"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"aumkeeper/internal/config"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/httpsec"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

// JobApplicationCaps: at most 40 applications an hour per business and 3
// per email or phone number, so one form cannot flood an owner.
var JobApplicationCaps = repository.ApplicationCaps{PerBusinessPerHour: 40, PerContactPerHour: 3}

const (
	maxJobs    = 20
	maxJobName = 100
)

type applyForm struct {
	FirstName, LastName, Email, Phone, Position, Availability, Experience string
}

type applyView struct {
	Page   repository.HiringPage
	Jobs   []string
	Token  string
	Form   applyForm
	Errors []checkoutFieldError
	Notice string
	Sent   bool
}

func (v applyView) HasError(field string) bool {
	for _, e := range v.Errors {
		if e.Field == field {
			return true
		}
	}
	return false
}

// jobList reads the jobs a page offers: one per line, without blanks and
// repeats.
func jobList(positions string) []string {
	var out []string
	seen := map[string]bool{}
	for _, line := range strings.Split(positions, "\n") {
		job := strings.Join(strings.Fields(line), " ")
		if key := strings.ToLower(job); job != "" && !seen[key] {
			seen[key] = true
			out = append(out, job)
		}
	}
	return out
}

// applyLine tidies a one-line answer; applyLines tidies an answer with line breaks.
func applyLine(s string) string {
	return strings.TrimSpace(repository.StripDirectionMarks(s))
}

func applyLines(s string) string {
	return applyLine(strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", "\n"), "\r", "\n"))
}

// badText reports text that can't be stored or that hides characters.
func badText(s string) bool {
	return !utf8.ValidString(s) || strings.ContainsRune(s, utf8.RuneError) || repository.HasUnsafeText(s)
}

var applyBreaks = strings.NewReplacer("\n", "", "\t", "")

func applyProblems(f applyForm, jobs []string) []checkoutFieldError {
	var out []checkoutFieldError
	add := func(bad bool, field, msg string) {
		if bad {
			out = append(out, checkoutFieldError{field, msg})
		}
	}
	long := func(s string, n int) bool { return utf8.RuneCountInString(s) > n }
	add(f.FirstName == "" || long(f.FirstName, 100) || badText(f.FirstName), "first_name", "Enter your first name (up to 100 characters).")
	add(long(f.LastName, 100) || badText(f.LastName), "last_name", "Enter your last name on one line (up to 100 characters).")
	add(f.Phone != "" && !validStorePhone(f.Phone), "phone", "Enter a phone number with 7 to 15 digits.")
	if f.Email != "" {
		addr, err := netmail.ParseAddress(f.Email)
		// The dot matches what a staff record accepts, so hiring can't fail on it.
		_, host, _ := strings.Cut(f.Email, "@")
		add(err != nil || addr.Address != f.Email || !strings.Contains(strings.Trim(host, "."), ".") || strings.Contains(f.Email, " ") || len(f.Email) > 200 || badText(f.Email), "email", "Enter an email address like name@example.com.")
	}
	add(f.Phone == "" && f.Email == "", "phone", "Enter a phone number or an email address so the business can reach you.")
	if len(jobs) > 0 {
		offered := false
		for _, job := range jobs {
			offered = offered || job == f.Position
		}
		add(!offered, "position", "Choose the job you want.")
	} else {
		add(long(f.Position, maxJobName) || badText(f.Position), "position", "Enter the job on one line (up to 100 characters).")
	}
	add(long(f.Availability, 500) || badText(applyBreaks.Replace(f.Availability)), "availability", "Keep your availability under 500 characters.")
	add(long(f.Experience, 2000) || badText(applyBreaks.Replace(f.Experience)), "experience", "Keep your experience under 2,000 characters.")
	return out
}

func renderApply(w http.ResponseWriter, status int, view applyView) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_ = commercePages.ExecuteTemplate(w, "apply.html", view)
}

// NewApplyHandler serves GET and POST /apply/{code}, the public form.
func NewApplyHandler(db repository.CommerceDB) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "strict-origin")
		w.Header().Set("Content-Security-Policy", "frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
		post := r.Method == http.MethodPost
		if post {
			if !guestCheckoutSameOrigin(r) {
				http.Error(w, "Invalid request", http.StatusForbidden)
				return
			}
			r.Body = http.MaxBytesReader(w, r.Body, 32768)
			if err := r.ParseForm(); err != nil {
				http.Error(w, "Invalid form", http.StatusBadRequest)
				return
			}
		}
		if db == nil {
			http.Error(w, "Applications are temporarily unavailable", http.StatusServiceUnavailable)
			return
		}
		code := r.PathValue("code")
		var page repository.HiringPage
		err := pgx.ErrNoRows
		if len(code) <= 40 && !badText(code) {
			page, err = repository.PublicHiringPage(r.Context(), db, code)
		}
		if errors.Is(err, pgx.ErrNoRows) {
			renderShopMessage(w, http.StatusNotFound, "This application link doesn't work", "Check the link, or ask the business for a new one.", "/", "Go to AumKeeper")
			return
		}
		if err != nil {
			log.Println("❌ hiring page:", err)
			http.Error(w, "Applications are temporarily unavailable", http.StatusServiceUnavailable)
			return
		}
		view := applyView{Page: page, Jobs: jobList(page.Positions)}
		if !page.Open {
			status := http.StatusOK
			if post {
				status = http.StatusConflict
			}
			renderApply(w, status, view)
			return
		}
		if !post {
			view.Token = newFormToken()
			renderApply(w, http.StatusOK, view)
			return
		}

		view.Form = applyForm{
			FirstName: applyLine(r.PostForm.Get("first_name")), LastName: applyLine(r.PostForm.Get("last_name")),
			Email: applyLine(r.PostForm.Get("email")), Phone: applyLine(r.PostForm.Get("phone")),
			Position:     applyLine(r.PostForm.Get("position")),
			Availability: applyLines(r.PostForm.Get("availability")), Experience: applyLines(r.PostForm.Get("experience")),
		}
		if r.PostForm.Get("website") != "" {
			// Only automated senders fill the hidden field. Answer as if it
			// worked and store nothing.
			view.Sent = true
			renderApply(w, http.StatusOK, view)
			return
		}
		view.Token = r.PostForm.Get("token")
		if len(view.Token) < 16 || len(view.Token) > 100 || badText(view.Token) {
			view.Token = newFormToken()
		}
		if view.Errors = applyProblems(view.Form, view.Jobs); len(view.Errors) > 0 {
			renderApply(w, http.StatusBadRequest, view)
			return
		}
		id, repeat, err := repository.CreateJobApplication(r.Context(), db, repository.JobApplication{
			WorkspaceID: page.WorkspaceID, FirstName: view.Form.FirstName, LastName: view.Form.LastName,
			Email: view.Form.Email, Phone: view.Form.Phone, Position: view.Form.Position,
			Availability: view.Form.Availability, Experience: view.Form.Experience, Token: view.Token,
		}, JobApplicationCaps)
		switch {
		case errors.Is(err, repository.ErrHiringClosed):
			view.Page.Open = false
			renderApply(w, http.StatusConflict, view)
			return
		case errors.Is(err, repository.ErrApplicationLimit):
			view.Notice = "Too many applications were sent in the last hour, so this one wasn't sent. Please try again later or contact the business directly."
			renderApply(w, http.StatusTooManyRequests, view)
			return
		case err != nil:
			log.Printf("❌ job application workspace=%d: %v", page.WorkspaceID, err)
			view.Notice = "Your application couldn't be sent just now. Nothing was sent. Please try again."
			renderApply(w, http.StatusServiceUnavailable, view)
			return
		}
		// Ids only: applicants' details stay out of logs.
		log.Printf("job application %d workspace=%d repeat=%t", id, page.WorkspaceID, repeat)
		view.Sent = true
		status := http.StatusCreated
		if repeat {
			status = http.StatusOK
		}
		renderApply(w, status, view)
	})
}

// ApplicantsHandler serves the Applicants page in the Staff section:
//
//	GET  /applicants?show=open|hired|declined
//	POST /applicants/link    make the application link, or change what it offers
//	POST /applicants/{id}    action = new, interview, decline, note, hire, delete
type ApplicantsHandler struct {
	Renderer *render.Renderer
	DB       repository.CommerceDB  // nil when no database is configured
	Staff    *services.StaffService // adds the person hired
	BaseURL  string
	Location *time.Location
}

func NewApplicantsHandler(r *render.Renderer, db repository.CommerceDB, staff *services.StaffService, baseURL string, loc *time.Location) *ApplicantsHandler {
	if loc == nil {
		loc = time.UTC
	}
	return &ApplicantsHandler{Renderer: r, DB: db, Staff: staff, BaseURL: strings.TrimRight(baseURL, "/"), Location: loc}
}

// applicantLists are the page's lists and the statuses in each.
var applicantLists = []struct {
	key, label string
	statuses   []string
}{
	{"open", "To decide", []string{"new", "interview"}},
	{"hired", "Hired", []string{"hired"}},
	{"declined", "Declined", []string{"declined"}},
}

var applicantNotices = map[string]string{
	"link":      "Your application link is ready. Copy it and share it, or print it for the window.",
	"saved":     "Changes saved.",
	"new":       "Moved back to new.",
	"interview": "Marked for an interview. Call, text or email them to agree a time.",
	"declined":  "Declined. They haven't been told; contact them if you want to.",
	"note":      "Note saved.",
	"deleted":   "Application deleted.",
}

var applicantErrors = map[string]string{
	"jobs":      "Nothing was saved. List up to 20 jobs, one per line, each under 100 characters.",
	"intro":     "Nothing was saved. Keep the message under 1,000 characters.",
	"note_long": "Nothing was saved. Keep the note under 1,000 characters.",
	"email":     "Someone in your staff list already has this email address, so they weren't added again. Check the directory.",
	"hire":      "They couldn't be added to your staff list. Nothing was changed. Please try again.",
	"mark":      "They're in your staff list, but this application couldn't be updated. Tap Hire again; it won't add them twice.",
	"gone":      "That application was changed or deleted since you opened the page.",
	"failed":    "Something went wrong and nothing was saved. Please try again.",
}

func (h *ApplicantsHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	acct, ok := AccountFrom(r.Context())
	ws := workspaceID(r)
	if !ok || !acct.CanManageTeam() || ws <= 0 {
		http.Error(w, "Only the workspace owner or an admin can see job applicants.", http.StatusForbidden)
		return
	}
	if r.Method != http.MethodPost {
		h.page(w, r, ws)
		return
	}
	if !httpsec.IsSameOrigin(r) {
		http.Error(w, "Invalid request origin", http.StatusForbidden)
		return
	}
	if h.DB == nil {
		http.Error(w, "Applicants are unavailable", http.StatusServiceUnavailable)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 32768)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Invalid form", http.StatusBadRequest)
		return
	}
	if r.URL.Path == "/applicants/link" {
		h.saveLink(w, r, ws)
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		http.NotFound(w, r)
		return
	}
	h.act(w, r, ws, id)
}

func (h *ApplicantsHandler) page(w http.ResponseWriter, r *http.Request, ws int) {
	q := r.URL.Query()
	v := render.ApplicantsView{Notice: applicantNotices[q.Get("msg")], Error: applicantErrors[q.Get("err")], Show: "open"}
	statuses := applicantLists[0].statuses
	for _, l := range applicantLists {
		if l.key == q.Get("show") {
			v.Show, statuses = l.key, l.statuses
		}
	}
	if err := h.load(r, ws, statuses, &v); err != nil {
		log.Println("❌ applicants:", err)
		v = render.ApplicantsView{Unavailable: true}
	}
	h.Renderer.OK(w, "applicants", &render.RenderData{
		Account:     accountFor(r),
		Title:       "Applicants",
		Description: "People who applied to work here",
		Page:        "applicants",
		Applicants:  v,
	})
}

func (h *ApplicantsHandler) load(r *http.Request, ws int, statuses []string, v *render.ApplicantsView) error {
	if h.DB == nil {
		return errors.New("no database")
	}
	ctx := r.Context()
	page, err := repository.WorkspaceHiringPage(ctx, h.DB, ws)
	switch {
	case err == nil:
		v.HasLink, v.Open, v.Positions, v.Intro = true, page.Open, page.Positions, page.Intro
		v.URL = h.BaseURL + "/apply/" + page.Code
	case !errors.Is(err, pgx.ErrNoRows):
		return err
	}
	counts, err := repository.CountJobApplications(ctx, h.DB, ws)
	if err != nil {
		return err
	}
	for _, l := range applicantLists {
		tab := render.ApplicantTab{Key: l.key, Label: l.label}
		for _, s := range l.statuses {
			tab.Count += counts[s]
		}
		v.Tabs = append(v.Tabs, tab)
	}
	list, err := repository.ListJobApplications(ctx, h.DB, ws, statuses)
	if err != nil {
		return err
	}
	v.Limited = len(list) == repository.JobApplicationsPage
	loc := config.BusinessLocation(ctx, h.Location)
	for _, a := range list {
		row := render.ApplicantRow{
			ID: a.ID, Name: strings.TrimSpace(a.FirstName + " " + a.LastName), Position: a.Position,
			Applied: a.CreatedAt.In(loc).Format("Jan 2, 2006, 3:04 PM"), Status: a.Status,
			Email: a.Email, Phone: a.Phone, Availability: a.Availability, Experience: a.Experience,
			Note: a.Note, StaffID: a.StaffID,
		}
		if digits := phoneDigits(a.Phone); digits != "" {
			// Built from digits and + only, as on the Staff page.
			row.PhoneURI, row.SMSURI = template.URL("tel:"+digits), template.URL("sms:"+digits)
		}
		v.Rows = append(v.Rows, row)
	}
	return nil
}

// back returns to the list the manager was on.
func applicantsBack(w http.ResponseWriter, r *http.Request, key, value string) {
	q := url.Values{key: {value}}
	if show := r.PostFormValue("show"); show == "hired" || show == "declined" {
		q.Set("show", show)
	}
	http.Redirect(w, r, "/applicants?"+q.Encode(), http.StatusSeeOther)
}

func (h *ApplicantsHandler) saveLink(w http.ResponseWriter, r *http.Request, ws int) {
	jobs := jobList(applyLines(r.PostForm.Get("positions")))
	bad := len(jobs) > maxJobs
	for _, job := range jobs {
		bad = bad || utf8.RuneCountInString(job) > maxJobName || badText(job)
	}
	if bad {
		applicantsBack(w, r, "err", "jobs")
		return
	}
	intro := applyLines(r.PostForm.Get("intro"))
	if utf8.RuneCountInString(intro) > 1000 || badText(applyBreaks.Replace(intro)) {
		applicantsBack(w, r, "err", "intro")
		return
	}
	msg := "saved"
	_, err := repository.WorkspaceHiringPage(r.Context(), h.DB, ws)
	if errors.Is(err, pgx.ErrNoRows) {
		msg, err = "link", nil
	}
	code := newHiringCode()
	if err == nil && code == "" {
		err = errors.New("no random link code")
	}
	if err == nil {
		err = repository.SaveHiringPage(r.Context(), h.DB, repository.HiringPage{
			WorkspaceID: ws, Code: code, Open: msg == "link" || r.PostForm.Get("open") == "on",
			Positions: strings.Join(jobs, "\n"), Intro: intro,
		})
	}
	if err != nil {
		log.Printf("❌ hiring page workspace=%d: %v", ws, err)
		applicantsBack(w, r, "err", "failed")
		return
	}
	applicantsBack(w, r, "msg", msg)
}

// newHiringCode is the random part of an application link: 80 bits, in
// lowercase letters and digits so it can be read out or typed.
func newHiringCode() string {
	var b [10]byte
	if _, err := rand.Read(b[:]); err != nil {
		return ""
	}
	return strings.ToLower(base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(b[:]))
}

func (h *ApplicantsHandler) act(w http.ResponseWriter, r *http.Request, ws int, id int64) {
	ctx := r.Context()
	var err error
	msg := ""
	switch action := r.PostForm.Get("action"); action {
	case "new", "interview":
		msg, err = action, repository.SetJobApplicationStatus(ctx, h.DB, ws, id, action)
	case "decline":
		msg, err = "declined", repository.SetJobApplicationStatus(ctx, h.DB, ws, id, "declined")
	case "note":
		note := applyLines(r.PostForm.Get("note"))
		if utf8.RuneCountInString(note) > 1000 || badText(applyBreaks.Replace(note)) {
			applicantsBack(w, r, "err", "note_long")
			return
		}
		msg, err = "note", repository.SetJobApplicationNote(ctx, h.DB, ws, id, note)
	case "delete":
		msg, err = "deleted", repository.DeleteJobApplication(ctx, h.DB, ws, id)
	case "hire":
		h.hire(w, r, ws, id)
		return
	default:
		http.Error(w, "Unknown action", http.StatusBadRequest)
		return
	}
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		applicantsBack(w, r, "err", "gone")
	case err != nil:
		log.Printf("❌ job application %d workspace=%d: %v", id, ws, err)
		applicantsBack(w, r, "err", "failed")
	default:
		applicantsBack(w, r, "msg", msg)
	}
}

// hire adds the applicant to the staff directory and links the two. The
// staff record carries a key made from the application, so a double tap, or
// trying again after a failure, finds the first record and adds nothing.
func (h *ApplicantsHandler) hire(w http.ResponseWriter, r *http.Request, ws int, id int64) {
	ctx := r.Context()
	a, err := repository.GetJobApplication(ctx, h.DB, ws, id)
	if errors.Is(err, pgx.ErrNoRows) {
		applicantsBack(w, r, "err", "gone")
		return
	}
	if err != nil || h.Staff == nil {
		log.Printf("❌ hire application %d workspace=%d: %v", id, ws, err)
		applicantsBack(w, r, "err", "hire")
		return
	}
	if a.StaffID > 0 {
		http.Redirect(w, r, fmt.Sprintf("/staffs?staff=%d", a.StaffID), http.StatusSeeOther)
		return
	}
	created, err := h.addStaff(ctx, a)
	var problems services.StaffErrors
	if errors.As(err, &problems) && problems["email"] != "" {
		applicantsBack(w, r, "err", "email")
		return
	}
	if err != nil {
		log.Printf("❌ hire application %d workspace=%d: staff record not added", id, ws)
		applicantsBack(w, r, "err", "hire")
		return
	}
	if err := repository.MarkJobApplicationHired(ctx, h.DB, ws, id, created.ID); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		log.Printf("❌ hire application %d workspace=%d staff=%d: %v", id, ws, created.ID, err)
		applicantsBack(w, r, "err", "mark")
		return
	}
	log.Printf("✅ Applicant hired: application=%d staff=%d", id, created.ID)
	http.Redirect(w, r, fmt.Sprintf("/staffs?msg=hired&staff=%d", created.ID), http.StatusSeeOther)
}

func (h *ApplicantsHandler) addStaff(ctx context.Context, a repository.JobApplication) (domain.Staff, error) {
	staff := domain.Staff{
		WorkspaceID: a.WorkspaceID, FirstName: a.FirstName, LastName: a.LastName, Role: a.Position,
		Email: a.Email, PhoneNumber: a.Phone, RequestKey: "job-application-" + strconv.FormatInt(a.ID, 10),
	}
	created, err := h.Staff.CreateStaff(ctx, staff)
	var problems services.StaffErrors
	if errors.As(err, &problems) && problems["phoneNumber"] != "" {
		// Staff records take US numbers only. Keep another country's number
		// in the notes rather than refuse the person or lose it.
		staff.PhoneNumber, staff.Comments = "", "Phone: "+a.Phone
		return h.Staff.CreateStaff(ctx, staff)
	}
	return created, err
}
