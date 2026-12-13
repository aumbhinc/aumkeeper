package handlers

import (
	"errors"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"aumkeeper/internal/config"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/services"
)

// ChecklistsHandler serves the daily checklists:
//
//	GET  /checklists                see today’s progress and manage lists (owners and admins)
//	POST /checklists                create or update a list
//	POST /checklists/{id}/archive   remove a list (its history is kept)
//	POST /checklists/tick           tick or untick an item today (anyone)
type ChecklistsHandler struct {
	Renderer *render.Renderer
	Service  *services.ChecklistService // nil without a database
}

func NewChecklistsHandler(r *render.Renderer, svc *services.ChecklistService) *ChecklistsHandler {
	return &ChecklistsHandler{Renderer: r, Service: svc}
}

var checklistNotices = map[string]string{
	"saved":    "Checklist saved. Your team sees it in My Day.",
	"archived": "Checklist removed. Past ticks are kept.",
}

func (h *ChecklistsHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.URL.Path == "/checklists" && r.Method == http.MethodGet:
		v := render.ChecklistsView{Notice: checklistNotices[r.URL.Query().Get("msg")]}
		switch r.URL.Query().Get("err") {
		case "checklist":
			v.Error = "That step is no longer on the checklist."
		case "failed":
			v.Error = "The step could not be updated. Please try again."
		}
		h.show(w, r, http.StatusOK, v)
	case r.URL.Path == "/checklists" && r.Method == http.MethodPost:
		h.save(w, r)
	case r.URL.Path == "/checklists/tick" && r.Method == http.MethodPost:
		h.tick(w, r)
	case r.Method == http.MethodPost && r.PathValue("id") != "":
		h.archive(w, r)
	default:
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
	}
}

func (h *ChecklistsHandler) show(w http.ResponseWriter, r *http.Request, status int, v render.ChecklistsView) {
	data := &render.RenderData{Title: "Daily checklists", Description: "Opening, closing and other lists your team ticks every day", Page: "checklists", Account: accountFor(r)}
	acct, ok := AccountFrom(r.Context())
	if ok && !acct.CanManageTeam() {
		http.Redirect(w, r, "/myday", http.StatusSeeOther)
		return
	}
	if h.Service == nil || !ok {
		v.Unavailable = true
	} else if lists, err := h.Service.ForToday(r.Context(), acct); err != nil {
		log.Println("❌ checklists:", err)
		v.Unavailable = true
	} else {
		v.Today = ChecklistCards(lists, config.BusinessLocation(r.Context(), config.Location()))
		for _, card := range v.Today {
			v.StepsDone += card.Done
			v.StepsRemaining += card.Total - card.Done
		}
		for _, c := range lists {
			e := render.ChecklistEdit{ID: c.ID, Name: c.Name, Count: len(c.Items)}
			if v.ErrorID == c.ID && v.New.ID == c.ID && v.Error != "" {
				e = v.New // keep what they typed
			}
			lines := make([]string, len(c.Items))
			for i, it := range c.Items {
				lines[i] = it.Title
			}
			if e.Lines == "" {
				e.Lines = strings.Join(lines, "\n")
			}
			v.Lists = append(v.Lists, e)
		}
		if len(lists) == 0 {
			for _, c := range domain.StarterChecklists {
				lines := make([]string, len(c.Items))
				for i, it := range c.Items {
					lines[i] = it.Title
				}
				v.Starters = append(v.Starters, render.ChecklistEdit{Name: c.Name, Lines: strings.Join(lines, "\n"), Count: len(lines)})
			}
		}
	}
	if v.ErrorID != -1 || v.Error == "" {
		v.New = render.ChecklistEdit{}
	}
	data.Checklists = v
	h.Renderer.RenderStatus(w, status, "checklists", data)
}

