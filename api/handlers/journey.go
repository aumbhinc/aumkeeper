package handlers

import (
	"context"
	"net/http"

	"aumkeeper/internal/growth"
)

// NewJourneyEvents serves POST /growth/event (#409): a public page tells us
// that a visitor entered, finished the demo or got a tool result. The body
// holds only an event name and a known page key; nothing the visitor typed
// is read, and visitors who send Global Privacy Control or Do Not Track are
// not counted. The page's script sends each event once per browser tab.
func NewJourneyEvents(record func(ctx context.Context, path string, ev growth.Event)) *JourneyEventsHandler {
	return &JourneyEventsHandler{Record: record}
}

// JourneyEventsHandler is the handler NewJourneyEvents returns.
type JourneyEventsHandler struct {
	Record func(ctx context.Context, path string, ev growth.Event)
}

func (h *JourneyEventsHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 512)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Bad request", http.StatusBadRequest)
		return
	}
	ev, okEvent := growth.ParseEvent(r.PostFormValue("event"))
	path := r.PostFormValue("path")
	if !okEvent || !growth.ValidPath(path) {
		http.Error(w, "Bad request", http.StatusBadRequest)
		return
	}
	if !growth.Declined(r) && h.Record != nil {
		h.Record(r.Context(), path, ev)
	}
	w.WriteHeader(http.StatusNoContent)
}
