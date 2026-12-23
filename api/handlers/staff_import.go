package handlers

import (
	"errors"
	"io"
	"log"
	"net/http"
	"net/url"
	"strconv"

	"aumkeeper/internal/render"
	"aumkeeper/internal/services"
)

const (
	maxStaffFile = 5 << 20 // bytes of an uploaded spreadsheet
	maxStaffForm = 4 << 20 // bytes of the check page sent back
)

// StaffImportHandler serves /staffs/import for owners and admins (#1399):
//
//	GET  /staffs/import               choose a file
//	POST /staffs/import               read it and show what will happen
//	POST /staffs/import/save          add the people
//	GET  /staffs/import/template.csv  a file to fill in
//
// Nothing is saved before the second POST, and nobody gets an account.
type StaffImportHandler struct {
	Renderer     *render.Renderer
	StaffService *services.StaffService
}

func (h *StaffImportHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	acct, ok := AccountFrom(r.Context())
	if !ok || !acct.CanManageTeam() {
		http.Error(w, "Only the owner or an admin can import staff.", http.StatusForbidden)
		return
	}
	get := r.Method == http.MethodGet || r.Method == http.MethodHead
	switch {
	case r.URL.Path == "/staffs/import" && get:
		h.show(w, r, http.StatusOK, render.StaffImportView{})
	case r.URL.Path == "/staffs/import/template.csv" && get:
		w.Header().Set("Content-Type", "text/csv; charset=utf-8")
		w.Header().Set("Content-Disposition", `attachment; filename="staff.csv"`)
		_, _ = io.WriteString(w, "Name,Job,Phone,Email\r\n")
	case r.URL.Path == "/staffs/import" && r.Method == http.MethodPost:
		h.upload(w, r)
	case r.URL.Path == "/staffs/import/save" && r.Method == http.MethodPost:
		h.save(w, r)
	default:
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
	}
}

func (h *StaffImportHandler) upload(w http.ResponseWriter, r *http.Request) {
	refuse := func(status int, msg string) { h.show(w, r, status, render.StaffImportView{Problem: msg}) }
	r.Body = http.MaxBytesReader(w, r.Body, maxStaffFile+64<<10)
	if err := r.ParseMultipartForm(1 << 20); err != nil {
		var over *http.MaxBytesError
		if errors.As(err, &over) {
			refuse(http.StatusRequestEntityTooLarge, "That file is larger than 5 MB. Remove pictures and columns you don't need, then upload it again.")
			return
		}
		refuse(http.StatusBadRequest, "Choose an Excel or CSV file.")
		return
	}
	defer r.MultipartForm.RemoveAll()
	f, _, err := r.FormFile("file")
	if err != nil {
		refuse(http.StatusBadRequest, "Choose an Excel or CSV file.")
		return
	}
	defer f.Close()
	src, err := io.ReadAll(f)
	if err != nil {
		refuse(http.StatusBadRequest, "The file did not arrive in full. Upload it again.")
		return
	}
	file, err := services.ReadStaffFile(src)
	if err != nil {
		refuse(http.StatusUnprocessableEntity, staffFileProblem(err))
		return
	}
	h.check(w, r, http.StatusOK, newFormKey(), file.Rows, file.Ignored, "")
}

// check shows what will happen to each row.
func (h *StaffImportHandler) check(w http.ResponseWriter, r *http.Request, status int, key string, rows []services.StaffFileRow, ignored []string, problem string) {
	plan, err := h.StaffService.PlanImport(r.Context(), workspaceID(r), key, rows, false)
	if err != nil {
		log.Println("❌ staff import check:", err)
		h.show(w, r, http.StatusInternalServerError, render.StaffImportView{Problem: "The file could not be checked. Nothing was added. Please try again."})
		return
	}
	v := render.StaffImportView{Check: true, Key: key, Data: services.EncodeStaffRows(rows), Ignored: ignored,
		Add: plan.Add, Skip: plan.Skip, Same: plan.Same, Problem: problem}
	for _, p := range plan.Rows {
		v.Rows = append(v.Rows, render.StaffImportRow{Line: p.Line, Name: p.Name, Job: p.Staff.Role,
			Email: p.Staff.Email, Phone: p.Staff.PhoneNumber, Notes: p.Notes, Skip: p.Skip})
	}
	h.show(w, r, status, v)
}

func (h *StaffImportHandler) save(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxStaffForm)
	if err := r.ParseForm(); err != nil {
		h.show(w, r, http.StatusBadRequest, render.StaffImportView{Problem: "The list did not arrive in full. Nothing was added. Upload the file again."})
		return
	}
	rows, err := services.DecodeStaffRows(r.PostFormValue("rows"))
	if err != nil {
		h.show(w, r, http.StatusBadRequest, render.StaffImportView{Problem: staffFileProblem(err)})
		return
	}
	key := r.PostFormValue("key")
	if key == "" || len(key) > 64 {
		h.check(w, r, http.StatusBadRequest, newFormKey(), rows, nil, "Please check the list again, then save.")
		return
	}
	added, plan, err := h.StaffService.ImportStaff(r.Context(), workspaceID(r), key, rows, r.PostFormValue("same") == "1")
	switch {
	case err != nil:
		log.Println("❌ staff import:", err)
		h.check(w, r, http.StatusInternalServerError, key, rows, nil, "Nobody was added. Please try again.")
	case added == 0 && !plan.Repeated:
		h.check(w, r, http.StatusUnprocessableEntity, key, rows, nil, "There is nobody new to add.")
	case added == 0:
		http.Redirect(w, r, "/staffs?msg=added_before", http.StatusSeeOther)
	default:
		log.Printf("✅ Staff imported: %d in workspace id=%d", added, workspaceID(r))
		http.Redirect(w, r, "/staffs?"+url.Values{"msg": {"added_many"}, "n": {strconv.Itoa(added)}}.Encode(), http.StatusSeeOther)
	}
}

// staffFileProblem is a file error as a sentence.
func staffFileProblem(err error) string {
	if p := services.StaffFileProblem(err); p != "" {
		return "This file can't be used: " + p + "."
	}
	log.Println("❌ staff file:", err)
	return "This file can't be used. Save it as an Excel workbook (.xlsx) or CSV and try again."
}

func (h *StaffImportHandler) show(w http.ResponseWriter, r *http.Request, status int, v render.StaffImportView) {
	v.Max = services.MaxImportStaff
	h.Renderer.RenderStatus(w, status, "staffimport", &render.RenderData{
		Account:     accountFor(r),
		Title:       "Import staff",
		Description: "Add staff from Excel or CSV",
		Page:        "staffimport",
		StaffImport: v,
	})
}
