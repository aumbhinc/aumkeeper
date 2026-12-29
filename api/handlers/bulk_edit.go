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
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
)

// BulkEditHandler changes many existing records at once (#1708):
//
//	GET  /bulk-edit/{kind}             choose records and what to change
//	POST /bulk-edit/{kind}/check       prepare the change; saves no record
//	GET  /bulk-edit/{kind}/{id}        every value before and after
//	POST /bulk-edit/{kind}/{id}/apply  make the change
//	POST /bulk-edit/{kind}/{id}/undo   put the old values back
//
// Owners and admins only. The kinds are in repository.BulkKinds.
type BulkEditHandler struct {
	Renderer *render.Renderer
	Repo     *repository.BulkEditRepository
	Location *time.Location
}

const (
	bulkEditPath  = "/bulk-edit/"
	bulkEditPage  = 200 // records on one page
	bulkEditLines = 200 // records listed on the check page
	bulkEditPast  = 10
)

func NewBulkEditHandler(r *render.Renderer, repo *repository.BulkEditRepository, loc *time.Location) *BulkEditHandler {
	return &BulkEditHandler{Renderer: r, Repo: repo, Location: loc}
}

// Register adds the routes, each wrapped (sign-in) by wrap.
func (h *BulkEditHandler) Register(mux Router, wrap func(http.Handler) http.Handler) {
	mux.Handle("GET /bulk-edit/{kind}", wrap(h))
	mux.Handle("POST /bulk-edit/{kind}/check", wrap(h))
	mux.Handle("GET /bulk-edit/{kind}/{id}", wrap(h))
	mux.Handle("POST /bulk-edit/{kind}/{id}/apply", wrap(h))
	mux.Handle("POST /bulk-edit/{kind}/{id}/undo", wrap(h))
}

const bulkEditOwners = "Only an owner or administrator can change several records at once."

func (h *BulkEditHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	acct, ok := AccountFrom(r.Context())
	if !ok || !acct.CanManageTeam() {
		http.Error(w, bulkEditOwners, http.StatusForbidden)
		return
	}
	k, ok := repository.BulkKindOf(r.PathValue("kind"))
	if !ok {
		http.NotFound(w, r)
		return
	}
	if r.Method == http.MethodPost {
		r.Body = http.MaxBytesReader(w, r.Body, 256<<10)
		if err := r.ParseForm(); err != nil {
			http.Error(w, "Invalid form submission.", http.StatusBadRequest)
			return
		}
	}
	k, err := h.Repo.WithPeople(r.Context(), acct.Workspace.ID, k)
	if err != nil {
		h.broken(w, "staff", err)
		return
	}
	if r.PathValue("id") == "" {
		if r.Method == http.MethodPost {
			h.check(w, r, k, acct)
		} else {
			h.choose(w, r, k, r.URL.Query(), nil, "")
		}
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		http.NotFound(w, r)
		return
	}
	switch {
	case r.Method != http.MethodPost:
		h.show(w, r, k, id, http.StatusOK, "")
	case strings.HasSuffix(r.URL.Path, "/undo"):
		h.finish(w, r, k, id, h.Repo.Undo(r.Context(), acct.Workspace.ID, k, id, acct.User))
	default:
		h.finish(w, r, k, id, h.Repo.Apply(r.Context(), acct.Workspace.ID, k, id, acct.User))
	}
}

func (h *BulkEditHandler) render(w http.ResponseWriter, r *http.Request, status int, k repository.BulkKind, v render.BulkEditView) {
	v.Path, v.Kind, v.Back, v.Title, v.One, v.Many = bulkEditPath+k.Key, k.Key, k.Back, k.Title, k.One, k.Many
	page := map[string]string{"staff": "staffs", "customers": "customers", "suppliers": "purchasing", "tasks": "staffs"}[k.Key]
	h.Renderer.RenderStatus(w, status, "bulkedit", &render.RenderData{
		Title: "Change several " + k.Many, Page: page, Account: accountFor(r), BulkEdit: v,
	})
}

// bulkFilter reads the search from a page address or a form.
func bulkFilter(k repository.BulkKind, q url.Values) repository.BulkFilter {
	f := repository.BulkFilter{Search: strings.TrimSpace(strings.ToValidUTF8(q.Get("q"), ""))}
	if len(f.Search) > 200 {
		f.Search = strings.ToValidUTF8(f.Search[:200], "")
	}
	if s := q.Get("show"); k.HasStatus() && (s == "active" || s == "inactive") {
		f.Status = s
	}
	return f
}

