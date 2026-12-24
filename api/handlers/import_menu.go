package handlers

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

// Menus (#1103): an owner names a menu's web page or uploads a PDF or photos,
// corrects what was read, and adds it as drafts.

const menuImportPath = "/products/import/menu"

const msgMenuBusy = "A menu is already being read. Wait until it finishes, then try again."

const msgMenuUnconfirmed = "Nothing is added yet. To sell these, tick “I've checked the prices and they are right”, then add. Or add them all as drafts, which can't be sold until you check them."

func (h *ImportProductsHandler) refuseMenu(w http.ResponseWriter, r *http.Request, status int, problem string) {
	h.show(w, status, render.ImportProductsView{Stage: "form", Menu: importsMenu(r), Problem: problem, Recent: h.recent(r),
		MenuAddress: short(r.PostFormValue("url"), 2000)})
}

func (h *ImportProductsHandler) readMenu(w http.ResponseWriter, r *http.Request) {
	acct, ok := AccountFrom(r.Context())
	if !ok || acct.Workspace == nil || h.Ents == nil {
		http.Error(w, "Your account cannot do that here.", http.StatusForbidden)
		return
	}
	const most = services.MaxMenuUpload
	r.Body = http.MaxBytesReader(w, r.Body, most+64<<10)
	if err := r.ParseMultipartForm(1 << 20); err != nil {
		var over *http.MaxBytesError
		if errors.As(err, &over) {
			h.show(w, http.StatusRequestEntityTooLarge, render.ImportProductsView{Stage: "form", Menu: importsMenu(r), Recent: h.recent(r),
				Problem: "Those files are too large together. Send fewer photos at a time, or a smaller PDF."})
			return
		}
		h.refuseMenu(w, r, http.StatusBadRequest, "Enter the menu's web address, or choose a PDF or photo.")
		return
	}
	defer r.MultipartForm.RemoveAll()
	up := services.MenuUpload{Address: strings.TrimSpace(r.PostFormValue("url")), WordingAllowed: r.PostFormValue("wording") == "1"}
	for _, head := range r.MultipartForm.File["file"] {
		if head.Size == 0 {
			continue
		}
		f, err := head.Open()
		if err != nil {
			h.refuseMenu(w, r, http.StatusBadRequest, "The file did not arrive in full. Upload it again.")
			return
		}
		data, err := io.ReadAll(f)
		f.Close()
		if err != nil {
			h.refuseMenu(w, r, http.StatusBadRequest, "The file did not arrive in full. Upload it again.")
			return
		}
		if up.FileName == "" {
			up.FileName = filepath.Base(head.Filename)
		}
		up.Files = append(up.Files, data)
	}
	if sent := r.PostForm["sent"]; len(sent) > 0 && len(up.Files) == 0 && up.Address == "" {
		if acct.Role != domain.RoleOwner || h.Sent == nil || len(sent) > services.MaxMenuPhotos {
			h.refuseMenu(w, r, http.StatusBadRequest, fmt.Sprintf("Choose up to %d of your menu photos at a time.", services.MaxMenuPhotos))
			return
		}
		ids := make([]int64, len(sent))
		for i, s := range sent {
			ids[i], _ = strconv.ParseInt(s, 10, 64)
		}
		files, err := h.Sent(r.Context(), acct.Workspace.ID, ids)
		if errors.Is(err, repository.ErrNotFound) {
			h.refuseMenu(w, r, http.StatusConflict, "One of those files was removed. Go back to your answers, or choose the menu here.")
			return
		}
		if err != nil {
			log.Printf("❌ menu from answers: %v", err)
			h.refuseMenu(w, r, http.StatusServiceUnavailable, "Your menu photos could not be opened just now. Try again in a moment.")
			return
		}
		up.Files, up.FileName = files, "Menu from your answers"
	}
	if up.Address == "" && len(up.Files) == 0 {
		h.refuseMenu(w, r, http.StatusBadRequest, "Enter the menu's web address, or choose a PDF or photo.")
		return
	}
	// A menu that is already a spreadsheet needs no reading.
	if len(up.Files) == 1 && isSpreadsheet(up.Files[0]) {
		id, err := h.Imports.Upload(r.Context(), workspaceID(r), actor(r), up.FileName, bytes.NewReader(up.Files[0]))
		h.menuStarted(w, r, id, err)
		return
	}
	ent, err := h.Ents.For(r.Context(), *acct.Workspace)
	if err != nil {
		log.Printf("❌ entitlement workspace=%d: %v", acct.Workspace.ID, err)
		h.refuseMenu(w, r, http.StatusServiceUnavailable, "We could not check your plan just now. Please try again.")
		return
	}
	if !ent.Allows(domain.FeatureAum) {
		h.refuseMenu(w, r, http.StatusPaymentRequired, featureNeedsPlan(domain.FeatureAum)+" You can still import your menu as an Excel or CSV file.")
		return
	}
	id, err := h.Imports.ReadMenu(r.Context(), *acct.Workspace, actor(r), up)
	h.menuStarted(w, r, id, err)
}

