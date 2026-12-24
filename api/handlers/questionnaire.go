package handlers

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"html/template"
	"io"
	"log"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/httpsec"
	"aumkeeper/internal/mail"
	"aumkeeper/internal/photo"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

// The owner questionnaire (#1569) has three pages:
//
//	/questions?t=…          the owner, by private link, without signing in
//	/setup-answers          the signed-in owner compares and applies
//	/admin/questionnaires   AumKeeper staff make links and read answers
//
// The link's secret travels in the query and in form fields, never in the
// path, because the access log keeps paths.
const (
	QuestionsPath           = "/questions"
	SetupAnswersPath        = "/setup-answers"
	AdminQuestionnairesPath = "/admin/questionnaires"

	questionnaireLife = 30 * 24 * time.Hour
	maxMenuPDF        = 10 << 20
)

func questionToken(r *http.Request) []byte {
	t := r.URL.Query().Get("t")
	if len(t) != 43 {
		t = ""
	}
	sum := sha256.Sum256([]byte("questionnaire:" + t))
	return sum[:]
}

// questionDay is one day on the hours question.
type questionDay struct {
	Weekday             int
	Name, Opens, Closes string
}

// twoOpenings reports whether a day opens twice, such as for lunch and dinner.
func twoOpenings(hours []domain.PickupInterval) bool {
	seen := map[time.Weekday]bool{}
	for _, h := range hours {
		if seen[h.Weekday] {
			return true
		}
		seen[h.Weekday] = true
	}
	return false
}

// answerRow is one question as a page shows it.
type answerRow struct {
	domain.Question
	N         int
	Value     string // the answer, or what the store has now
	Known     bool   // it is what the store has now, not an answer
	Ticked    bool
	Days      []questionDay
	HoursNow  []string // set when the store's hours are too detailed for the form
	Files     []repository.QuestionnaireFile
	HoursText []string
	Error     string
}

// questionRows sets the answers beside what the store has now.
func questionRows(q repository.Questionnaire, live repository.StoreDetails, files []repository.QuestionnaireFile) []answerRow {
	var out []answerRow
	for n, question := range domain.OwnerQuestions {
		row := answerRow{Question: question, N: n + 1, Value: q.Answers[question.Key], Ticked: q.Answers[question.Key+"-ok"] == "1"}
		if _, answered := q.Answers[question.Key]; !answered && question.Setting {
			row.Value = live.Values[question.Key]
			row.Known = row.Value != ""
		}
		switch question.Kind {
		case domain.QuestionHours:
			row.Days, row.Known = hoursRows(q.Answers, live.Hours)
			if twoOpenings(live.Hours) {
				row.HoursNow = pickupHoursLines(live.Hours)
			}
			if hours, _, _, ok := parsePickupHours(hoursForm(q.Answers)); ok {
				row.HoursText = pickupHoursLines(hours)
			}
		case domain.QuestionFiles:
			for _, f := range files {
				if f.Question == question.Key {
					row.Files = append(row.Files, f)
				}
			}
		}
		out = append(out, row)
	}
	return out
}

func hoursForm(answers map[string]string) map[string][]string {
	form := map[string][]string{}
	for d := range 7 {
		for _, k := range []string{"opens-", "closes-"} {
			form[k+strconv.Itoa(d)] = []string{answers[k+strconv.Itoa(d)]}
		}
	}
	return form
}

// hoursRows fills a week. A day with two openings can't be shown on this form.
func hoursRows(answers map[string]string, live []domain.PickupInterval) (days []questionDay, known bool) {
	for i := range 7 {
		d := (i + 1) % 7 // Monday first
		k := strconv.Itoa(d)
		row := questionDay{Weekday: d, Name: time.Weekday(d).String()}
		n := 0
		for _, h := range live {
			if int(h.Weekday) == d {
				if n++; n == 1 {
					row.Opens, row.Closes = clockInput(h.Opens), clockInput(h.Closes)
					known = true
				}
			}
		}
		if v, ok := answers["opens-"+k]; ok {
			row.Opens = v
		}
		if v, ok := answers["closes-"+k]; ok {
			row.Closes = v
		}
		days = append(days, row)
	}
	return days, known
}