// choose shows the records. problem and ticked bring back a form that could
// not be used, with what was typed in q.
func (h *BulkEditHandler) choose(w http.ResponseWriter, r *http.Request, k repository.BulkKind, q url.Values, ticked map[int64]bool, problem string) {
	field, ok := k.Field(q.Get("field"))
	if !ok {
		field = k.Fields[0]
	}
	by := bulkFilter(k, q)
	link := func(field string, page int) string {
		v := url.Values{"field": {field}}
		if by.Search != "" {
			v.Set("q", by.Search)
		}
		if by.Status != "" {
			v.Set("show", by.Status)
		}
		if page > 1 {
			v.Set("page", strconv.Itoa(page))
		}
		return bulkEditPath + k.Key + "?" + v.Encode()
	}
	page, _ := strconv.Atoi(q.Get("page"))
	page = min(max(page, 1), domain.BulkEditMax)
	ctx, ws := r.Context(), workspaceID(r)
	records, total, err := h.Repo.Records(ctx, ws, k, field, by, bulkEditPage, (page-1)*bulkEditPage)
	if err != nil {
		h.broken(w, "list", err)
		return
	}
	recent, err := h.Repo.Recent(ctx, ws, k, bulkEditPast)
	if err != nil {
		h.broken(w, "recent", err)
		return
	}
	v := render.BulkEditView{
		Problem: problem, Field: field.Key, FieldLabel: field.Label, Number: field.Number, Text: field.Text(), Max: field.Max, People: field.People, Date: field.Date, Days: q.Get("days"), Way: q.Get("way"),
		Action: q.Get("action"), Find: q.Get("find"), Value: q.Get("value"), All: q.Get("scope") == "all",
		Search: by.Search, Status: by.Status, HasStatus: k.HasStatus(),
		Total: total, CountText: k.Count(total),
	}
	if len(records) > 0 {
		v.First = (page-1)*bulkEditPage + 1
		v.Last = v.First + len(records) - 1
	}
	if page > 1 {
		v.PrevURL = link(field.Key, page-1)
	}
	if v.Last > 0 && v.Last < total {
		v.NextURL = link(field.Key, page+1)
	}
	for _, f := range k.Fields {
		v.Fields = append(v.Fields, render.BulkEditTab{Key: f.Key, Label: f.Label, URL: link(f.Key, 1), Current: f.Key == field.Key})
	}
	for _, o := range field.Options {
		v.Options = append(v.Options, render.BulkEditOption{Value: o.Value, Label: o.Label})
	}
	for _, rec := range records {
		v.Records = append(v.Records, render.BulkEditRecord{ID: rec.ID, Name: rec.Name, Value: field.Shown(rec.Value), Checked: ticked[rec.ID]})
	}
	loc := config.BusinessLocation(ctx, h.Location)
	for _, e := range recent {
		text := bulkEditSentence(k, e) + ": " + k.Count(e.Applied)
		if e.Status == domain.BulkUndone {
			text += ", undone"
		}
		when := e.CreatedAt.In(loc).Format("Jan 2, 3:04 PM")
		if e.By != "" {
			when += " · " + e.By
		}
		v.Recent = append(v.Recent, render.BulkEditPast{URL: bulkEditPath + k.Key + "/" + strconv.FormatInt(e.ID, 10), Text: text, When: when})
	}
	status := http.StatusOK
	if problem != "" {
		status = http.StatusUnprocessableEntity
	}
	h.render(w, r, status, k, v)
}

func (h *BulkEditHandler) check(w http.ResponseWriter, r *http.Request, k repository.BulkKind, acct domain.Account) {
	field, ok := k.Field(r.PostFormValue("field"))
	if !ok {
		http.Error(w, "Choose what to change.", http.StatusBadRequest)
		return
	}
	ticked := map[int64]bool{}
	ids := []int64{}
	for _, s := range r.PostForm["id"] {
		if id, err := strconv.ParseInt(s, 10, 64); err == nil && id > 0 && !ticked[id] {
			ticked[id] = true
			ids = append(ids, id)
		}
	}
	if r.PostFormValue("scope") == "all" {
		ids = nil // everything that matches, worked out on the server
	}
	action := r.PostFormValue("action")
	if !field.Text() && !field.Date {
		action = domain.BulkSet
	}
	change := domain.BulkChange{Action: action, Find: r.PostFormValue("find"), Value: r.PostFormValue("value")}
	if action == domain.BulkReplace {
		change.Value = r.PostFormValue("with")
	}
	if field.Date && action == "move" {
		days := strings.TrimLeft(strings.TrimSpace(r.PostFormValue("days")), "+-")
		change.Action, change.Value = domain.BulkSet, "+"+days
		if r.PostFormValue("way") == "earlier" {
			change.Value = "-" + days
		}
	}
	id, err := h.Repo.Prepare(r.Context(), acct.Workspace.ID, k, field, change, ids, bulkFilter(k, r.PostForm), acct.User)
	var input domain.BulkInputError
	switch {
	case errors.As(err, &input):
		q := r.PostForm
		q.Set("value", change.Value)
		h.choose(w, r, k, q, ticked, input.Error())
	case errors.Is(err, repository.ErrNotManager):
		http.Error(w, bulkEditOwners, http.StatusForbidden)
	case err != nil:
		h.broken(w, "prepare", err)
	default:
		http.Redirect(w, r, bulkEditPath+k.Key+"/"+strconv.FormatInt(id, 10), http.StatusSeeOther)
	}
}

