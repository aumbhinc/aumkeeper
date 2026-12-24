package handlers

import (
	"errors"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Staff's side of the questionnaire (#1570), platform admins only.
//
//	GET  /admin/questionnaires              progress of each, and a new one
//	POST /admin/questionnaires              start one; its link is shown once
//	GET  /admin/questionnaires/{id}         answers, files, next step
//	POST /admin/questionnaires/{id}/link    a new link; the old one ends
//	POST /admin/questionnaires/{id}/stop    end the link
//	POST /admin/questionnaires/{id}/prepare what we have for one question
//	GET  /admin/questionnaires/{id}/file/{file}
//
// Staff can prepare a question but never answer one, and can't put an
// answer on the store.

type questionnaireAdminView struct {
	Nonce, Problem, Link, Search string
	Businesses                   map[int]string
	Templates                    []domain.QuestionnaireTemplate
	Rows                         []questionnaireRow
	Row                          questionnaireRow
	Advice                       []string
}

type questionnaireRow struct {
	Q            repository.Questionnaire
	Cards        []questionCard
	Done, Total  int
	Status, Next string
	Open, Unsure []string
}

func newQuestionnaireRow(q repository.Questionnaire, now time.Time) questionnaireRow {
	row := questionnaireRow{Q: q, Next: questionnaireNext(q, now)}
	row.Cards, row.Done = questionCards(q)
	row.Total = len(row.Cards)
	row.Open, row.Unsure = questionnaireMissing(q)
	switch {
	case q.Submitted != nil:
		row.Status = "Sent"
	case !q.Usable(now):
		row.Status = "Link ended"
	case q.StartedAt != nil:
		row.Status = "In progress"
	default:
		row.Status = "Not started"
	}
	return row
}

func NewQuestionnaireAdminHandler(pool *pgxpool.Pool, isAdmin func(email string) bool, baseURL string) http.Handler {
	base := strings.TrimRight(baseURL, "/")
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("X-Robots-Tag", "noindex, nofollow")
		acct, ok := AccountFrom(r.Context())
		if !ok || isAdmin == nil || pool == nil || !isAdmin(acct.User.Email) {
			http.NotFound(w, r)
			return
		}
		admin, now := acct.User.Email, time.Now()
		id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
		link := func(key string) string { return base + "/answers?k=" + key }
		if r.Method == http.MethodGet {
			switch {
			case r.PathValue("file") != "":
				file, _ := strconv.ParseInt(r.PathValue("file"), 10, 64)
				serveQuestionnaireFile(w, r, pool, 0, id, file)
			case id > 0:
				questionnaireAdminOne(w, r, pool, id, http.StatusOK, "", "")
			default:
				questionnaireAdminList(w, r, pool, http.StatusOK, "")
			}
			return
		}
		if s := r.Header.Get("Sec-Fetch-Site"); s != "" && s != "same-origin" {
			http.Error(w, "Invalid request origin", http.StatusForbidden)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 32<<10)
		if err := r.ParseForm(); err != nil {
			http.Error(w, "Invalid form", http.StatusBadRequest)
			return
		}
		var err error
		var key string
		switch path := strings.TrimPrefix(r.URL.Path, "/admin/questionnaires"); {
		case path == "":
			ws, _ := strconv.Atoi(r.PostForm.Get("business"))
			if id, key, err = repository.CreateQuestionnaire(r.Context(), pool, admin, ws, r.PostForm.Get("template"), now); err == nil {
				questionnaireAdminOne(w, r, pool, id, http.StatusCreated, link(key), "")
				return
			}
			if errors.Is(err, repository.ErrQuestionnaireExists) || errors.Is(err, repository.ErrNotFound) || errors.Is(err, repository.ErrProspectInvalid) {
				questionnaireAdminList(w, r, pool, http.StatusConflict, "Choose a business that has an owner and no questionnaire yet.")
				return
			}
		case strings.HasSuffix(path, "/link"):
			if key, err = repository.RenewQuestionnaire(r.Context(), pool, admin, id, now); err == nil {
				questionnaireAdminOne(w, r, pool, id, http.StatusOK, link(key), "")
				return
			}
		case strings.HasSuffix(path, "/stop"):
			err = repository.StopQuestionnaire(r.Context(), pool, admin, id, now)
		case strings.HasSuffix(path, "/prepare"):
			var problem string
			if problem, err = prepareQuestion(r, pool, admin, id); problem != "" {
				questionnaireAdminOne(w, r, pool, id, http.StatusUnprocessableEntity, "", problem)
				return
			}
		default:
			err = repository.ErrNotFound
		}
		switch {
		case err == nil:
			http.Redirect(w, r, "/admin/questionnaires/"+strconv.FormatInt(id, 10), http.StatusSeeOther)
		case errors.Is(err, repository.ErrNotFound):
			http.NotFound(w, r)
		case errors.Is(err, repository.ErrQuestionnaireSent), errors.Is(err, repository.ErrQuestionnaireChanged):
			questionnaireAdminOne(w, r, pool, id, http.StatusConflict, "", "The owner has already answered that question.")
		default:
			log.Printf("❌ questionnaire admin: %v", err)
			http.Error(w, "Could not save", http.StatusServiceUnavailable)
		}
	})
}