// readAnswers takes the known fields from a form. Anything too long, or not
// text, is refused by name.
func readAnswers(form url.Values) (answers map[string]string, bad string) {
	answers = map[string]string{}
	for key, most := range domain.QuestionnaireFields() {
		v, ok := form[key]
		if !ok || len(v) == 0 {
			continue
		}
		s := strings.TrimSpace(strings.ReplaceAll(v[len(v)-1], "\r\n", "\n"))
		if !utf8.ValidString(s) || strings.ContainsRune(s, 0) || utf8.RuneCountInString(s) > most {
			return nil, key
		}
		answers[key] = s
	}
	return answers, ""
}

// answerProblem says what is wrong with an answer, or "".
func answerProblem(q domain.Question, answers map[string]string) string {
	v := answers[q.Key]
	switch q.Kind {
	case domain.QuestionPhone:
		if v != "" && !validStorePhone(v) {
			return "Enter a phone number with its area code."
		}
	case domain.QuestionNumber:
		if n, err := strconv.Atoi(v); v != "" && (err != nil || n < 0 || n > 720) {
			return "Enter minutes as a whole number, such as 15."
		}
	case domain.QuestionHours:
		if _, _, _, ok := parsePickupHours(hoursForm(answers)); !ok {
			return "Each open day needs both times."
		}
	}
	return ""
}

// QuestionsHandler serves the private link.
type QuestionsHandler struct {
	Store  *repository.QuestionnaireRepository
	Limit  *RateLimiter
	Notify func() // tells the founder, in the background
	Now    func() time.Time
}

func (h *QuestionsHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	questionnaireHeaders(w)
	if !h.Limit.Allow(clientIP(r)) {
		http.Error(w, "Too many requests. Wait a minute, then try again.", http.StatusTooManyRequests)
		return
	}
	if r.Method != http.MethodGet && !httpsec.IsSameOrigin(r) {
		http.Error(w, "This request came from another site and was blocked.", http.StatusForbidden)
		return
	}
	hash, now, script := questionToken(r), h.Now(), r.Header.Get("X-Requested-With") == "fetch"
	switch r.Pattern {
	case "GET " + QuestionsPath:
		h.show(w, r, hash, now, http.StatusOK, nil)
	case "POST " + QuestionsPath, "POST " + QuestionsPath + "/save":
		r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
		if err := r.ParseForm(); err != nil {
			http.Error(w, "The answers did not arrive in full. Try again.", http.StatusBadRequest)
			return
		}
		answers, bad := readAnswers(r.PostForm)
		submit := r.Pattern == "POST "+QuestionsPath
		if submit { // a box left empty isn't sent
			for _, q := range domain.OwnerQuestions {
				if q.Tick != "" && r.PostForm.Get(q.Key+"-ok") == "" {
					answers[q.Key+"-ok"] = ""
				}
			}
		}
		if bad != "" {
			http.Error(w, "That answer is too long. Shorten it a little.", http.StatusUnprocessableEntity)
			return
		}
		problems := map[string]string{}
		if submit {
			for _, q := range domain.OwnerQuestions {
				if p := answerProblem(q, answers); p != "" {
					problems[q.Key] = p
				}
			}
		}
		first, err := h.Store.Save(r.Context(), hash, now, answers, submit && len(problems) == 0)
		if err != nil {
			h.problem(w, err)
			return
		}
		if first {
			h.Notify()
		}
		switch {
		case script:
			w.WriteHeader(http.StatusNoContent)
		case len(problems) > 0:
			h.show(w, r, hash, now, http.StatusUnprocessableEntity, problems)
		default:
			http.Redirect(w, r, QuestionsPath+"?"+url.Values{"t": {r.URL.Query().Get("t")}, "sent": {"1"}}.Encode(), http.StatusSeeOther)
		}
	case "POST " + QuestionsPath + "/files":
		h.addFile(w, r, hash, now, script)
	case "POST " + QuestionsPath + "/files/{id}/remove":
		id, _ := strconv.Atoi(r.PathValue("id"))
		if err := h.Store.RemoveFile(r.Context(), hash, now, id); err != nil {
			h.problem(w, err)
			return
		}
		h.back(w, r, script, "")
	case "GET " + QuestionsPath + "/files/{id}":
		q, err := h.Store.ByLink(r.Context(), hash, now)
		if err != nil {
			h.problem(w, err)
			return
		}
		serveQuestionnaireFile(w, r, h.Store, q.ID)
	default:
		http.NotFound(w, r)
	}
}

