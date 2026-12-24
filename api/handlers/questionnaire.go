package handlers

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"aumkeeper/internal/domain"
	mailer "aumkeeper/internal/mail"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"

	"github.com/jackc/pgx/v5/pgxpool"
)

// The owner's questionnaire (#1570), opened from a private link without
// signing in:
//
//	GET  /answers?k={key}   keeps the key in a private cookie, then the page
//	GET  /answers           the questions
//	POST /answers/save      one answer: confirm, save, unsure or none
//	POST /answers/file      photos or a menu for one question
//	POST /answers/file/remove
//	POST /answers/send      name and consent
//	POST /answers/reopen    change something after sending
//
// The key travels in the query because query strings are never logged, and
// leaves the address bar at once. Nothing here changes the store.

const (
	questionnaireCookie  = "aum_answers"
	questionnaireConsent = "I'm the owner, or the owner asked me to answer. AumKeeper's team may read these answers and photos to help set up this store. Nothing goes on the store until the owner signs in and approves it."
)

// QuestionnaireHandler serves the link's pages.
type QuestionnaireHandler struct {
	Pool   *pgxpool.Pool
	Secure bool
	// Notify tells AumKeeper's team that a business sent its answers.
	Notify func(ctx context.Context, q repository.Questionnaire)
	limit  *RateLimiter
}

func NewQuestionnaireHandler(pool *pgxpool.Pool, secure bool, notify func(context.Context, repository.Questionnaire)) *QuestionnaireHandler {
	return &QuestionnaireHandler{Pool: pool, Secure: secure, Notify: notify, limit: NewRateLimiter(90, time.Minute)}
}

// questionCard is one question as a page shows it.
type questionCard struct {
	domain.Question
	repository.QuestionnaireAnswer
	N, ID              int64
	KnownText, Text    string
	Days               []hoursRow
	AllOpens, AllClose string
	Uploads            []questionUpload
	Problem            string
	Locked             bool
}

// Done reports whether the owner dealt with the question.
func (c questionCard) Done() bool { return c.State != domain.AnswerOpen }

// Suggested reports whether what is shown is only the template's suggestion.
func (c questionCard) Suggested() bool { return c.KnownFrom == "staff" && c.Known == c.Suggest }

// Prefill is what the input starts with.
func (c questionCard) Prefill() string {
	if v := c.Value(); v != "" {
		return v
	}
	return c.Known
}

type questionUpload struct {
	Kind, Label string
	PDF         bool
	Files       []repository.QuestionnaireFile
}

type hoursRow struct {
	Day           int
	Name          string
	Opens, Closes string
}

type questionnaireView struct {
	Q                       repository.Questionnaire
	Cards                   []questionCard
	Done, Total             int
	Nonce, Consent, Problem string
	Sent, CanReopen         bool
}

// Percent is how much is answered.
func (v questionnaireView) Percent() int { return v.Done * 100 / max(1, v.Total) }

func questionCards(q repository.Questionnaire) (cards []questionCard, done int) {
	t, _ := domain.QuestionnaireByKey(q.Template)
	for i, ask := range t.Questions {
		a, ok := q.Answers[ask.Key]
		if !ok {
			a = repository.QuestionnaireAnswer{Question: ask.Key, State: domain.AnswerOpen}
		}
		c := questionCard{Question: ask, QuestionnaireAnswer: a, N: int64(i + 1), ID: q.ID,
			KnownText: domain.AnswerText(ask, a.Known), Text: domain.AnswerText(ask, a.Answer), Locked: q.Submitted != nil}
		if ask.Kind == domain.AskHours {
			c.fillHours()
		}
		for _, k := range ask.Files {
			c.Uploads = append(c.Uploads, questionUpload{Kind: k, Label: domain.QuestionnaireFileKinds[k], PDF: k == "menu", Files: q.FilesOf(k)})
		}
		if c.Done() {
			done++
		}
		cards = append(cards, c)
	}
	return cards, done
}