func prepareQuestion(r *http.Request, pool *pgxpool.Pool, admin string, id int64) (problem string, err error) {
	q, err := repository.QuestionnaireByID(r.Context(), pool, id)
	if err != nil {
		return "", err
	}
	t, _ := domain.QuestionnaireByKey(q.Template)
	ask, ok := t.Question(r.PostForm.Get("question"))
	if !ok {
		return "", repository.ErrNotFound
	}
	note := oneLine(r.PostForm.Get("note"))
	if utf8.RuneCountInString(note) > 300 || !utf8.ValidString(note) || strings.ContainsRune(note, 0) {
		return "Use a note of 300 characters or fewer.", nil
	}
	known := ""
	if ask.Kind != domain.AskFiles {
		if typed := typedAnswer(ask, r.PostForm); typed != "" && !(ask.Kind == domain.AskHours && noHours(r)) {
			if known, err = domain.NormalizeAnswer(ask, typed); err != nil {
				return domain.AnswerProblem(err), nil
			}
		}
	}
	return "", repository.PrepareQuestion(r.Context(), pool, admin, id, ask.Key, known, note)
}

func noHours(r *http.Request) bool {
	for k, v := range r.PostForm {
		if (strings.HasPrefix(k, "opens-") || strings.HasPrefix(k, "closes-") || strings.HasPrefix(k, "all-")) && len(v) > 0 && v[0] != "" {
			return false
		}
	}
	return true
}

func questionnaireAdminList(w http.ResponseWriter, r *http.Request, pool *pgxpool.Pool, status int, problem string) {
	v := questionnaireAdminView{Problem: problem, Search: strings.TrimSpace(r.URL.Query().Get("business")), Templates: domain.QuestionnaireTemplates}
	list, err := repository.ListQuestionnaires(r.Context(), pool)
	if err == nil && v.Search != "" {
		v.Businesses, err = repository.QuestionnaireBusinesses(r.Context(), pool, v.Search)
	}
	if err != nil {
		log.Printf("❌ questionnaire list: %v", err)
		http.Error(w, "Unavailable", http.StatusServiceUnavailable)
		return
	}
	for _, q := range list {
		v.Rows = append(v.Rows, newQuestionnaireRow(q, time.Now()))
	}
	renderQuestionnaire(w, status, "questionnaire_admin.html", &v, func(n string) { v.Nonce = n })
}

func questionnaireAdminOne(w http.ResponseWriter, r *http.Request, pool *pgxpool.Pool, id int64, status int, link, problem string) {
	q, err := repository.QuestionnaireByID(r.Context(), pool, id)
	if errors.Is(err, repository.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		log.Printf("❌ questionnaire: %v", err)
		http.Error(w, "Unavailable", http.StatusServiceUnavailable)
		return
	}
	v := questionnaireAdminView{Link: link, Problem: problem, Row: newQuestionnaireRow(q, time.Now()), Advice: questionnaireAdvice(q)}
	renderQuestionnaire(w, status, "questionnaire_admin_one.html", &v, func(n string) { v.Nonce = n })
}