func (h *QuestionsHandler) back(w http.ResponseWriter, r *http.Request, script bool, at string) {
	if script {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	http.Redirect(w, r, QuestionsPath+"?"+url.Values{"t": {r.URL.Query().Get("t")}}.Encode()+at, http.StatusSeeOther)
}

func (h *QuestionsHandler) addFile(w http.ResponseWriter, r *http.Request, hash []byte, now time.Time, script bool) {
	// Look the link up before reading megabytes for it.
	if _, err := h.Store.ByLink(r.Context(), hash, now); err != nil {
		h.problem(w, err)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxMenuPDF+(1<<20))
	parts, err := r.MultipartReader()
	if err != nil {
		http.Error(w, "Choose a photo first.", http.StatusBadRequest)
		return
	}
	question, saved := "", 0
	for {
		part, err := parts.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			http.Error(w, "The photo is too large or did not arrive in full. Send one at a time, up to 5 MB each.", http.StatusRequestEntityTooLarge)
			return
		}
		if part.FormName() == "question" {
			b, _ := io.ReadAll(io.LimitReader(part, 41))
			question = string(b)
			continue
		}
		if part.FormName() != "file" || part.FileName() == "" {
			continue
		}
		if !slices.ContainsFunc(domain.OwnerQuestions, func(q domain.Question) bool {
			return q.Key == question && q.Kind == domain.QuestionFiles
		}) {
			http.Error(w, "The page was out of date. Refresh it and try again.", http.StatusBadRequest)
			return
		}
		data, err := io.ReadAll(part)
		if err != nil {
			http.Error(w, "The photo is too large or did not arrive in full. Send one at a time, up to 5 MB each.", http.StatusRequestEntityTooLarge)
			return
		}
		f := repository.QuestionnaireFile{Question: question, Data: data}
		if bytes.HasPrefix(data, []byte("%PDF-")) && len(data) <= maxMenuPDF {
			f.ContentType = "application/pdf"
		} else {
			img, err := services.CheckProductImage(data)
			var wrong *services.ImageError
			if errors.As(err, &wrong) || err == nil && img.ContentType == "image/gif" {
				msg := "Choose a JPEG, PNG or WebP picture, or a PDF."
				if wrong != nil {
					msg = wrong.Msg
				}
				http.Error(w, msg, http.StatusUnprocessableEntity)
				return
			}
			if err != nil {
				h.problem(w, err)
				return
			}
			f.ContentType, f.Data = img.ContentType, photo.WithoutLocation(img.Data)
		}
		_, err = h.Store.AddFile(r.Context(), hash, now, f)
		if errors.Is(err, repository.ErrQuestionnaireFull) {
			http.Error(w, fmt.Sprintf("That's the most we can take here: %d files. Remove one to add another.", repository.MaxQuestionnaireFiles), http.StatusUnprocessableEntity)
			return
		}
		if err != nil {
			h.problem(w, err)
			return
		}
		saved++
	}
	if saved == 0 {
		http.Error(w, "Choose a photo first.", http.StatusBadRequest)
		return
	}
	h.back(w, r, script, "#q-"+url.PathEscape(question))
}

func (h *QuestionsHandler) show(w http.ResponseWriter, r *http.Request, hash []byte, now time.Time, status int, problems map[string]string) {
	q, err := h.Store.ByLink(r.Context(), hash, now)
	if err != nil {
		h.problem(w, err)
		return
	}
	live, err := h.Store.StoreDetails(r.Context(), q.WorkspaceID)
	if err != nil {
		h.problem(w, err)
		return
	}
	files, err := h.Store.Files(r.Context(), q.ID)
	if err != nil {
		h.problem(w, err)
		return
	}
	rows := questionRows(q, live, files)
	for i := range rows {
		rows[i].Error = problems[rows[i].Key]
	}
	questionnairePage(w, status, questionsTmpl, map[string]any{"Q": q, "Rows": rows, "T": r.URL.Query().Get("t"), "Problems": len(problems),
		"Sent": q.SubmittedAt != nil && len(problems) == 0, "JustSent": r.URL.Query().Get("sent") == "1", "Until": q.ExpiresAt.Format("January 2")})
}