func (h *ChecklistsHandler) save(w http.ResponseWriter, r *http.Request) {
	if h.Service == nil {
		http.Error(w, "Unavailable right now.", http.StatusServiceUnavailable)
		return
	}
	acct, _ := AccountFrom(r.Context())
	id, _ := strconv.Atoi(r.PostFormValue("id"))
	name, lines := r.PostFormValue("name"), r.PostFormValue("items")
	saved, err := h.Service.Save(r.Context(), acct, id, name, lines)
	switch {
	case errors.Is(err, services.ErrForbidden):
		http.Error(w, "Only owners and admins can change checklists.", http.StatusForbidden)
	case errors.Is(err, services.ErrChecklistName), errors.Is(err, services.ErrChecklistItems),
		errors.Is(err, services.ErrTooManyLists), errors.Is(err, services.ErrChecklistMissing):
		errID := id
		if id == 0 {
			errID = -1
		}
		h.show(w, r, http.StatusUnprocessableEntity, render.ChecklistsView{
			Error: sentence(err.Error()), ErrorID: errID,
			New: render.ChecklistEdit{ID: id, Name: name, Lines: lines},
		})
	case err != nil:
		log.Println("❌ save checklist:", err)
		h.show(w, r, http.StatusInternalServerError, render.ChecklistsView{
			Error: "That didn't save. Please try again.", ErrorID: -1,
			New: render.ChecklistEdit{ID: id, Name: name, Lines: lines},
		})
	default:
		http.Redirect(w, r, "/checklists?msg=saved#list-"+strconv.Itoa(saved), http.StatusSeeOther)
	}
}

func (h *ChecklistsHandler) archive(w http.ResponseWriter, r *http.Request) {
	if h.Service == nil || r.URL.Path != "/checklists/"+r.PathValue("id")+"/archive" {
		http.NotFound(w, r)
		return
	}
	acct, _ := AccountFrom(r.Context())
	id, _ := strconv.Atoi(r.PathValue("id"))
	err := h.Service.Archive(r.Context(), acct, id)
	switch {
	case errors.Is(err, services.ErrForbidden):
		http.Error(w, "Only owners and admins can change checklists.", http.StatusForbidden)
	case errors.Is(err, services.ErrChecklistMissing):
		http.Redirect(w, r, "/checklists", http.StatusSeeOther)
	case err != nil:
		log.Println("❌ archive checklist:", err)
		http.Error(w, "That didn't work. Please try again.", http.StatusInternalServerError)
	default:
		http.Redirect(w, r, "/checklists?msg=archived", http.StatusSeeOther)
	}
}

func (h *ChecklistsHandler) tick(w http.ResponseWriter, r *http.Request) {
	next := safeNext(r.PostFormValue("next"), "/myday")
	if h.Service == nil {
		http.Error(w, "Unavailable right now.", http.StatusServiceUnavailable)
		return
	}
	acct, _ := AccountFrom(r.Context())
	item, _ := strconv.Atoi(r.PostFormValue("item"))
	err := h.Service.Tick(r.Context(), acct, item, r.PostFormValue("done") == "1")
	switch {
	case errors.Is(err, services.ErrChecklistMissing):
		http.Redirect(w, r, withQuery(next, "err=checklist"), http.StatusSeeOther)
	case err != nil:
		log.Println("❌ tick checklist:", err)
		http.Redirect(w, r, withQuery(next, "err=failed"), http.StatusSeeOther)
	default:
		http.Redirect(w, r, next+"#item-"+strconv.Itoa(item), http.StatusSeeOther)
	}
}

// ChecklistCards turns today's checklists into the shared progress cards.
func ChecklistCards(lists []domain.Checklist, loc *time.Location) []render.ChecklistCard {
	if loc == nil {
		loc = time.UTC
	}
	cards := make([]render.ChecklistCard, 0, len(lists))
	for _, c := range lists {
		if len(c.Items) == 0 {
			continue
		}
		card := render.ChecklistCard{ID: c.ID, Name: c.Name, Done: c.DoneCount(), Total: len(c.Items), Complete: c.Complete()}
		card.Percent = card.Done * 100 / card.Total
		for _, it := range c.Items {
			line := render.ChecklistLine{ID: it.ID, Title: it.Title, Done: it.Done, DoneBy: it.DoneBy}
			if it.Done {
				line.DoneAt = it.DoneAt.In(loc).Format("3:04 PM")
			}
			card.Items = append(card.Items, line)
		}
		cards = append(cards, card)
	}
	return cards
}

// withQuery adds a query parameter to a local path.
func withQuery(path, kv string) string {
	if i := strings.IndexByte(path, '#'); i >= 0 {
		path = path[:i]
	}
	if strings.Contains(path, "?") {
		return path + "&" + kv
	}
	return path + "?" + kv
}