// fillHours sets the form's times: one pair when every day is the same.
func (c *questionCard) fillHours() {
	hours, _ := domain.DecodeHours(c.Prefill())
	c.Days = make([]hoursRow, 7)
	same := len(hours) == 7
	for i := range c.Days {
		d := (i + 1) % 7
		c.Days[i] = hoursRow{Day: d, Name: time.Weekday(d).String()}
	}
	for _, h := range hours {
		row := &c.Days[(int(h.Weekday)+6)%7]
		row.Opens, row.Closes = clockInput(h.Opens), clockInput(h.Closes%1440)
		same = same && h.Opens == hours[0].Opens && h.Closes == hours[0].Closes
	}
	if same {
		c.AllOpens, c.AllClose = c.Days[0].Opens, c.Days[0].Closes
		for i := range c.Days {
			c.Days[i].Opens, c.Days[i].Closes = "", ""
		}
	}
}

func (h *QuestionnaireHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("X-Robots-Tag", "noindex, nofollow")
	if h.Pool == nil {
		http.NotFound(w, r)
		return
	}
	if !h.limit.Allow(clientIP(r)) {
		h.problem(w, r, http.StatusTooManyRequests, "Too many tries. Wait a minute, then go on. Your answers are saved.")
		return
	}
	if r.Method == http.MethodGet {
		if key := r.URL.Query().Get("k"); key != "" {
			h.open(w, r, key)
			return
		}
		h.page(w, r, http.StatusOK, "", "")
		return
	}
	// The cookie is SameSite; this also stops a sibling site on the domain.
	if s := r.Header.Get("Sec-Fetch-Site"); s != "" && s != "same-origin" {
		http.Error(w, "Invalid request origin", http.StatusForbidden)
		return
	}
	switch r.URL.Path {
	case "/answers/save":
		h.save(w, r)
	case "/answers/file":
		h.upload(w, r)
	case "/answers/file/remove":
		h.remove(w, r)
	case "/answers/send":
		h.send(w, r)
	case "/answers/reopen":
		h.done(w, r, "", repository.ReopenQuestionnaire(r.Context(), h.Pool, h.key(r), seenQuestionnaire(r), time.Now()))
	default:
		http.NotFound(w, r)
	}
}

func (h *QuestionnaireHandler) key(r *http.Request) string {
	c, err := r.Cookie(questionnaireCookie)
	if err != nil {
		return ""
	}
	return c.Value
}

func (h *QuestionnaireHandler) open(w http.ResponseWriter, r *http.Request, key string) {
	q, err := repository.QuestionnaireByKey(r.Context(), h.Pool, key, time.Now())
	if err != nil {
		h.failed(w, r, "", err)
		return
	}
	http.SetCookie(w, &http.Cookie{Name: questionnaireCookie, Value: key, Path: "/answers", Expires: q.ExpiresAt, HttpOnly: true, Secure: h.Secure, SameSite: http.SameSiteLaxMode})
	http.Redirect(w, r, "/answers", http.StatusSeeOther)
}

func (h *QuestionnaireHandler) page(w http.ResponseWriter, r *http.Request, status int, question, problem string) {
	q, err := repository.QuestionnaireByKey(r.Context(), h.Pool, h.key(r), time.Now())
	if err != nil {
		if !errors.Is(err, repository.ErrQuestionnaireGone) {
			log.Printf("❌ questionnaire: %v", err)
			h.problem(w, r, http.StatusServiceUnavailable, "This page can't be shown right now. Your answers are safe. Try again in a minute.")
			return
		}
		h.problem(w, r, http.StatusNotFound, "This link has ended or isn't complete. Open the newest link you were sent, or ask us for a new one.")
		return
	}
	v := questionnaireView{Q: q, Consent: questionnaireConsent, Sent: q.Submitted != nil, CanReopen: q.Submitted != nil}
	v.Cards, v.Done = questionCards(q)
	v.Total = len(v.Cards)
	for i := range v.Cards {
		if v.Cards[i].Key == question {
			v.Cards[i].Problem = problem
		}
		if v.Cards[i].AppliedAt != nil {
			v.CanReopen = false
		}
	}
	if question == "" {
		v.Problem = problem
	}
	renderQuestionnaire(w, status, "questionnaire.html", &v, func(n string) { v.Nonce = n })
}

