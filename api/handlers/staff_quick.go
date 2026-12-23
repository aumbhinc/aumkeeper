package handlers

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/services"
)

// Quick add (#1399): an owner or admin types names, one per row, and saves.
// Everything else about a person can wait; the staff page lists it under To
// do later.

const quickRows = 3 // empty rows shown at first; the page adds more

// QuickStaffHandler serves POST /staffs/quick. GET /addstaff shows its form
// to owners and admins (AddStaffHandler).
type QuickStaffHandler struct {
	Renderer     *render.Renderer
	StaffService *services.StaffService
}

func (h *QuickStaffHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	acct, ok := AccountFrom(r.Context())
	if !ok || !acct.CanManageTeam() {
		http.Error(w, "Only the owner or an admin can add several people at once.", http.StatusForbidden)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	view := render.QuickStaffView{}
	if err := r.ParseForm(); err != nil {
		view.Problem = "That list is too long to send. Add up to " + strconv.Itoa(services.MaxQuickStaff) + " people at a time."
		renderQuickStaff(h.Renderer, w, r, http.StatusBadRequest, view)
		return
	}
	view.Key = r.PostFormValue("key")
	if view.Key == "" || len(view.Key) > 64 {
		view.Key = newFormKey()
	}

	names, jobs := r.PostForm["name"], r.PostForm["job"]
	var people []domain.Staff
	for i, name := range names {
		job := ""
		if i < len(jobs) {
			job = strings.TrimSpace(jobs[i])
		}
		if name = strings.TrimSpace(name); name == "" && job == "" {
			continue
		}
		first, last := services.SplitStaffName(name)
		people = append(people, domain.Staff{FirstName: first, LastName: last, Role: job})
		view.Rows = append(view.Rows, render.QuickStaffRow{Name: name, Job: job})
	}

	added, lastID, err := h.StaffService.AddStaff(r.Context(), workspaceID(r), view.Key, people, r.PostFormValue("same") == "1")
	var rows services.RowErrors
	var same services.SameNameError
	status := http.StatusUnprocessableEntity
	switch {
	case err == nil:
		log.Printf("✅ Staff added: %d in workspace id=%d", added, workspaceID(r))
		http.Redirect(w, r, addedURL(added, lastID, len(people)), http.StatusSeeOther)
		return
	case errors.As(err, &rows):
		if len(view.Rows) == 0 {
			view.Rows = []render.QuickStaffRow{{}}
		}
		for i, msg := range rows {
			view.Rows[i].Error = msg
		}
	case errors.As(err, &same):
		view.Same = same.Names
	case errors.Is(err, services.ErrTooManyStaff):
		view.Problem = "Add up to " + strconv.Itoa(services.MaxQuickStaff) + " people at a time. Nothing was saved."
	default:
		log.Println("❌ AddStaff error:", err)
		view.Problem, status = "Nobody was added. Please try again.", http.StatusInternalServerError
	}
	renderQuickStaff(h.Renderer, w, r, status, view)
}

// addedURL is the staff page after a quick add: one person opens on their
// card, where a task, a shift or an invitation is one tap away.
func addedURL(added, lastID, sent int) string {
	switch {
	case added == 1 && sent == 1:
		return fmt.Sprintf("/staffs?msg=added&staff=%d", lastID)
	case added == 0:
		return "/staffs?msg=added_before" // the same form, sent again
	default:
		return "/staffs?" + url.Values{"msg": {"added_many"}, "n": {strconv.Itoa(added)}}.Encode()
	}
}

func renderQuickStaff(rd *render.Renderer, w http.ResponseWriter, r *http.Request, status int, view render.QuickStaffView) {
	if view.Key == "" {
		view.Key = newFormKey()
	}
	for len(view.Rows) < quickRows {
		view.Rows = append(view.Rows, render.QuickStaffRow{})
	}
	view.Max = services.MaxQuickStaff
	view.DefaultJob = services.DefaultStaffRole
	rd.RenderStatus(w, status, "quickstaff", &render.RenderData{
		Account:     accountFor(r),
		Title:       "Add staff",
		Description: "Add people with only a name",
		Page:        "addstaff",
		QuickStaff:  view,
	})
}

// newFormKey identifies one shown form, so sending it twice saves it once.
func newFormKey() string {
	var b [16]byte
	_, _ = rand.Read(b[:]) // never fails (crypto/rand)
	return hex.EncodeToString(b[:])
}

// staffLater is what is still missing from an active person's record, each
// with the step that needs it. Nothing here stops them working today.
func staffLater(s domain.Staff) []render.StaffLater {
	if s.Status == services.StaffInactive {
		return nil
	}
	var out []render.StaffLater
	add := func(missing bool, label, why, field string) {
		if missing {
			out = append(out, render.StaffLater{Label: label, Why: why, Href: fmt.Sprintf("/staffs/%d/edit#%s", s.ID, field)})
		}
	}
	add(!s.PaySet, "Pay rate", "needed before a pay run", "wage")
	add(s.Email == "", "Email", "needed before they can sign in", "email")
	add(s.PhoneNumber == "", "Phone number", "to call or text them", "phoneNumber")
	add(s.Street == "", "Address", "for your records", "street")
	return out
}
