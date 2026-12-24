package handlers

import (
	"errors"
	"log"
	"net/http"
	"slices"
	"strconv"
	"time"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// The signed-in owner's side of the questionnaire (#1570). Owners only;
// anyone else gets 404.
//
//	GET  /online-store/answers            what was sent, and what to use
//	POST /online-store/answers            put the ticked answers on the store
//	GET  /online-store/answers/file/{id}  one of this business's files

type questionnaireOwnerView struct {
	Nonce, Problem, Next string
	Q                    repository.Questionnaire
	Use, Read            []questionnaireUse
	Logos                []repository.QuestionnaireFile
	Advice               []string
	Saved, HasStore      bool
	Menus                []menuBatch
}

// menuBatch is what the menu reader takes at once: one PDF, or a few photos.
type menuBatch []repository.QuestionnaireFile

func menuBatches(files []repository.QuestionnaireFile) (out []menuBatch) {
	var photos menuBatch
	for _, f := range files {
		if f.ContentType == "application/pdf" {
			out = append(out, menuBatch{f})
			continue
		}
		photos = append(photos, f)
	}
	for part := range slices.Chunk(photos, services.MaxMenuPhotos) {
		out = append(out, part)
	}
	return out
}

type questionnaireUse struct {
	questionCard
	Raw, Now, Kind string
	Same           bool
}

// NewQuestionnaireOwnerHandler serves the owner's side. menus says whether
// menus can be read into products (#1103).
func NewQuestionnaireOwnerHandler(pool *pgxpool.Pool, menus bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		acct, ok := AccountFrom(r.Context())
		if !ok || pool == nil || acct.Workspace == nil || acct.Role != domain.RoleOwner {
			http.NotFound(w, r)
			return
		}
		ws := acct.Workspace.ID
		if r.PathValue("id") != "" {
			id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
			serveQuestionnaireFile(w, r, pool, ws, 0, id)
			return
		}
		if r.Method == http.MethodGet {
			questionnaireOwnerPage(w, r, pool, menus, ws, http.StatusOK, "")
			return
		}
		if s := r.Header.Get("Sec-Fetch-Site"); s != "" && s != "same-origin" {
			http.Error(w, "Invalid request origin", http.StatusForbidden)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
		if err := r.ParseForm(); err != nil {
			http.Error(w, "Invalid form", http.StatusBadRequest)
			return
		}
		shown := map[string]string{}
		for _, k := range r.PostForm["use"] {
			shown[k] = formLines(r.PostForm.Get("value-" + k))
		}
		logo, _ := strconv.ParseInt(r.PostForm.Get("logo"), 10, 64)
		if logo > 0 {
			shown["logo"] = "files"
		}
		if len(shown) == 0 {
			questionnaireOwnerPage(w, r, pool, menus, ws, http.StatusBadRequest, "Tick what you want to use first.")
			return
		}
		err := repository.ApplyQuestionnaire(r.Context(), pool, acct.User.ID, ws, shown, logo, time.Now())
		switch {
		case err == nil:
			http.Redirect(w, r, "/online-store/answers?msg=saved", http.StatusSeeOther)
		case errors.Is(err, repository.ErrQuestionnaireChanged):
			questionnaireOwnerPage(w, r, pool, menus, ws, http.StatusConflict, "An answer changed after you opened this page, so nothing was saved. Check it again below.")
		case errors.Is(err, pgx.ErrNoRows):
			questionnaireOwnerPage(w, r, pool, menus, ws, http.StatusConflict, "Set up your online store first. Then come back here.")
		case errors.Is(err, repository.ErrNotFound), errors.Is(err, repository.ErrProspectInvalid):
			http.NotFound(w, r)
		default:
			log.Printf("❌ questionnaire apply: %v", err)
			questionnaireOwnerPage(w, r, pool, menus, ws, http.StatusServiceUnavailable, "Nothing was saved. Try again in a minute.")
		}
	})
}

func questionnaireOwnerPage(w http.ResponseWriter, r *http.Request, pool *pgxpool.Pool, menus bool, ws, status int, problem string) {
	q, err := repository.QuestionnaireForWorkspace(r.Context(), pool, ws)
	if errors.Is(err, repository.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	v := questionnaireOwnerView{Problem: problem, Saved: r.URL.Query().Get("msg") == "saved", Q: q}
	var store repository.Storefront
	var hours string
	var prep int
	if err == nil {
		store, err = repository.OwnerStorefront(r.Context(), pool, ws)
		v.HasStore = err == nil
		if errors.Is(err, pgx.ErrNoRows) {
			err = nil
		}
	}
	if err == nil && v.HasStore {
		hours, prep, err = repository.StoreHoursText(r.Context(), pool, ws)
	}
	if err != nil {
		log.Printf("❌ questionnaire owner page: %v", err)
		http.Error(w, "This page can't be shown right now. Try again in a minute.", http.StatusServiceUnavailable)
		return
	}
	current := map[string]string{"name": store.DisplayName, "address": store.PickupAddress, "phone": store.PublicPhone, "hours": hours}
	if prep > 0 {
		current["prep"] = strconv.Itoa(prep) + " minutes"
	}
	if q.Submitted != nil {
		cards, _ := questionCards(q)
		for _, c := range cards {
			u := questionnaireUse{questionCard: c, Raw: c.Value(), Now: current[c.Key], Kind: c.Question.Kind}
			u.Same = u.Now == c.Text
			if c.Applies && c.Question.Kind != domain.AskFiles && u.Raw != "" {
				v.Use = append(v.Use, u)
			} else {
				v.Read = append(v.Read, u)
			}
		}
		v.Logos, v.Advice = q.FilesOf("logo"), questionnaireAdvice(q)
	}
	if menus {
		v.Menus = menuBatches(q.FilesOf("menu"))
	}
	renderQuestionnaire(w, status, "questionnaire_owner.html", &v, func(n string) { v.Nonce = n })
}

func serveQuestionnaireFile(w http.ResponseWriter, r *http.Request, pool *pgxpool.Pool, ws int, questionnaire, file int64) {
	data, kind, err := repository.QuestionnaireFileData(r.Context(), pool, ws, questionnaire, file)
	if err != nil {
		if !errors.Is(err, repository.ErrNotFound) {
			log.Printf("❌ questionnaire file: %v", err)
		}
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", kind)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox")
	if kind == "application/pdf" { // someone else's PDF opens outside the site
		w.Header().Set("Content-Disposition", `attachment; filename="menu.pdf"`)
	}
	_, _ = w.Write(data)
}
