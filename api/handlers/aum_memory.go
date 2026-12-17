package handlers

import (
	"encoding/json"
	"errors"
	"log"
	"math"
	"mime"
	"net/http"
	"strconv"
	"time"

	"aumkeeper/internal/aum/memory"
)

// AumMemoryHandler lets a person review and correct what Aum remembers
// about their business (#642):
//
//	GET  /aum/memory                  every memory they can see, with what needs review
//	POST /aum/memory                  save one (a person's own words)
//	POST /aum/memory/{id}/{action}    confirm, correct or forget one
//
// These are a person's own actions. Aum has no tool for them: it can only
// propose a memory, and nothing uses a proposal until a person confirms it
// here. The business and the person come from the session, and the store
// checks membership and ownership again on every call. They stay available
// after a free month ends, because a person must always be able to see and
// delete what is stored about them.
type AumMemoryHandler struct {
	Store *memory.Store
	Now   func() time.Time
}

const maxMemoryBody = 8 << 10

// memoryView is one memory as a person reviews it.
type memoryView struct {
	ID          int64      `json:"id"`
	Kind        string     `json:"kind"`
	Scope       string     `json:"scope"`
	Text        string     `json:"text"`
	Basis       string     `json:"basis"`
	RecordedBy  string     `json:"recorded_by"`
	Status      string     `json:"status"`
	NeedsReview bool       `json:"needs_review"`
	SourceRef   string     `json:"source_ref,omitempty"`
	TargetBps   int64      `json:"target_margin_bps,omitempty"`
	ExpiresAt   *time.Time `json:"expires_at,omitempty"`
	RecordedOn  string     `json:"recorded_on"`
	Corrects    int64      `json:"corrects,omitempty"`
}

func viewOf(m memory.Memory) memoryView {
	scope := "business"
	if m.Private() {
		scope = "private"
	}
	v := memoryView{ID: m.ID, Kind: string(m.Kind), Scope: scope, Text: m.Content, Basis: string(m.Basis),
		RecordedBy: string(m.Source), Status: m.Status, NeedsReview: m.Status == memory.StatusProposed,
		SourceRef: m.SourceRef, ExpiresAt: m.ExpiresAt, RecordedOn: m.CreatedAt.UTC().Format("2006-01-02"), Corrects: m.Supersedes}
	if m.Metric == memory.MetricTargetMarginBps {
		v.TargetBps = m.MetricValue
	}
	return v
}

type memoryBody struct {
	Kind                string  `json:"kind"`
	Content             string  `json:"content"`
	Private             bool    `json:"private"`
	Basis               string  `json:"basis"`
	SourceRef           string  `json:"source_ref"`
	TargetMarginPercent float64 `json:"target_margin_percent"`
	// ExpiresOn is the last day the memory is kept, as 2026-12-31.
	ExpiresOn string `json:"expires_on"`
}

func (h *AumMemoryHandler) now() time.Time {
	if h.Now != nil {
		return h.Now()
	}
	return time.Now()
}

