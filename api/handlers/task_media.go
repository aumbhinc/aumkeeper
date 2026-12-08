package handlers

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"strconv"
	"strings"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/services"
)

// Task photos, videos and links:
//
//	GET  /tasks/{id}/media/{mid}         the photo or video (supports Range, for video)
//	POST /tasks/{id}/media               add photos, videos or links to a task
//	POST /tasks/{id}/media/{mid}/delete  remove one (owners, admins, or who added it)
//
// New tasks get theirs from the add task form (field "media" for files,
// "link_url" / "link_title" for links).

// maxTaskUploadBody caps one form with files: two long videos.
const maxTaskUploadBody = 105 << 20

// parseTaskForm reads a task form, with or without files. tooBig is set
// when the files were over the limit together.
func parseTaskForm(w http.ResponseWriter, r *http.Request) (tooBig bool, err error) {
	if !strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/form-data") {
		return false, r.ParseForm()
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxTaskUploadBody)
	err = r.ParseMultipartForm(8 << 20)
	var mbe *http.MaxBytesError
	if errors.As(err, &mbe) {
		return true, nil
	}
	return false, err
}

// readTaskMedia checks the files and links in a parsed task form. files is
// how many files were chosen (they must be chosen again after an error).
func readTaskMedia(r *http.Request) (items []services.PreparedMedia, files int, problem string) {
	if r.MultipartForm != nil {
		for _, fh := range r.MultipartForm.File["media"] {
			files++
			f, err := fh.Open()
			if err != nil {
				return nil, files, "A file could not be read. Choose it again."
			}
			data, err := io.ReadAll(io.LimitReader(f, services.MaxTaskVideoBytes+1))
			f.Close()
			if err != nil {
				return nil, files, "A file could not be read. Choose it again."
			}
			it, err := services.CheckUpload(data)
			var me *services.MediaError
			if errors.As(err, &me) {
				return nil, files, me.Msg
			}
			if err != nil {
				return nil, files, "A file could not be read. Choose it again."
			}
			items = append(items, it)
		}
	}
	titles := r.PostForm["link_title"]
	for i, u := range r.PostForm["link_url"] {
		if strings.TrimSpace(u) == "" {
			continue
		}
		title := ""
		if i < len(titles) {
			title = titles[i]
		}
		it, err := services.CheckLink(u, title)
		var me *services.MediaError
		if errors.As(err, &me) {
			return nil, files, me.Msg
		}
		items = append(items, it)
	}
	if len(items) > services.MaxTaskMedia {
		return nil, files, fmt.Sprintf("A task can have up to %d photos, videos and links.", services.MaxTaskMedia)
	}
	return items, files, ""
}