// renderQuestionnaire writes a page whose only scripts carry a fresh nonce.
func renderQuestionnaire(w http.ResponseWriter, status int, name string, v any, nonce func(string)) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		http.Error(w, "Unavailable", http.StatusServiceUnavailable)
		return
	}
	n := base64.RawURLEncoding.EncodeToString(b)
	nonce(n)
	var buf bytes.Buffer
	if err := commercePages.ExecuteTemplate(&buf, name, v); err != nil {
		log.Printf("❌ questionnaire page: %v", err)
		http.Error(w, "Unavailable", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'self'; font-src 'self'; img-src 'self'; connect-src 'self'; script-src 'nonce-"+n+"'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'")
	w.WriteHeader(status)
	_, _ = w.Write(buf.Bytes())
}

func (h *QuestionnaireHandler) problem(w http.ResponseWriter, r *http.Request, status int, text string) {
	if answersJSON(r) {
		questionnaireJSON(w, status, map[string]any{"error": text})
		return
	}
	v := struct{ Nonce, Text string }{Text: text}
	renderQuestionnaire(w, status, "questionnaire_message.html", &v, func(n string) { v.Nonce = n })
}

func answersJSON(r *http.Request) bool { return r.Header.Get("Accept") == "application/json" }

func questionnaireJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func seenQuestionnaire(r *http.Request) int64 {
	id, _ := strconv.ParseInt(r.PostFormValue("id"), 10, 64)
	return id
}

// asked finds the question a form is about.
func (h *QuestionnaireHandler) asked(r *http.Request) (domain.Question, error) {
	q, err := repository.QuestionnaireByKey(r.Context(), h.Pool, h.key(r), time.Now())
	if err != nil {
		return domain.Question{}, err
	}
	t, _ := domain.QuestionnaireByKey(q.Template)
	ask, ok := t.Question(r.PostFormValue("question"))
	if !ok {
		return ask, repository.ErrNotFound
	}
	return ask, nil
}

func (h *QuestionnaireHandler) save(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 32<<10)
	if err := r.ParseForm(); err != nil {
		h.problem(w, r, http.StatusBadRequest, "That didn't arrive in full. Go back and try again.")
		return
	}
	ask, err := h.asked(r)
	if err != nil {
		h.failed(w, r, "", err)
		return
	}
	ctx, key, id, now := r.Context(), h.key(r), seenQuestionnaire(r), time.Now()
	switch do := r.PostFormValue("do"); {
	case do == "confirm" && ask.Kind != domain.AskFiles:
		err = repository.ConfirmQuestion(ctx, h.Pool, key, id, ask.Key, formLines(r.PostFormValue("shown")), now)
	case do == "unsure":
		err = repository.AnswerQuestion(ctx, h.Pool, key, id, ask.Key, "", now)
	case do == "none" && ask.Kind == domain.AskFiles:
		err = repository.AnswerQuestion(ctx, h.Pool, key, id, ask.Key, "none", now)
	case (do == "yes" || do == "no") && ask.Kind == domain.AskYesNo:
		err = repository.AnswerQuestion(ctx, h.Pool, key, id, ask.Key, do, now)
	default:
		var value string
		if value, err = domain.NormalizeAnswer(ask, typedAnswer(ask, r.PostForm)); err == nil {
			err = repository.AnswerQuestion(ctx, h.Pool, key, id, ask.Key, value, now)
		}
	}
	h.done(w, r, ask.Key, err)
}

