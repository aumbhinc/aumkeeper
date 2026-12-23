package handlers

import (
	"errors"
	"log"
	"mime"
	"net/http"
	"strconv"

	"aumkeeper/internal/render"
)

// multipartMemory is how much of a multipart form is kept in memory while
// the binding is read; the rest goes to temporary files, as it would in
// the handler. Handlers that parse the form again get this parse.
const multipartMemory = 32 << 20

// otherBusiness reports whether a write names a business other than
// workspaceID, the session's business (#841). The name comes from the
// X-AumKeeper-Business header (script writes) or the _business form field
// (POST forms, added by the renderer). A write that names no business is
// let through: pages rendered before the binding shipped, and posts that
// don't come from a rendered page, keep working as before.
//
// A form body that can't be read is refused too (ok false), since the
// handler could not read it either; the caller has already answered.
func otherBusiness(w http.ResponseWriter, r *http.Request, workspaceID int) (other, ok bool) {
	switch r.Method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return false, true
	}
	named := r.Header.Get(render.BusinessHeader)
	if named == "" {
		mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
		var err error
		switch mt {
		case "application/x-www-form-urlencoded":
			err = r.ParseForm()
		case "multipart/form-data":
			err = r.ParseMultipartForm(multipartMemory)
		default:
			return false, true
		}
		if err != nil {
			status := http.StatusBadRequest
			if tooLarge := new(http.MaxBytesError); errors.As(err, &tooLarge) {
				status = http.StatusRequestEntityTooLarge
			}
			// No body and no field values: they are the customer's data.
			log.Printf("form unreadable: %s %s status=%d", r.Method, r.URL.Path, status)
			text := "The form didn't arrive in full, often because the connection dropped. Nothing was saved. Open the page again, then fill it in and save."
			if status == http.StatusRequestEntityTooLarge {
				text = "The form or its picture is too large. Nothing was saved. Open the page again and choose a smaller picture."
			}
			formProblem(w, r, status, "That didn't go through", text)
			return false, false
		}
		named = r.PostFormValue(render.BusinessField)
	}
	if named == "" || named == strconv.Itoa(workspaceID) {
		return false, true
	}
	log.Printf("⛔ business binding: %s %s named business %q, session is %d; nothing saved", r.Method, r.URL.Path, named, workspaceID)
	formProblem(w, r, http.StatusConflict, "You're signed in to another business",
		"This page was opened for a different business than the one you're signed in to now. Nothing was saved. Open the page again to continue.")
	return true, true
}

// boundToSession runs next only if the request does not name another
// business than workspaceID.
func boundToSession(w http.ResponseWriter, r *http.Request, workspaceID int, next func()) {
	if other, ok := otherBusiness(w, r, workspaceID); ok && !other {
		next()
	}
}