func (h *TasksHandler) serveMedia(w http.ResponseWriter, r *http.Request) {
	taskID, _ := strconv.Atoi(r.PathValue("id"))
	id, _ := strconv.Atoi(r.PathValue("mid"))
	m, data, err := h.Tasks.MediaFile(r.Context(), workspaceID(r), taskID, id)
	if errors.Is(err, services.ErrMediaNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		log.Println("❌ task media error:", err)
		http.Error(w, "Something went wrong. Please try again.", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", m.ContentType)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; img-src 'self'; media-src 'self'")
	w.Header().Set("Cache-Control", "private, max-age=86400")
	w.Header().Set("Content-Disposition", "inline")
	// ServeContent handles Range requests, which phones need to play video.
	http.ServeContent(w, r, "", m.CreatedAt, bytes.NewReader(data))
}

func (h *TasksHandler) postMedia(w http.ResponseWriter, r *http.Request) {
	taskID, _ := strconv.Atoi(r.PathValue("id"))
	tooBig, err := parseTaskForm(w, r)
	if r.MultipartForm != nil {
		defer r.MultipartForm.RemoveAll()
	}
	next := safeNext(r.PostFormValue("next"), "/tasks")
	back := func(key, code string) {
		http.Redirect(w, r, withParam(next, key, code, 0)+fmt.Sprintf("#task-%d", taskID), http.StatusSeeOther)
	}
	switch {
	case tooBig:
		back("err", "media_big")
		return
	case err != nil:
		http.Error(w, "Bad form", http.StatusBadRequest)
		return
	}
	items, _, problem := readTaskMedia(r)
	if problem != "" {
		back("err", "media_bad")
		return
	}
	if len(items) == 0 {
		back("err", "media_none")
		return
	}
	userID := 0
	if acct, ok := AccountFrom(r.Context()); ok {
		userID = acct.User.ID
	}
	err = h.Tasks.AddMedia(r.Context(), workspaceID(r), taskID, userID, items)
	var me *services.MediaError
	switch {
	case errors.As(err, &me):
		back("err", "media_full")
	case errors.Is(err, services.ErrTaskNotFound):
		http.NotFound(w, r)
	case err != nil:
		log.Println("❌ add task media error:", err)
		back("err", "task_failed")
	default:
		back("msg", "media_added")
	}
}

func (h *TasksHandler) deleteMedia(w http.ResponseWriter, r *http.Request) {
	taskID, _ := strconv.Atoi(r.PathValue("id"))
	id, _ := strconv.Atoi(r.PathValue("mid"))
	next := safeNext(r.PostFormValue("next"), "/tasks")
	acct, signedIn := AccountFrom(r.Context())
	if signedIn && !acct.CanManageTeam() {
		// Members may remove only what they added.
		list, err := h.Tasks.MediaFor(r.Context(), workspaceID(r), []int{taskID})
		if err != nil {
			log.Println("❌ task media list error:", err)
			http.Redirect(w, r, withParam(next, "err", "task_failed", 0), http.StatusSeeOther)
			return
		}
		for _, m := range list[taskID] {
			if m.ID == id && m.CreatedBy != acct.User.ID {
				http.Redirect(w, r, withParam(next, "err", "media_forbidden", 0), http.StatusSeeOther)
				return
			}
		}
	}
	err := h.Tasks.RemoveMedia(r.Context(), workspaceID(r), taskID, id)
	switch {
	case errors.Is(err, services.ErrMediaNotFound):
		http.Redirect(w, r, withParam(next, "err", "task_missing", 0), http.StatusSeeOther)
	case err != nil:
		log.Println("❌ delete task media error:", err)
		http.Redirect(w, r, withParam(next, "err", "task_failed", 0), http.StatusSeeOther)
	default:
		http.Redirect(w, r, withParam(next, "msg", "media_removed", 0)+fmt.Sprintf("#task-%d", taskID), http.StatusSeeOther)
	}
}

// AttachTaskMedia adds each task's photos, videos and links to its row.
// canManage lets the viewer remove anything; otherwise only what they
// added.
func AttachTaskMedia(r *http.Request, tasks *services.TaskService, rows []render.TaskRow) {
	if tasks == nil || !tasks.HasMedia() || len(rows) == 0 {
		return
	}
	ids := make([]int, len(rows))
	for i, row := range rows {
		ids[i] = row.ID
	}
	media, err := tasks.MediaFor(r.Context(), workspaceID(r), ids)
	if err != nil {
		log.Println("❌ task media list error:", err)
		return
	}
	acct, signedIn := AccountFrom(r.Context())
	for i := range rows {
		rows[i].CanAddMedia = true
		for _, m := range media[rows[i].ID] {
			mr := render.TaskMediaRow{ID: m.ID, TaskID: m.TaskID, Kind: m.Kind, Title: m.Title, URL: m.URL}
			if m.Kind != domain.MediaLink {
				mr.URL = fmt.Sprintf("/tasks/%d/media/%d?v=%d", m.TaskID, m.ID, m.CreatedAt.Unix())
			}
			mr.CanDelete = !signedIn || acct.CanManageTeam() || (m.CreatedBy != 0 && m.CreatedBy == acct.User.ID)
			rows[i].Media = append(rows[i].Media, mr)
		}
	}
}
