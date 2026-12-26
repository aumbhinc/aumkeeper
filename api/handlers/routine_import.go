package handlers

import (
	"bytes"
	"encoding/base64"
	"encoding/csv"
	"errors"
	"io"
	"log"
	"net/http"
	"strconv"
	"strings"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/services"
)

// maxImportBody is a file up to 1 MB, or the same file sent back from the
// preview, written as text. The preview's forms are multipart, like the
// upload, because the site-wide cap on a plain form (httpsec.MaxFormBody,
// 1 MB) is smaller than a 1 MB file written as text.
const maxImportBody = services.MaxRoutineFileBytes*4/3 + 64<<10

// importFile reads a spreadsheet of routines (#1427). First it shows what
// the file would add, and asks which sheet when there are several; only
// the owner's press of Add saves the rows, as drafts. Nothing is kept of
// the file in between: the preview sends it back.
func (h *RoutinesHandler) importFile(w http.ResponseWriter, r *http.Request, acct domain.Account) {
	r.Body = http.MaxBytesReader(w, r.Body, maxImportBody)
	err := r.ParseMultipartForm(maxImportBody)
	if errors.Is(err, http.ErrNotMultipart) {
		err = nil // ParseMultipartForm already read the plain form
	}
	if r.MultipartForm != nil {
		defer r.MultipartForm.RemoveAll()
	}
	if err != nil {
		h.fail(w, r, acct, services.RoutineError("Choose a file up to 1 MB."), render.RoutinesView{})
		return
	}
	var data []byte
	if f, _, ferr := r.FormFile("file"); ferr == nil {
		data, err = io.ReadAll(io.LimitReader(f, services.MaxRoutineFileBytes+1))
		f.Close()
	} else if sent := r.PostFormValue("data"); sent != "" {
		data, err = base64.StdEncoding.DecodeString(sent)
	}
	switch {
	case err != nil || len(data) == 0:
		h.fail(w, r, acct, services.RoutineError("Choose an Excel or CSV file."), render.RoutinesView{})
		return
	case len(data) > services.MaxRoutineFileBytes:
		h.fail(w, r, acct, services.RoutineError("Choose a file up to 1 MB."), render.RoutinesView{})
		return
	}
	sheet := r.PostFormValue("sheet")
	if r.PostFormValue("save") == "1" {
		_, err := h.Service.Import(r.Context(), acct, data, sheet)
		h.after(w, r, acct, err, "staged")
		return
	}
	in, err := h.Service.ReadImport(r.Context(), acct, data, sheet)
	if err != nil {
		h.fail(w, r, acct, err, render.RoutinesView{})
		return
	}
	v := render.RoutineImportView{Data: base64.StdEncoding.EncodeToString(data), Sheet: in.Sheet, Hidden: in.Hidden, Others: in.Others, New: in.New}
	for _, s := range in.Choose {
		v.Choose = append(v.Choose, render.RoutineImportSheet{Name: s.Name, Hidden: s.Hidden, Unread: s.Unread, Rows: max(s.Rows-1, 0)})
	}
	var hidden []string
	for _, n := range in.HiddenRows {
		hidden = append(hidden, strconv.Itoa(n))
	}
	v.HiddenRows = strings.Join(hidden, ", ")
	for _, x := range in.Rows {
		row := render.RoutineImportRow{Line: x.Line, Title: x.Title, HowOften: howOften(x.Cadence), Who: capital(x.Role), Where: x.Location,
			Priority: priorityLabel(x.Priority), Due: strconv.Itoa(int(x.Due().Minutes())), Steps: x.Steps, Approval: x.Approval, Have: x.Have}
		for _, p := range x.Proof {
			l := p.Label
			if lim := limitText(p); lim != "" {
				l += " (" + lim + ")"
			}
			row.Proof = append(row.Proof, l)
		}
		if x.Have {
			v.Have++
		}
		v.Rows = append(v.Rows, row)
	}
	h.Renderer.OK(w, "routine_import", &render.RenderData{Title: "Import routines", Description: "Check before saving", Page: "routines", Account: accountFor(r), RoutineImport: v})
}

// template downloads a blank sheet with one example for each kind of
// timing: Excel, or CSV with ?as=csv.
func (h *RoutinesHandler) template(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.URL.Query().Get("as") == "csv" {
		var b bytes.Buffer
		cw := csv.NewWriter(&b)
		if err := cw.WriteAll(services.RoutineTemplate()); err != nil {
			log.Println("❌ routine template:", err)
			http.Error(w, "The template can't be made right now. Please try again.", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/csv; charset=utf-8")
		w.Header().Set("Content-Disposition", `attachment; filename="routines-template.csv"`)
		_, _ = w.Write(b.Bytes())
		return
	}
	book, err := services.RoutineTemplateXLSX()
	if err != nil {
		log.Println("❌ routine template:", err)
		http.Error(w, "The template can't be made right now. Please try again.", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet")
	w.Header().Set("Content-Disposition", `attachment; filename="routines-template.xlsx"`)
	_, _ = w.Write(book)
}