func (h *AumMemoryHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	acct, ok := AccountFrom(r.Context())
	if !ok || acct.Workspace == nil || acct.IsStore() {
		writeToolError(w, http.StatusForbidden, "Your account cannot do that here.", false)
		return
	}
	if h.Store == nil {
		writeToolError(w, http.StatusServiceUnavailable, "Business memory needs the database.", true)
		return
	}
	actor := memory.Actor{WorkspaceID: acct.Workspace.ID, UserID: acct.User.ID}
	now := h.now()
	switch r.Pattern {
	case "GET /aum/memory":
		ms, err := h.Store.List(r.Context(), actor)
		if err != nil {
			h.fail(w, err)
			return
		}
		out := make([]memoryView, 0, len(ms))
		for _, m := range ms {
			out = append(out, viewOf(m))
		}
		writeJSON(w, http.StatusOK, map[string]any{"memories": out})
	case "POST /aum/memory":
		var b memoryBody
		if !h.decode(w, r, &b) {
			return
		}
		n := memory.New{Kind: memory.Kind(b.Kind), Content: b.Content, Private: b.Private, Source: memory.SourcePerson,
			SourceRef: b.SourceRef, Basis: memory.Basis(b.Basis)}
		var okInput bool
		if n.Metric, n.MetricValue, okInput = marginMetric(b.TargetMarginPercent); !okInput {
			writeToolError(w, http.StatusBadRequest, "A margin goal must be between 0 and 100 percent.", false)
			return
		}
		if b.ExpiresOn != "" {
			day, err := time.Parse("2006-01-02", b.ExpiresOn)
			if err != nil {
				writeToolError(w, http.StatusBadRequest, "The last day to keep it must look like 2026-12-31.", false)
				return
			}
			end := day.Add(24 * time.Hour)
			n.ExpiresAt = &end
		}
		m, err := h.Store.Remember(r.Context(), actor, n, now)
		if err != nil {
			h.fail(w, err)
			return
		}
		writeJSON(w, http.StatusCreated, viewOf(m))
	case "POST /aum/memory/{id}/{action}":
		id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
		if err != nil || id <= 0 {
			http.NotFound(w, r)
			return
		}
		switch r.PathValue("action") {
		case "confirm":
			m, err := h.Store.Confirm(r.Context(), actor, id, now)
			if err != nil {
				h.fail(w, err)
				return
			}
			writeJSON(w, http.StatusOK, viewOf(m))
		case "correct":
			var b memoryBody
			if !h.decode(w, r, &b) {
				return
			}
			rev := memory.Revision{Content: b.Content, Basis: memory.Basis(b.Basis)}
			if b.TargetMarginPercent != 0 {
				_, v, okInput := marginMetric(b.TargetMarginPercent)
				if !okInput {
					writeToolError(w, http.StatusBadRequest, "A margin goal must be between 0 and 100 percent.", false)
					return
				}
				rev.MetricValue = v
			}
			m, err := h.Store.Revise(r.Context(), actor, id, rev, now)
			if err != nil {
				h.fail(w, err)
				return
			}
			writeJSON(w, http.StatusOK, viewOf(m))
		case "forget":
			n, err := h.Store.Forget(r.Context(), actor, id)
			if err != nil {
				h.fail(w, err)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"forgotten": n})
		default:
			http.NotFound(w, r)
		}
	default:
		http.NotFound(w, r)
	}
}

// marginMetric turns a percent into the objective's metric. Zero means no
// metric; ok is false for a percent outside 0 to 100.
func marginMetric(percent float64) (metric string, value int64, ok bool) {
	if percent == 0 {
		return "", 0, true
	}
	bps := int64(math.Round(percent * 100))
	if percent < 0 || percent >= 100 || bps < 1 {
		return "", 0, false
	}
	return memory.MetricTargetMarginBps, bps, true
}

func (h *AumMemoryHandler) decode(w http.ResponseWriter, r *http.Request, v any) bool {
	if mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); mt != "application/json" {
		writeToolError(w, http.StatusUnsupportedMediaType, "Send the input as JSON.", false)
		return false
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxMemoryBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil || dec.More() {
		writeToolError(w, http.StatusBadRequest, "That request was not in the expected form.", false)
		return false
	}
	return true
}

func (h *AumMemoryHandler) fail(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, memory.ErrNotFound):
		writeToolError(w, http.StatusNotFound, "That memory was not found.", false)
	case errors.Is(err, memory.ErrDenied):
		writeToolError(w, http.StatusForbidden, "Your account cannot do that here. Shared memory is changed by owners and admins; private memory only by its person.", false)
	case errors.Is(err, memory.ErrInvalid):
		writeToolError(w, http.StatusBadRequest, "Check what was entered: "+err.Error(), false)
	case errors.Is(err, memory.ErrFull):
		writeToolError(w, http.StatusConflict, "Business memory is full. Forget some saved memories first.", false)
	default:
		log.Printf("⚠️ aum memory: %v", err)
		writeToolError(w, http.StatusServiceUnavailable, "That didn't go through. Nothing was changed; try again.", true)
	}
}