func (h *QuestionsHandler) problem(w http.ResponseWriter, err error) {
	if errors.Is(err, repository.ErrQuestionnaireLink) || errors.Is(err, repository.ErrNotFound) {
		questionnairePage(w, http.StatusNotFound, questionMessageTmpl, "This link has expired, or a newer one has replaced it. Ask AumKeeper for a new link. Nothing you sent is lost.")
		return
	}
	log.Println("❌ questionnaire:", err)
	questionnairePage(w, http.StatusServiceUnavailable, questionMessageTmpl, "Something went wrong on our side. Your earlier answers are safe. Try again in a moment.")
}

func serveQuestionnaireFile(w http.ResponseWriter, r *http.Request, store *repository.QuestionnaireRepository, questionnaire int) {
	id, _ := strconv.Atoi(r.PathValue("id"))
	f, err := store.File(r.Context(), questionnaire, id)
	if errors.Is(err, repository.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		log.Println("❌ questionnaire file:", err)
		http.Error(w, "The file can't be shown right now.", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", f.ContentType)
	w.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox")
	if f.ContentType == "application/pdf" {
		w.Header().Set("Content-Disposition", `attachment; filename="menu.pdf"`)
	}
	_, _ = w.Write(f.Data)
}

// SetupAnswersHandler lets the signed-in owner put the answers to work.
type SetupAnswersHandler struct {
	Store *repository.QuestionnaireRepository
	Now   func() time.Time
}

type changeRow struct {
	Key, Title string
	Now, New   []string
}

// changes are the answers that differ from the store.
func changes(q repository.Questionnaire, live repository.StoreDetails) (rows []changeRow, set map[string]string, hours []domain.PickupInterval) {
	set = map[string]string{}
	for _, question := range domain.OwnerQuestions {
		if !question.Setting || answerProblem(question, q.Answers) != "" {
			continue
		}
		if question.Kind == domain.QuestionHours {
			want, _, _, ok := parsePickupHours(hoursForm(q.Answers))
			if twoOpenings(live.Hours) || !ok || len(want) == 0 || slices.Equal(want, live.Hours) {
				continue
			}
			hours = want
			rows = append(rows, changeRow{Key: question.Key, Title: question.Title, Now: pickupHoursLines(live.Hours), New: pickupHoursLines(want)})
			continue
		}
		v := q.Answers[question.Key]
		if v == "" || v == live.Values[question.Key] {
			continue
		}
		set[question.Key] = v
		row := changeRow{Key: question.Key, Title: question.Title, New: strings.Split(v, "\n")}
		if was := live.Values[question.Key]; was != "" {
			row.Now = strings.Split(was, "\n")
		}
		rows = append(rows, row)
	}
	return rows, set, hours
}

// shownDetails fingerprints what the page showed, so that a change made
// meanwhile is noticed.
func shownDetails(live repository.StoreDetails) string {
	h := sha256.New()
	for _, k := range []string{"name", "address", "phone", "arrival", "prep"} {
		fmt.Fprintf(h, "%q=%q;", k, live.Values[k])
	}
	fmt.Fprint(h, live.Hours)
	return base64.RawURLEncoding.EncodeToString(h.Sum(nil))
}

func (h *SetupAnswersHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	questionnaireHeaders(w)
	acct, ok := AccountFrom(r.Context())
	if !ok || acct.Workspace == nil || acct.IsStore() || acct.Role != domain.RoleOwner {
		http.Error(w, "Only the owner can see the setup answers.", http.StatusForbidden)
		return
	}
	ws := acct.Workspace.ID
	q, err := h.Store.ForOwner(r.Context(), ws)
	if errors.Is(err, repository.ErrNotFound) {
		questionnairePage(w, http.StatusOK, questionMessageTmpl, "There are no setup answers for this business.")
		return
	}
	var live repository.StoreDetails
	if err == nil {
		live, err = h.Store.StoreDetails(r.Context(), ws)
	}
	if err != nil {
		h.fail(w, err)
		return
	}
	switch r.Pattern {
	case "GET " + SetupAnswersPath + "/files/{id}":
		serveQuestionnaireFile(w, r, h.Store, q.ID)
	case "POST " + SetupAnswersPath:
		if !httpsec.IsSameOrigin(r) {
			http.Error(w, "This request came from another site and was blocked.", http.StatusForbidden)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 4096)
		revision, _ := strconv.Atoi(r.PostFormValue("revision"))
		if q.AppliedAt == nil && (revision != q.Revision || r.PostFormValue("shown") != shownDetails(live)) {
			h.show(w, r, q, live, http.StatusConflict, "Something changed while this page was open, so nothing was applied. Check it again below.")
			return
		}
		_, set, hours := changes(q, live)
		err := h.Store.Apply(r.Context(), ws, acct.User.Email, repository.QuestionnaireChange{ID: q.ID, Revision: revision, Was: live, Set: set, Hours: hours}, h.Now())
		switch {
		case errors.Is(err, repository.ErrQuestionnaireChanged):
			h.show(w, r, q, live, http.StatusConflict, "Something changed while this page was open, so nothing was applied. Refresh the page and check it again.")
		case errors.Is(err, repository.ErrNoStore):
			h.show(w, r, q, live, http.StatusConflict, "Set up your online store first. Your answers stay here.")
		case err != nil:
			h.fail(w, err)
		default:
			http.Redirect(w, r, SetupAnswersPath+"?done=1", http.StatusSeeOther)
		}
	default:
		h.show(w, r, q, live, http.StatusOK, "")
	}
}

func (h *SetupAnswersHandler) fail(w http.ResponseWriter, err error) {
	log.Println("❌ setup answers:", err)
	questionnairePage(w, http.StatusServiceUnavailable, questionMessageTmpl, "The answers can't be loaded right now. Nothing was changed. Try again in a moment.")
}

func (h *SetupAnswersHandler) show(w http.ResponseWriter, r *http.Request, q repository.Questionnaire, live repository.StoreDetails, status int, problem string) {
	files, err := h.Store.Files(r.Context(), q.ID)
	if err != nil {
		h.fail(w, err)
		return
	}
	rows, _, _ := changes(q, live)
	questionnairePage(w, status, setupAnswersTmpl, map[string]any{"Q": q, "Changes": rows, "Rows": questionRows(q, repository.StoreDetails{}, files), "Shown": shownDetails(live),
		"Exists": live.Exists, "Problem": problem, "Applied": q.AppliedAt != nil, "Done": r.URL.Query().Get("done") == "1", "Files": SetupAnswersPath + "/files/"})
}

// AdminQuestionnairesHandler is for AumKeeper staff.
type AdminQuestionnairesHandler struct {
	Store   *repository.QuestionnaireRepository
	IsAdmin func(email string) bool
	BaseURL string
	Now     func() time.Time
}

func (h *AdminQuestionnairesHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	questionnaireHeaders(w)
	acct, ok := AccountFrom(r.Context())
	if !ok || !h.IsAdmin(acct.User.Email) {
		http.NotFound(w, r)
		return
	}
	if r.Method == http.MethodPost && !httpsec.IsSameOrigin(r) {
		http.Error(w, "Invalid request origin", http.StatusForbidden)
		return
	}
	id, _ := strconv.Atoi(r.PathValue("id"))
	fail := func(err error) {
		if errors.Is(err, repository.ErrNotFound) {
			http.NotFound(w, r)
			return
		}
		log.Println("❌ questionnaires:", err)
		http.Error(w, "Unavailable. Try again in a moment.", http.StatusServiceUnavailable)
	}
	switch r.Pattern {
	case "GET " + AdminQuestionnairesPath:
		h.list(w, r, "", "", fail)
	case "POST " + AdminQuestionnairesPath:
		r.Body = http.MaxBytesReader(w, r.Body, 4096)
		ws, _ := strconv.Atoi(r.PostFormValue("business"))
		if ws <= 0 {
			http.Error(w, "Choose a business.", http.StatusBadRequest)
			return
		}
		secret := make([]byte, 32)
		if _, err := rand.Read(secret); err != nil {
			fail(err)
			return
		}
		token := base64.RawURLEncoding.EncodeToString(secret)
		sum := sha256.Sum256([]byte("questionnaire:" + token))
		if err := h.Store.CreateLink(r.Context(), acct.User.Email, ws, sum[:], h.Now(), h.Now().Add(questionnaireLife)); err != nil {
			fail(err)
			return
		}
		// Shown this once: only its hash is kept.
		h.list(w, r, strings.TrimRight(h.BaseURL, "/")+QuestionsPath+"?t="+token, r.PostFormValue("business"), fail)
	case "POST " + AdminQuestionnairesPath + "/{id}/revoke":
		if err := h.Store.Revoke(r.Context(), acct.User.Email, id, h.Now()); err != nil {
			fail(err)
			return
		}
		http.Redirect(w, r, AdminQuestionnairesPath, http.StatusSeeOther)
	case "GET " + AdminQuestionnairesPath + "/{questionnaire}/files/{id}":
		n, _ := strconv.Atoi(r.PathValue("questionnaire"))
		serveQuestionnaireFile(w, r, h.Store, n)
	case "GET " + AdminQuestionnairesPath + "/{id}":
		q, err := h.Store.Get(r.Context(), id)
		var files []repository.QuestionnaireFile
		if err == nil {
			files, err = h.Store.Files(r.Context(), id)
		}
		if err != nil {
			fail(err)
			return
		}
		questionnairePage(w, http.StatusOK, adminAnswersTmpl, map[string]any{"Q": q, "Rows": questionRows(q, repository.StoreDetails{}, files), "Files": AdminQuestionnairesPath + "/" + strconv.Itoa(id) + "/files/"})
	default:
		http.NotFound(w, r)
	}
}

func (h *AdminQuestionnairesHandler) list(w http.ResponseWriter, r *http.Request, link, business string, fail func(error)) {
	rows, err := h.Store.List(r.Context())
	var businesses []repository.Questionnaire
	if err == nil {
		businesses, err = h.Store.Businesses(r.Context())
	}
	if err != nil {
		fail(err)
		return
	}
	questionnairePage(w, http.StatusOK, adminQuestionnairesTmpl, map[string]any{"Rows": rows, "Businesses": businesses, "Link": link, "Chosen": business, "Now": h.Now()})
}

// QuestionnaireNotices tells AumKeeper's staff that an owner has finished. The
// email holds the business's name and a link behind sign-in, never an answer.
type QuestionnaireNotices struct {
	Store   *repository.QuestionnaireRepository
	Mail    mail.Mailer
	To      []string
	BaseURL string
}

// Send sends every notice that is due.
func (n *QuestionnaireNotices) Send(ctx context.Context) {
	if n == nil || n.Mail == nil || len(n.To) == 0 {
		return
	}
	for range 20 {
		q, ok, err := n.Store.ClaimNotice(ctx, time.Now())
		if err != nil {
			log.Println("❌ questionnaire notice:", err)
			return
		}
		if !ok {
			return
		}
		sent := false
		for _, to := range n.To {
			err := n.Mail.Send(ctx, mail.Message{To: to, Subject: q.Business + " finished the setup questions",
				Body: "The owner of " + q.Business + " has answered the setup questions.\n\nRead the answers:\n" + strings.TrimRight(n.BaseURL, "/") + AdminQuestionnairesPath + "/" + strconv.Itoa(q.ID) + "\n\nThe owner applies them after signing in, at " + strings.TrimRight(n.BaseURL, "/") + SetupAnswersPath + "\n"})
			if err != nil {
				log.Println("❌ questionnaire notice email:", err)
				continue
			}
			sent = true
		}
		if sent {
			if err := n.Store.NoticeSent(ctx, q.ID, time.Now()); err != nil {
				log.Println("❌ questionnaire notice:", err)
			}
		}
	}
}

// Run sends what is due every few minutes, for notices that failed at first.
func (n *QuestionnaireNotices) Run(ctx context.Context, every time.Duration) {
	tick := time.NewTicker(every)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			n.Send(ctx)
		}
	}
}

func questionnaireHeaders(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "same-origin")
	w.Header().Set("X-Robots-Tag", "noindex, nofollow")
	w.Header().Set("X-Content-Type-Options", "nosniff")
}

func questionnairePage(w http.ResponseWriter, status int, t *template.Template, data any) {
	var buf bytes.Buffer
	if err := t.Execute(&buf, data); err != nil {
		log.Println("❌ questionnaire page:", err)
		http.Error(w, "Unavailable", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; connect-src 'self'; img-src 'self' blob:; style-src 'unsafe-inline'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
	w.WriteHeader(status)
	_, _ = w.Write(buf.Bytes())
}