// formLines undoes what browsers do to a form's line breaks: they send every
// one as CR LF, and answers are stored with LF.
func formLines(s string) string { return strings.ReplaceAll(s, "\r\n", "\n") }

// typedAnswer is what the form's inputs say; hours come from several.
func typedAnswer(ask domain.Question, form url.Values) string {
	if ask.Kind != domain.AskHours {
		return form.Get("answer")
	}
	days := url.Values{}
	any := false
	for d := range 7 {
		for _, k := range []string{"opens-", "closes-"} {
			v := form.Get(k + strconv.Itoa(d))
			days.Set(k+strconv.Itoa(d), v)
			any = any || v != ""
		}
	}
	if !any && (form.Get("all-opens") != "" || form.Get("all-closes") != "") {
		for d := range 7 {
			days.Set("opens-"+strconv.Itoa(d), form.Get("all-opens"))
			days.Set("closes-"+strconv.Itoa(d), form.Get("all-closes"))
		}
	}
	hours, _, _, ok := parsePickupHours(days)
	if !ok || len(hours) == 0 {
		return "invalid"
	}
	return domain.EncodeHours(hours)
}

func (h *QuestionnaireHandler) upload(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 2*services.MaxQuestionnaireUpload)
	if err := r.ParseMultipartForm(1 << 20); err != nil {
		h.problem(w, r, http.StatusRequestEntityTooLarge, "Those photos are too large together. Send them one at a time.")
		return
	}
	defer r.MultipartForm.RemoveAll()
	ask, err := h.asked(r)
	if err != nil {
		h.failed(w, r, "", err)
		return
	}
	kind, ok := r.PostFormValue("kind"), false
	for _, k := range ask.Files {
		ok = ok || k == kind
	}
	files := r.MultipartForm.File["file"]
	if !ok || len(files) == 0 {
		h.failed(w, r, ask.Key, &services.ImageError{Msg: "Choose a photo first."})
		return
	}
	for _, head := range files {
		f, err := head.Open()
		if err == nil {
			var data []byte
			data, err = io.ReadAll(io.LimitReader(f, services.MaxQuestionnaireUpload+1))
			f.Close()
			if err == nil {
				var kept []byte
				var contentType string
				if kept, contentType, err = services.PrepareQuestionnaireFile(data, kind == "menu"); err == nil {
					err = repository.AddQuestionnaireFile(r.Context(), h.Pool, h.key(r), seenQuestionnaire(r), ask.Key, kind, contentType, kept, time.Now())
				}
			}
		}
		if err != nil {
			h.failed(w, r, ask.Key, err)
			return
		}
	}
	h.done(w, r, ask.Key, nil)
}

func (h *QuestionnaireHandler) remove(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	ask, err := h.asked(r)
	if err == nil {
		file, _ := strconv.ParseInt(r.PostFormValue("file"), 10, 64)
		err = repository.RemoveQuestionnaireFile(r.Context(), h.Pool, h.key(r), seenQuestionnaire(r), file, ask.Key, ask.Files, time.Now())
	}
	h.done(w, r, ask.Key, err)
}

func (h *QuestionnaireHandler) send(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	name := strings.Join(strings.Fields(r.PostFormValue("name")), " ")
	if name == "" || utf8.RuneCountInString(name) > 120 || !utf8.ValidString(name) || strings.ContainsRune(name, 0) || r.PostFormValue("consent") != "yes" {
		h.page(w, r, http.StatusBadRequest, "", "Type your name and tick the box, then send.")
		return
	}
	key, now := h.key(r), time.Now()
	if err := repository.SubmitQuestionnaire(r.Context(), h.Pool, key, seenQuestionnaire(r), name, questionnaireConsent, now); err != nil {
		if errors.Is(err, repository.ErrQuestionnaireSent) { // a second tap
			err = nil
		}
		h.done(w, r, "", err)
		return
	}
	if q, err := repository.QuestionnaireByKey(r.Context(), h.Pool, key, now); err == nil && h.Notify != nil {
		h.Notify(r.Context(), q)
	}
	h.done(w, r, "", nil)
}