// finish answers an apply or undo.
func (h *BulkEditHandler) finish(w http.ResponseWriter, r *http.Request, k repository.BulkKind, id int64, err error) {
	switch {
	case err == nil:
		http.Redirect(w, r, bulkEditPath+k.Key+"/"+strconv.FormatInt(id, 10), http.StatusSeeOther)
	case errors.Is(err, repository.ErrNotFound):
		http.NotFound(w, r)
	case errors.Is(err, repository.ErrNotManager):
		http.Error(w, bulkEditOwners, http.StatusForbidden)
	case errors.Is(err, domain.ErrBulkExpired), errors.Is(err, domain.ErrBulkNotReady):
		h.show(w, r, k, id, http.StatusConflict, "Nothing was changed.")
	default:
		log.Println("❌ bulk edit write:", err)
		h.show(w, r, k, id, http.StatusInternalServerError, "Something went wrong, and nothing was changed. Try again.")
	}
}

func (h *BulkEditHandler) broken(w http.ResponseWriter, what string, err error) {
	log.Printf("❌ bulk edit %s: %v", what, err)
	http.Error(w, "Something went wrong. Nothing was changed. Please try again.", http.StatusInternalServerError)
}

// bulkEditSentence says what a change does: "Job role set to “Cook”".
func bulkEditSentence(k repository.BulkKind, e domain.BulkEdit) string {
	f, _ := k.Field(e.Field)
	if days, ok := e.Change.Moves(f.BulkField); ok {
		way := "later"
		if days < 0 {
			days, way = -days, "earlier"
		}
		if days == 1 {
			return f.Label + " moved 1 day " + way
		}
		return fmt.Sprintf("%s moved %d days %s", f.Label, days, way)
	}
	switch e.Change.Action {
	case domain.BulkClear:
		return f.Label + " cleared"
	case domain.BulkReplace:
		if e.Change.Value == "" {
			return fmt.Sprintf("%s: “%s” removed", f.Label, e.Change.Find)
		}
		return fmt.Sprintf("%s: “%s” replaced with “%s”", f.Label, e.Change.Find, e.Change.Value)
	}
	return fmt.Sprintf("%s set to “%s”", f.Label, f.Shown(e.Change.Value))
}

// show is one bulk edit: the check before it is applied, or its result.
func (h *BulkEditHandler) show(w http.ResponseWriter, r *http.Request, k repository.BulkKind, id int64, status int, problem string) {
	e, lines, err := h.Repo.Get(r.Context(), workspaceID(r), k, id, bulkEditLines)
	if errors.Is(err, repository.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		h.broken(w, "show", err)
		return
	}
	f, ok := k.Field(e.Field)
	if !ok {
		http.NotFound(w, r)
		return
	}
	v := render.BulkEditView{Problem: problem, Stage: e.Status, ID: e.ID, Field: e.Field, FieldLabel: f.Label, Summary: bulkEditSentence(k, e), More: max(0, e.Planned-len(lines))}
	fact := func(n int, text string) {
		if n > 0 {
			v.Facts = append(v.Facts, k.Count(n)+" "+text)
		}
	}
	switch e.Status {
	case domain.BulkPrepared:
		v.Heading = "Check the change"
		fact(e.Planned, "will change")
		if _, moves := e.Change.Moves(f.BulkField); moves {
			fact(e.Same(), "with no "+strings.ToLower(f.Label)+", not changed")
		} else if e.Change.Action == domain.BulkReplace {
			fact(e.Same(), "without that text, not changed")
		} else {
			fact(e.Same(), "already like this, not changed")
		}
		if f.Date {
			fact(e.TooLong, "left out: the new date would be before 2000 or after 2100")
		} else {
			fact(e.TooLong, "left out: the new text would be too long")
		}
		v.CanApply = e.Planned > 0 && !e.Expired(time.Now())
		v.ApplyLabel = "Change " + k.Count(e.Planned)
		switch {
		case e.Expired(time.Now()):
			v.Note = "This was prepared more than a day ago, so it can't be used any more. Choose the records again."
		case e.Planned == 0:
			v.Note = "There is nothing to change."
		default:
			v.Note = "Nothing has been changed yet."
		}
	case domain.BulkApplied:
		v.Heading = "Done"
		fact(e.Applied, "changed")
		fact(e.Left, "left alone, because the record had changed or was gone"+orInactive(f))
		v.CanUndo = e.Applied > 0
	case domain.BulkUndone:
		v.Heading = "Undone"
		fact(e.Undone, "back to the old value")
		fact(e.UndoLeft, "left alone, because the record had changed since or was gone"+orInactive(f))
	}
	word := map[string]string{
		domain.BulkChangeApplied: "Changed", domain.BulkChangeLeft: "Left alone",
		domain.BulkChangeUndone: "Old value is back", domain.BulkChangeUndoLeft: "Left alone",
	}
	for _, l := range lines {
		v.Lines = append(v.Lines, render.BulkEditLine{Name: l.Name, Before: f.Shown(l.Before), After: f.Shown(l.After), State: word[l.State]})
	}
	h.render(w, r, status, k, v)
}

// orInactive is the other reason a record is left alone when the change is
// about a person: work is given only to active staff.
func orInactive(f repository.BulkField) string {
	if f.People {
		return ", or the person isn't active staff any more"
	}
	return ""
}
