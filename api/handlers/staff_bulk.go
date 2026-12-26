package handlers

import (
	"errors"
	"io"
	"log"
	"net/http"
	"strings"

	"aumkeeper/internal/render"
	"aumkeeper/internal/services"
)

// StaffBulkHandler adds many staff at once (/staffs/import): paste names or
// choose a CSV, check the list, then add it. It sends no invitations.
type StaffBulkHandler struct {
	Renderer *render.Renderer
	Service  *services.StaffService
}

func NewStaffBulkHandler(r *render.Renderer, s *services.StaffService) *StaffBulkHandler {
	return &StaffBulkHandler{Renderer: r, Service: s}
}

func (h *StaffBulkHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if acct, ok := AccountFrom(r.Context()); !ok || !acct.CanManageTeam() {
		http.Error(w, "Only an owner or administrator can add a staff list.", http.StatusForbidden)
		return
	}
	switch {
	case r.Method == http.MethodGet || r.Method == http.MethodHead:
		h.show(w, r, http.StatusOK, render.StaffBulkView{})
	case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/commit"):
		h.commit(w, r)
	case r.Method == http.MethodPost:
		h.check(w, r)
	default:
		w.Header().Set("Allow", "GET, POST")
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
	}
}

func (h *StaffBulkHandler) show(w http.ResponseWriter, r *http.Request, status int, v render.StaffBulkView) {
	if !v.Checking {
		v.FormKey = newFormToken()
	}
	h.Renderer.RenderStatus(w, status, "staffbulk", &render.RenderData{
		Title: "Add several staff", Page: "staffs", Account: accountFor(r), StaffBulk: v,
	})
}

// staffList reads the chosen file, or the pasted text when there is none.
func staffList(w http.ResponseWriter, r *http.Request) ([]byte, error) {
	// An Excel file may be larger than a typed list; the service holds each
	// to its own limit.
	const limit = services.MaxStaffFileBytes
	r.Body = http.MaxBytesReader(w, r.Body, limit+4*services.MaxStaffListBytes)
	if err := r.ParseMultipartForm(4 * services.MaxStaffListBytes); err != nil {
		return nil, err
	}
	defer func() { _ = r.MultipartForm.RemoveAll() }()
	if f, _, err := r.FormFile("file"); err == nil {
		defer f.Close()
		if data, err := io.ReadAll(io.LimitReader(f, limit+1)); err != nil || len(data) > 0 {
			return data, err
		}
	}
	return []byte(r.PostFormValue("list")), nil
}

func (h *StaffBulkHandler) check(w http.ResponseWriter, r *http.Request) {
	list, err := staffList(w, r)
	if err != nil {
		h.show(w, r, http.StatusBadRequest, render.StaffBulkView{Problem: "The list could not be read. Add up to 200 people at a time."})
		return
	}
	if typed := strings.TrimSpace(r.PostFormValue("list")); len(list) > 0 && typed != "" && typed != strings.TrimSpace(string(list)) {
		text, removed := services.StaffListShown([]byte(r.PostFormValue("list")))
		h.show(w, r, http.StatusUnprocessableEntity, render.StaffBulkView{
			Problem: "You typed a list and chose a file. Send one at a time: choose the file again after clearing the list, or check the list now.",
			List:    text, Removed: removed,
		})
		return
	}
	plan, err := h.Service.PlanStaffList(r.Context(), workspaceID(r), list)
	if err != nil {
		h.fail(w, r, plan.Text, plan.Removed, err)
		return
	}
	// A typed list of new names has nothing to check, so it is saved now.
	if key := staffFormKey(r); r.PostFormValue("save") == "1" && key != "" && plan.NamesOnly() && strings.TrimSpace(r.PostFormValue("list")) != "" {
		h.add(w, r, list, key)
		return
	}
	// Only plan.Text goes back to the page, never the list as sent: it can
	// have Social Security numbers and pay in it.
	v := render.StaffBulkView{
		Checking: true, List: plan.Text, Removed: plan.Removed, FormKey: newFormToken(),
		Add: plan.Add, Skip: plan.Skip, Fix: plan.Fix, Rows: staffBulkRows(plan.Lines),
		Headings: plan.Headings, Ignored: plan.Ignored,
	}
	h.show(w, r, http.StatusOK, v)
}

func (h *StaffBulkHandler) commit(w http.ResponseWriter, r *http.Request) {
	list, err := staffList(w, r)
	if err != nil {
		h.show(w, r, http.StatusBadRequest, render.StaffBulkView{Problem: "The list could not be read. Check it again."})
		return
	}
	h.add(w, r, list, staffFormKey(r))
}

// add saves the list and goes to the Staff page, or shows what was refused.
func (h *StaffBulkHandler) add(w http.ResponseWriter, r *http.Request, list []byte, key string) {
	res, err := h.Service.AddStaffList(r.Context(), workspaceID(r), list, key)
	if err != nil {
		h.fail(w, r, res.Text, res.Removed, err)
		return
	}
	log.Printf("✅ Staff list: %d added, %d refused", res.Added, len(res.Failed))
	if len(res.Failed) > 0 {
		// Sending this page again is safe: nobody is added twice.
		left := make([]string, len(res.Failed))
		for i, l := range res.Failed {
			left[i] = l.Text
		}
		h.show(w, r, http.StatusOK, render.StaffBulkView{
			Checking: true, Done: true, Problem: "These lines were not saved. Correct them below.", Added: res.Added,
			Fix: len(res.Failed), Rows: staffBulkRows(res.Failed), List: strings.Join(left, "\n"), Removed: res.Removed,
		})
		return
	}
	http.Redirect(w, r, "/staffs?msg=list_added", http.StatusSeeOther)
}

// fail shows the list again, so what was typed is not lost. text is the
// service's own copy of it (StaffListPlan.Text).
func (h *StaffBulkHandler) fail(w http.ResponseWriter, r *http.Request, text string, removed bool, err error) {
	if errors.Is(err, services.ErrStaffList) {
		h.show(w, r, http.StatusUnprocessableEntity, render.StaffBulkView{Problem: err.Error(), List: text, Removed: removed})
		return
	}
	log.Println("❌ staff list error:", err)
	h.show(w, r, http.StatusInternalServerError, render.StaffBulkView{
		Problem: "Something went wrong, and some people may not have been added. Check the list again: anyone already added is skipped.",
		List:    text, Removed: removed,
	})
}

func staffBulkRows(lines []services.StaffLine) []render.StaffBulkRow {
	label := map[string]string{
		services.StaffLineAdd: "Will add", services.StaffLineSkip: "Skipped", services.StaffLineFix: "Fix this line",
	}
	out := make([]render.StaffBulkRow, 0, len(lines))
	for _, l := range lines {
		var details []string
		if l.Staff.Role != "" {
			details = append(details, "Job role: "+l.Staff.Role)
		}
		for _, d := range []string{l.Staff.PhoneNumber, l.Staff.Email} {
			if d != "" {
				details = append(details, d)
			}
		}
		out = append(out, render.StaffBulkRow{
			Line: l.Line, Name: strings.Join(strings.Fields(l.Staff.FirstName+" "+l.Staff.MiddleName+" "+l.Staff.LastName), " "),
			Details: strings.Join(details, " · "), Label: label[l.Outcome], Reason: l.Reason, Notes: l.Notes,
		})
	}
	return out
}