// done answers a script with the question's new state, and a plain form by
// going back to the page at that question.
func (h *QuestionnaireHandler) done(w http.ResponseWriter, r *http.Request, question string, err error) {
	if err != nil {
		h.failed(w, r, question, err)
		return
	}
	if !answersJSON(r) {
		to := "/answers"
		if question != "" {
			to += "#q-" + question
		}
		http.Redirect(w, r, to, http.StatusSeeOther)
		return
	}
	q, err := repository.QuestionnaireByKey(r.Context(), h.Pool, h.key(r), time.Now())
	if err != nil {
		h.failed(w, r, question, err)
		return
	}
	cards, n := questionCards(q)
	for _, c := range cards {
		if c.Key == question {
			questionnaireJSON(w, http.StatusOK, map[string]any{"done": n, "total": len(cards), "state": c.State, "text": c.Text})
			return
		}
	}
	questionnaireJSON(w, http.StatusOK, map[string]any{"done": n, "total": len(cards)})
}

func (h *QuestionnaireHandler) failed(w http.ResponseWriter, r *http.Request, question string, err error) {
	var pic *services.ImageError
	status, text := http.StatusServiceUnavailable, "That couldn't be saved just now. Try again in a minute."
	switch {
	case errors.Is(err, domain.ErrAnswer):
		status, text = http.StatusUnprocessableEntity, domain.AnswerProblem(err)
	case errors.As(err, &pic):
		status, text = http.StatusUnprocessableEntity, pic.Msg
	case errors.Is(err, repository.ErrQuestionnaireGone):
		h.problem(w, r, http.StatusNotFound, "This link has ended or isn't complete. Open the newest link you were sent, or ask us for a new one.")
		return
	case errors.Is(err, repository.ErrNotFound):
		status, text = http.StatusBadRequest, "That question isn't here any more. Reload the page."
	case errors.Is(err, repository.ErrQuestionnaireChanged):
		status, text = http.StatusConflict, "We updated this while the page was open. Reload, then check it again."
	case errors.Is(err, repository.ErrQuestionnaireSent):
		status, text = http.StatusConflict, "These answers were already sent. Reload the page to see them."
	case errors.Is(err, repository.ErrQuestionnaireFull):
		status, text = http.StatusConflict, fmt.Sprintf("You've sent %d files, the most we can take here. Remove one to add another.", repository.MaxQuestionnaireFiles)
	default:
		log.Printf("❌ questionnaire: %v", err)
	}
	if answersJSON(r) {
		questionnaireJSON(w, status, map[string]any{"error": text})
		return
	}
	h.page(w, r, status, question, text)
}

// QuestionnaireNotifier emails AumKeeper's team when answers arrive. The
// email holds no answers, only where to read them.
func QuestionnaireNotifier(m mailer.Mailer, to, baseURL string) func(context.Context, repository.Questionnaire) {
	return func(ctx context.Context, q repository.Questionnaire) {
		log.Printf("📋 questionnaire %d sent by workspace %d", q.ID, q.WorkspaceID)
		if m == nil || to == "" {
			return
		}
		cards, done := questionCards(q)
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
		defer cancel()
		err := m.Send(ctx, mailer.Message{To: to, Subject: oneLine(q.Business) + " sent their answers",
			Body: fmt.Sprintf("%s answered %d of %d questions and sent %d files.\n\nNext: %s\n\nRead them: %s/admin/questionnaires/%d\n",
				oneLine(q.Business), done, len(cards), len(q.Files), questionnaireNext(q, time.Now()), strings.TrimRight(baseURL, "/"), q.ID)})
		if err != nil {
			log.Printf("❌ questionnaire %d email: %v", q.ID, err)
		}
	}
}