// isSpreadsheet: a workbook, or plain text that isn't a web page.
func isSpreadsheet(data []byte) bool {
	kind := http.DetectContentType(data)
	return kind == "application/zip" || strings.HasPrefix(kind, "text/plain")
}

func (h *ImportProductsHandler) menuStarted(w http.ResponseWriter, r *http.Request, id int64, err error) {
	switch {
	case errors.Is(err, services.ErrImportFile):
		h.refuseMenu(w, r, http.StatusBadRequest, services.ImportSentence(err))
	case errors.Is(err, repository.ErrImportBusy):
		h.refuseMenu(w, r, http.StatusConflict, msgMenuBusy)
	case err != nil:
		log.Printf("❌ menu import: %v", err)
		h.refuseMenu(w, r, http.StatusServiceUnavailable, "The menu could not be read just now. Nothing was added. Try again in a moment.")
	default:
		http.Redirect(w, r, importURL(id), http.StatusSeeOther)
	}
}

// saveMenu keeps the owner's corrections and, when asked and nothing is left
// to fix, has the products added.
func (h *ImportProductsHandler) saveMenu(w http.ResponseWriter, r *http.Request, i domain.ProductImport) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "The menu did not arrive in full. Go back and try again.", http.StatusBadRequest)
		return
	}
	revision, _ := strconv.Atoi(r.PostFormValue("revision"))
	edits := map[int]services.MenuEdit{}
	for _, line := range r.PostForm["line"] {
		if n, err := strconv.Atoi(line); err == nil {
			edits[n] = services.MenuEdit{Keep: r.PostFormValue("keep"+line) == "1", Name: r.PostFormValue("name" + line), Price: r.PostFormValue("price" + line)}
		}
	}
	then := r.PostFormValue("then")
	// "Add all as drafts" means all of them, ticked box or not.
	confirmed := r.PostFormValue("confirmed") == "1" && then != "drafts"
	next, err := h.Imports.EditMenu(r.Context(), i, revision, edits, confirmed)
	if err != nil || then != "add" && then != "drafts" {
		h.after(w, r, i, err)
		return
	}
	saved, err := h.Imports.Get(r.Context(), i.WorkspaceID, i.ID)
	if err != nil {
		h.unavailable(w, err)
		return
	}
	review, err := h.Imports.Review(r.Context(), saved)
	switch {
	case err != nil:
		h.unavailable(w, err)
	case review.Errors > 0:
		h.showFile(w, r, saved, http.StatusUnprocessableEntity, "Your changes are saved. Fix the marked items, or untick them, then add.")
	case review.Create == 0:
		h.showFile(w, r, saved, http.StatusUnprocessableEntity, "There is nothing new to add.")
	case then == "add" && !confirmed && review.PricedMenu() > 0:
		h.showFile(w, r, saved, http.StatusUnprocessableEntity, msgMenuUnconfirmed)
	default:
		// saved, so that a refusal shows the owner's own corrections.
		h.after(w, r, saved, h.Imports.Start(r.Context(), i.WorkspaceID, i.ID, next))
	}
}
